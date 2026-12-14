# Spec: exclusive jobs and carried outputs

Status: agreed 2026-12-12, ready to build. Builds on the job queue in `lib/jobs` (s. `docs/jobs/`).

## Why

Some job kinds must never run twice at once (a sync into the same target), and their next run needs what the last one produced (a cursor, an etag). Today the queue limits only total parallelism per executor, and a Job's outputs vanish with the Job once its retention expires.

## Configuration

```yaml
jobs:
  - kind: sync-dhk
    workflow: sync
    exclusive: true
    onConflict: skipNew        # queue (default) | skipNew | skipWaiting
    carryOutputs: [cursor]
    parameters:
      since: ${parent.inputs._previous.outputs.cursor}
```

The same three fields exist on `JobConfiguration` (push). A `JobDefinition` value is applied when the push leaves the field unset, so every Job of a kind agrees.

## Requirements

### Exclusive

1. `exclusive: true` on a Job means at most one Job of its kind is active at a time, per cluster. Active = holds the slot, from promotion until settled. Non-exclusive Jobs of the same kind ignore the slot entirely.
2. The Job runs exactly as today once it holds the slot: setup, partials (parallel or sequential), cleanup, follow-ups. `Take` and partial ordering are unchanged.
3. `PushJob` of an exclusive Job always stores it, appends its id to the kind's waiting list, then calls `promote`. A waiting Job has status `ACCEPTED` and nothing queued.
4. `promote(kind)` loop:
   - `SETNX` slot = placeholder; on failure return.
   - Pick a waiting Job per `onConflict` (s. 8). If one: set slot = its id, inject `_previous` (s. 12), start it (queue setup or partials, as `PushJob` does today). Return.
   - If none: `DEL` slot; if the waiting list is non-empty, loop again, else return.
   The re-check after `DEL` closes the interleaving where a push appends while a promoter holds the placeholder with nothing popped. No Lua, no WATCH.
5. One `onSettled(job)` hook replaces the scattered end-of-life code. It is called from every settle point: finalize without cleanup, cleanup done, cleanup permanently failed, `forceFail` without cleanup, dismissed finalize. In order it: writes run state (s. 10), releases the slot, pushes follow-ups (with today's follow-up guards).
6. Release deletes the slot only if it holds this Job's id, then calls `promote`.
7. `Cancel` of a waiting Job removes it from the waiting list and settles it immediately as `DISMISSED`. It never held the slot, so nothing is released.

### Coalescing

8. `onConflict` is applied inside `promote`, which only one caller at a time can be in (it holds the slot), so concurrent pushes cannot race past a check:
   - `queue`: take the oldest waiting Job.
   - `skipNew`: take the oldest, dismiss every other waiting Job.
   - `skipWaiting`: take the newest, dismiss every other waiting Job.
9. A Job dismissed by coalescing gets the error `superseded by <id>` and settles as `DISMISSED`; it writes no run state and releases nothing. Until the next promotion, superseded Jobs are visible as `ACCEPTED`.

### Carried outputs

10. `carryOutputs: [keys]` requires `exclusive: true` (validation error otherwise). On a SUCCESSFUL settle, the named keys of `job.outputs` (missing keys skipped) are written as run state `{jobId, finishedAt, outputs}` under the kind, replacing the previous state. A failed or dismissed Job leaves the state untouched, so the next run resumes from the last good one.
11. Run state is stored apart from Jobs, with no TTL (Redis: `state:<kind>` under the backend's key prefix). Deleting or expiring a Job never touches it. Memory backend: a map, lasting as long as the process.
12. When a Job with `carryOutputs` is promoted, the backend writes `inputs._previous = {jobId, finishedAt, outputs}` into its stored document before starting it. No run state yet: `_previous` is absent. Injection happens at promotion, not push, so a Job pushed while its predecessor runs sees that predecessor's outputs.
13. `_previous` is a reserved inputs key: a push that sets it is rejected.
14. Backend gets `GetRunState(kind)` and `ResetRunState(kind)`; the CLI gets `job state get <kind>` and `job state reset <kind>`.

### Safety net

15. The housekeeping sweep releases a slot whose holder is the placeholder older than one sweep interval, a missing Job, or a settled Job, then calls `promote`. This covers a crash between any two steps above.

### Model

16. In `genffi.config.ts` (then `mise run genffi`): `JobConfiguration.exclusive`, `.onConflict`, `.carryOutputs`; the same on `Job`; a `RunState` type; an `OnConflict` enum. `JobDefinition` (YAML) gets the same three fields.

## Tests

Both backends (memory and Redis, as the existing `runner_backends_test.go` does):

- Two exclusive Jobs of one kind: the second's partials are never queued before the first settles; then it runs.
- Many concurrent pushes plus releases: every Job eventually runs, never two at once (stress test).
- Each `onConflict` policy with three waiting Jobs: the right one runs, the others are `DISMISSED` with `superseded by`.
- Cancel of a waiting Job; cancel of the active Job promotes the next.
- Run state: success writes only the named keys; failure keeps the old state; the next Job sees `inputs._previous`; state survives `DoneJob` of the producing Job; reset clears it.
- Workflow job definition: `${parent.inputs._previous.outputs.cursor}` resolves in `parameters` on the second run (if `parent.inputs` is not exposed to templates today, expose it).
- Push with `_previous` in inputs is rejected; `carryOutputs` without `exclusive` is rejected.
- Sweep frees a slot held by a missing Job and promotes.

## Out of scope

Exclusivity scoped finer than the kind is added by `docs/specs/exclusive-keys.md`.

- Carrying state across clusters.
