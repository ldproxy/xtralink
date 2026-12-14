# Spec: exclusive keys and onConflict fail

Status: draft 2026-12-14, agreed in principle with the NBA team. Builds on `docs/specs/exclusive-jobs.md`, which listed "exclusivity scoped finer than the kind" as out of scope; this spec adds it.

## Why

NBA processes of different kinds read and write the files of one profile (`NbaLieferung`, `NbaWiederholungslieferung`, `NbaProfilAnlegen|Aendern|Loeschen`, `NbaQuittierung`, `NbaQuittierungEinfach`). They must not run at the same time for the same profile, across the cluster, while processes for other profiles run in parallel. Today the only way is one worker with `maxConcurrent: 1` for all of them, so a long delivery delays the sync processes beyond their timeout.

An exclusive slot per kind does not fit: the lock spans kinds and depends on an input. And a sync process should not wait for a delivery that may take a long time: it should get a 409 at once.

## Configuration

ldproxy pushes the whole Job with the kind `oap:<processId>` and takes the fields from the `job:` section of the process description:

```yaml
# NbaLieferung.yaml (ldproxy process description)
job:
  partials: [ plan, "feature-query:execute", build, publish ]
  sequential: true
  cleanup: true
  exclusive: true
  exclusiveKey: nba-${inputs.antragsnummer}

# NbaProfilAendern.yaml
job:
  partials: [ execute ]
  exclusive: true
  exclusiveKey: nba-${inputs.antragsnummer}
  onConflict: fail
```

The same fields work on an xtralink `JobDefinition` and on `job:push`, for Jobs xtralink pushes itself.

## Requirements

### Fields

1. New field `exclusiveKey` on `JobConfiguration`, `Job`, `JobDefinition` (YAML), the `job:push` action and the kind registry's `KindDefaults`. On `JobConfiguration`, `JobDefinition`, `job:push` and `KindDefaults` it is a template; on `Job` it is the resolved key.
2. New `onConflict` value `fail`.
3. Validation (push and config load):
   - `exclusiveKey` requires `exclusive: true`.
   - `exclusiveKey` and `carryOutputs` together are an error: run state belongs to a kind, and the previous holder of a key can be any kind.
   - With `exclusiveKey`, `onConflict` must be `queue` or `fail`. `skipNew` and `skipWaiting` pick among waiting Jobs, which here can be of different kinds.
   - `onConflict: fail` without `exclusive: true` is an error: without a slot there is nothing to be refused for.

### Resolving the key

4. `PushJob` resolves `exclusiveKey` after applying the registry defaults and before the exclusive gate, with the expression engine of `lib/workflows` (`ResolveValue`) against `{"inputs": <the Job's inputs>}`. Every backend uses the same function in `lib/jobs`, next to the registry merge, so every pusher (ldproxy via FFI, `job push`, `job:push`, rpc) gets the same key.
5. The result must be a non-empty string of at most 256 bytes. A missing input (a bare path to a missing key is an error, s. `workflow-branching.md` rule 16), a non-string or an empty result rejects the push with an error naming the kind and the template. Nothing is stored.
6. The resolved key replaces the template on the stored `Job`. A follow-up resolves its own key against its own inputs when it is pushed.

### Slots

7. Every exclusive Job has a slot name: its kind when it has no key, `key:<resolved key>` when it has one. The prefix keeps a key from ever colliding with a kind name. Everything `exclusive-jobs.md` keys by kind (slot, waiting list, `promote`, release, the set of exclusive slots the sweep reads) is keyed by the slot name instead. Run state stays keyed by kind (s. rule 3).
8. Jobs of different kinds with the same key share one slot and one waiting list, and run one after another in push order (`queue`).
9. The Redis keys keep their layout: `slot:<slot name>`, `waiting:<slot name>`, and the existing set of exclusive slots (`exclusive`), all under the cluster prefix. The memory backend keys its maps the same way.

### onConflict fail

10. `PushJob` of a Job with `onConflict: fail`:
    - `SETNX` slot = placeholder. If that fails (another Job holds the slot or is being promoted), reject the Job (s. 11).
    - Otherwise, if the waiting list is not empty, call `promote` to give the slot to the oldest waiting Job, and reject this Job: it does not overtake Jobs that were there first.
    - Otherwise set slot = this Job's id and start it as `promote` would.
    A `fail` Job is never appended to the waiting list.
11. A rejected Job is stored and settled as `FAILED` without running anything: no setup, partials, cleanup or follow-ups (a cleanup would run while another Job holds the slot). Its error and outputs:
    - error: `exclusive key "<key>" is held by job <id>`, or `exclusive key "<key>" has waiting jobs`; for a kind slot, `exclusive kind "<kind>" ...` the same way.
    - output `failure` = `{"status": 409, "detail": <the error>}`, built with the same function as `flow:fail` (s. `docs/specs/flow-fail.md` rule 12).
    The holder's id in the message comes from reading the slot; if the slot was freed in between, the message omits the id.
12. `onSettled` of a rejected Job releases nothing, since it never held the slot.

### Model

13. `genffi.config.ts` (then `mise run genffi`): `exclusiveKey` on `JobConfiguration` and `Job`, and `FAIL = "fail"` in the `OnConflict` enum. Docs on the fields: `exclusiveKey` is a template over `inputs`; `fail` rejects the Job with 409 when its slot is taken.
14. `job kind get` prints `exclusiveKey` with the other registered defaults.

## ldproxy

Outside this repo, for the NBA team:

- Copy `exclusive`, `exclusiveKey` and `onConflict` from the process description's `job:` section into the `JobConfiguration` it pushes.
- A Job rejected under rule 11 is a failed Job with `failure.status` 409, so the existing `JobFailure` handling answers a sync execution with 409 and the detail. No other change is needed.
- `NbaQuittierung` gets `antragsnummer` as a required input, so its key can be built; nba-cli refuses with 422 when it does not match the document.

## Tests

Both backends (memory always, Redis when `REDIS_ADDR` is set, as the existing tests do):

- Two kinds with the same key: the second Job's partials are not queued before the first settles, then it runs. Different keys run in parallel.
- A key and a kind slot never collide (a kind named like a key's text).
- `fail` with a held slot: the Job is FAILED at once with `failure.status` 409, the holder's id in the detail, no partials, setup or cleanup queued; the holder is unaffected.
- `fail` with a free slot and waiting Jobs: the oldest waiting Job is promoted, the `fail` Job is rejected.
- `fail` with a free slot and nothing waiting: the Job runs and holds the slot.
- Resolving: missing input, empty result and non-string result reject the push; the stored Job carries the resolved key; registry defaults supply the template.
- Validation: `exclusiveKey` without `exclusive`, with `carryOutputs`, with `skipNew`/`skipWaiting`; `fail` without `exclusive`.
- Sweep frees a keyed slot held by a missing Job and promotes, like a kind slot.
- Stress: many concurrent pushes of mixed kinds and `queue`/`fail` Jobs on one key: never two holders at once, every `queue` Job eventually runs.

## Docs

- `docs/specs/exclusive-jobs.md`: drop the out-of-scope line and link here.
- README: `exclusiveKey` and `onConflict: fail` next to `exclusive`.

## Out of scope

- Run state per key (`carryOutputs` with `exclusiveKey`).
- Waiting with a limit (wait up to n seconds, then fail).
- Several keys per Job.
