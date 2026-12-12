# Kind registry

A pusher should not need the job definitions of the kinds it pushes. Today `app/jobs.Push` fills partials, `exclusive`, `onConflict` and `carryOutputs` from the pusher's own config (`ApplyDefinitions`), so a pusher without definitions creates a bare Job nothing ever runs. For `queue: rpc`, commit `28baef8` patched this with a server-side wrapper (`WithDefinitions`); for Redis there is no fix. The processors know the definitions, so they register them in the queue, and the queue applies them on every push, whichever process pushed.

## Requirements

### Registry

1. New type in `lib/jobs`: `KindDefaults { Partials []string; Exclusive *bool; OnConflict *model.OnConflict; CarryOutputs *[]string }` (JSON names like the Job fields). A plain Go struct, not a genffi model.
2. New `Backend` methods: `RegisterKind(kind string, defaults KindDefaults) error` and `GetKind(kind string) (*KindDefaults, error)` (nil when unregistered).
3. Registering overwrites. When an entry already exists and differs, `RegisterKind` logs a warning on the backend's logger naming the kind (last writer wins; two processors with different definitions for one kind is a config error we report, not prevent).
4. Storage:
   - Redis: key `kinds:<kind>` under the existing jobs key prefix (like `state:`), JSON string, no TTL. Plain GET/SET; no new Redis commands, so no ACL change.
   - Memory: a map guarded like the rest of the backend.
   - RPC: `RemoteBackend` calls `RegisterKind`/`GetKind`; both are served by `RPCHandler` without `allowPush` (registering is what an executor does when it starts, like `Take`).

### Applying on push

5. Every backend's `PushJob` applies the registered defaults of the Job's kind to fields the Job leaves unset, before the exclusive gate and before partial jobs are created: `Exclusive`, `OnConflict`, `CarryOutputs` if nil, `Partials` if empty. Follow-ups get the exclusive fields of their own kind's entry, never implied partials (same rule as `ApplyDefinitions` today, see its comment). Follow-ups pushed later on settle go through the same path, so they pick up the registry state at that time.
6. Put the merge logic in one function in `lib/jobs` used by all backends; the Redis and memory backends must not duplicate it.
7. Pusher-side `ApplyDefinitions` in `app/jobs.Push` stays: a pusher with definitions still fills the Job itself, and the registry only fills what is still unset.
8. Remove `WithDefinitions` and its use in `cli/job_process.go` (the registry covers rpc). Keep `rpc.allowPush`.

### Registering

9. `RunJobWorkers` (`cli/job_process.go`, shared by `job process` and `flow run --workers`) registers every kind it processes before the runner starts: `Partials: [kind]` plus the definition's `exclusive`, `onConflict`, `carryOutputs`. Derive it from the same code `ApplyDefinitions` uses so the two can't drift.
10. A registration failure fails startup with an error naming the kind.

### Warning

11. The "job has nothing to run" warning moves into `PushJob` of the backend that owns the queue: after applying the registry, a Job with no partials, setup or cleanup is logged once at warn, saying no processor has registered its kind. Remove the pusher-side warning and `isRPCClient` in `app/jobs/push.go`; in Redis mode the backend runs in the pusher, so the pusher sees it, and in rpc mode the server does.
12. A bare Job pushed before any processor registered stays bare (no later fix-up). That's expected; the warning is the signal.

### Inspection

13. `job kind get <kind>` prints the registered entry as JSON (`null` if none), next to `job state get`. Wire it through `app/jobs` like `state.go`.

## Docs

- `docs/examples/upgrade.md`: note that the pusher needs no job definitions, for Redis and rpc alike, as long as the processor has started once.

## Tests

- Merge function: unset fields filled, set fields kept, partials only when empty, follow-ups get exclusive fields only.
- Each backend (memory always; Redis when `REDIS_ADDR` is set, as the existing tests do): register, get, overwrite, differing-entry warning, push of an unregistered kind stays bare and warns, push of a registered kind runs its partial and honors `exclusive`.
- RPC: `RegisterKind`/`GetKind` served without `allowPush`; a client without definitions pushes, the owner's registry fills the Job.
- End to end against Redis (`docker run -d --rm -p 6391:6379 redis/redis-stack-server:7.4.0-v0`, stop it after): `job process upgrade` with the upgrade example's config, `job push upgrade` from a second config containing only `settings:` (queue/redis). The job runs, run state is carried, `job kind get upgrade` shows the entry. Repeat with `queue: rpc` (server with `allowPush`, client with `url` only).

## Out of scope

- Unregistering kinds or expiring entries.
- Fixing up bare Jobs after a later registration.
- Validating that a pushed Job's explicit settings match the registry.
