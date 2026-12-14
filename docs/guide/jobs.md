# Jobs

A job is a unit of work on a queue. It is pushed by one process (`job push`, a `job:push` step,
or another service such as ldproxy) and processed by another (`job process`). A job consists of
partial jobs, each of one kind; xtralink processes a kind by running a workflow, as configured
under `jobs:`.

```yaml
jobs:
  - kind: nba-lieferung
    workflow: nba-lieferung
```

```bash
xtralink job process "*"                                          # worker, until stopped
xtralink job push nba-lieferung --inputs '{"antragsnummer": "4711"}'
xtralink job status 3f2b...                                       # SUCCESSFUL	100%	Job completed successfully
```

## Job definitions

```yaml
jobs:
  - kind: "..." # unique; the partial job kind this entry processes
    workflow: "..." # id of a workflow under workflows:
    parameters: # optional, s. How a job runs its workflow
      name: ${...}
    outputs: # optional, s. How a job runs its workflow
      name: ${...}
    orphanTimeout: 10m # optional (default: 1m), s. Workers
    exclusive: true # optional, s. Exclusive jobs
    exclusiveKey: "..." # optional, needs exclusive
    onConflict: queue # optional: queue (default) | skipNew | skipWaiting | fail
    carryOutputs: ["..."] # optional, needs exclusive
```

- A definition makes `job push <kind>` create a job with one partial job of that kind.
- `exclusive`, `exclusiveKey`, `onConflict` and `carryOutputs` apply to every job of the kind whose
  push leaves them unset.
- Loading the configuration checks that kinds are unique, the workflow exists, the templates parse
  and the exclusive fields fit together.

## What a job is made of

- `kind`, `label`, `description`, `priority` (default 1000; higher runs first), `inputs` and
  `context` (free-form maps).
- `partials`: the kinds of its partial jobs. Without any, the job gets the partials of its kind's
  definition (one partial job of the kind itself).
- `sequential`: the partial jobs run one at a time, in the listed order. Otherwise they run in
  parallel.
- `setup`: a partial job of kind `<kind>:setup` runs before all others.
- `cleanup`: a partial job of kind `<kind>:cleanup` runs after all others, whether the job
  succeeded or failed.
- `followUps`: jobs pushed once this one has settled.
- `ttlSeconds`: how long the job is kept after it finished, s. Retention.
- `exclusive`, `exclusiveKey`, `onConflict`, `carryOutputs`, s. Exclusive jobs.

`job push` sets only kind, inputs, label and priority; everything else comes from the kind's
definition. A `job:push` step sets every field (s. [workflows](workflows.md#jobpush)).

A setup or cleanup kind is processed like any other kind, so give it its own definition:

```yaml
jobs:
  - kind: nba-lieferung:cleanup
    workflow: nba-aufraeumen
    parameters:
      antragsnummer: ${parent.inputs.antragsnummer}
      ergebnis: ${parent.status}
```

A kind that has no definition here can still be pushed: another service may process it. A job
whose kind nobody processes stays `ACCEPTED`.

## Lifecycle

| Status | Meaning |
|---|---|
| `ACCEPTED` | pushed, no partial job has started yet (or waiting for its exclusive slot) |
| `RUNNING` | the first partial job (other than setup) has started |
| `SUCCESSFUL` | finished without errors |
| `FAILED` | finished with at least one error |
| `DISMISSED` | cancelled, or superseded by another exclusive job |

1. On push, the job is stored as `ACCEPTED`. An exclusive job first waits for its slot.
2. The setup partial job runs, if there is one. If it fails, the job fails and nothing else runs.
3. The partial jobs are queued. Each one counts as one unit of progress.
4. When a partial job fails:
   - in a sequential job, the job fails at once and the remaining partial jobs never run;
   - otherwise the others continue, and the job ends `FAILED` when all are done.
5. When all are done, the job is finished. The cleanup partial job runs, if there is one; if it
   fails, the job becomes `FAILED`.
6. The job has settled. Its exclusive slot is released and its follow-ups are pushed, except when
   the job was dismissed, its cleanup failed, a sequential job failed, or it failed before any
   partial job started.

The job's errors are the errors of its failed partial jobs, in order.

## How a job runs its workflow

For each partial job, the worker runs the workflow of its kind's definition once.

Parameters:

- Without `parameters:`, the job's inputs are matched to the workflow's parameters by name. Inputs
  the workflow does not declare are ignored; defaults and `required` apply as in `flow run`.
  Values keep their JSON type, there is no conversion.
- With `parameters:`, every parameter comes from that mapping and nothing is taken from the inputs
  by name. A value that resolves to null leaves the parameter to its default. Every required
  parameter without a default must be mapped; a gap is an error when the config is loaded.
  Without the mapping, a missing required input fails only when the job runs.

The mapping is a template (s. [workflows](workflows.md#templates)) with these in scope:

- `parent.id`: the job's id.
- `parent.inputs`: the job's inputs.
- `parent.outputs`: the job's outputs so far, written by earlier partial jobs.
- `parent.status`: the job's status.
- `parent.errors`: its errors so far, as a list; `parent.errorsString` joins them with `;;;`.
- `packages` and `env`, as in workflows.

The workflow's steps see `parameters`, `packages`, `env` and `outputs`, but not `parent`: map what
they need through `parameters:`.

```yaml
jobs:
  - kind: nba-plan
    workflow: nba-lieferung-planen
    parameters:
      jobId: ${parent.id}
      antragsnummer: ${parent.inputs.antragsnummer}
      profil: ${parent.inputs.profil ?? 'standard'}
    outputs:
      plan: ${outputs.plan.planFile}
      status: "${outputs.plan._ok ? 'geplant' : 'abgelehnt'}"
```

Outputs:

- After a successful run, each entry of `outputs:` is resolved against the run (`outputs.<step>`,
  `parameters`, `packages`, `env`) plus `parent`, and written to the job's outputs.
- All partial jobs of a job write into the same outputs, so later ones read earlier ones as
  `parent.outputs`.
- In `job get`, each output is stored as `{"value": ...}`.

Failure:

- A failed workflow fails its partial job with `workflow "<id>" failed: <error>`.
- A structured `flow:fail` (s. [workflows](workflows.md#flowfail)) instead writes the output
  `failure` = `{status, type, detail}`, and the job's error is `detail` alone.
- The `outputs:` mapping is not written for a failed run.
- The queue does not retry a failed workflow. For retries, use `retry_policy` on the steps.
- The workflow must end in exactly one branch. One that forks (`pkg:find_each` with several
  matches) fails the partial job, and so does one that ends early (`pkg:find_any` without a
  match): `workflow "<id>" halted without a result at step "<step>"`.

The workflow is validated before every run; an invalid one fails the partial job. Unlike
`flow run`, a job does not take the per-workflow lock, so several jobs may run the same workflow at
once. Use exclusive jobs to prevent that.

## Exclusive jobs

A job definition (or a push) can keep jobs from running at the same time, across the cluster:

```yaml
jobs:
  - kind: nba-delivery
    workflow: delivery
    exclusive: true                      # at most one job of this kind (or key) runs at a time
    exclusiveKey: nba-${inputs.profile}  # optional: the slot is the key, shared across kinds
  - kind: nba-profile-change
    workflow: profile-change
    exclusive: true
    exclusiveKey: nba-${inputs.profile}
    onConflict: fail                     # queue (default) | skipNew | skipWaiting | fail
```

- `exclusive: true` without a key gives each kind one slot; the next job waits until the active one
  has settled. A waiting job is `ACCEPTED`.
- `onConflict` decides which waiting job gets the slot next:
  - `queue`: the oldest; all of them run, one after another.
  - `skipNew`: the oldest; the others are `DISMISSED` with `superseded by <id>`.
  - `skipWaiting`: the newest; the others are `DISMISSED` the same way.
- `exclusiveKey` is a template over the job's `inputs`, resolved when the job is pushed. It must
  resolve to a non-empty string of at most 256 bytes, otherwise the push fails. Jobs with the same
  key share one slot, whatever their kind; jobs with different keys run in parallel. It allows only
  `onConflict: queue` or `fail`, and no `carryOutputs`.
- `onConflict: fail` never waits: if the slot is held, or other jobs wait for it, the job is stored
  as `FAILED` without running anything, with the output `failure` = `{"status": 409, "detail": ...}`
  (s. [exclusive keys](../specs/exclusive-keys.md)).
- A slot left held by a crashed process is freed by a worker's housekeeping sweep, which runs every
  minute.

### Carried outputs

`carryOutputs` hands named outputs from one job of a kind to the next
(s. [exclusive jobs](../specs/exclusive-jobs.md)):

```yaml
jobs:
  - kind: sync-dhk
    workflow: sync
    exclusive: true
    onConflict: skipNew
    carryOutputs: [cursor]
    parameters:
      since: ${parent.inputs._previous.outputs.cursor}
    outputs:
      cursor: ${outputs.fetch.cursor}
```

- When a job of the kind ends `SUCCESSFUL`, the named outputs it wrote are stored as the kind's run
  state. A failed or dismissed job leaves the state as it was.
- When the next job gets the slot, the run state is in its inputs as
  `_previous` = `{jobId, finishedAt, outputs}`. In templates, an output no job has carried yet reads
  as null, so the first run works with the same mapping.
- `_previous` is reserved: a push that sets it fails.
- The run state has no expiry. `job state get` shows it, `job state reset` forgets it.

## Retention

A worker removes a settled job once it has been idle for an hour. `ttlSeconds` on the job
overrides that: `0` removes it at the next sweep, a negative value keeps it. The sweep runs every
minute, in every running worker.

## Workers

`job process <kind>` runs a worker for one kind, `job process "*"` for every kind under `jobs:`.
It runs until SIGINT or SIGTERM.

- It runs up to `settings.maxConcurrent` partial jobs at once (default 1).
- It takes partial jobs with higher priority first.
- It starts by registering each kind's definition in the queue (its partials and exclusive fields),
  so a job pushed by a process without the definition, such as ldproxy, gets them all the same.
  `job kind list` shows what is registered.
- While a partial job runs, its worker refreshes it every 15 seconds. One that has not been
  refreshed for its kind's `orphanTimeout` (default `1m`, negative: never) is taken to belong to a
  dead worker and queued again.
- On stop, it waits up to 8 seconds for running partial jobs, then exits with an error naming the
  ones still running. Those are picked up again by another worker after their `orphanTimeout`.

Several workers may process the same kinds, as long as they share the queue.

## Queues

`settings.queue` decides where jobs live (s. [configuration](configuration.md)):

- `local` (default): in the memory of the process. It is for `flow run --workers`, and for jobs
  pushed by workflows running inside `job process`. `job push` refuses it, since no other process
  could see the job.
- `redis`: in Redis, shared by every process with the same `settings.cluster`. Needs
  `settings.redis` (s. [configuration](configuration.md)). Jobs, run states and registered kinds
  survive the processes.
- `rpc`: one process owns the queue in its memory and serves it over HTTP; others connect to it.

```yaml
# the process that owns the queue: job process serves it while it runs
settings:
  queue: rpc
  rpc:
    listen: ":8090"
    allowPush: true # optional; lets clients push jobs

# a worker or pusher elsewhere
settings:
  queue: rpc
  rpc:
    url: http://queue-host:8090
```

- A process sets either `listen` or `url`, not both. The queue is served only while `job process`
  (or `flow run --workers`) runs on the owning process, and lost when it stops.
- The endpoint has no authentication. Clients can work the queue and read jobs, but push only with
  `allowPush: true`, and cannot reset run state.
- `validate` checks that `settings.rpc.url` answers.

## Commands

### `job push`

Pushes a job and prints its id and status, tab-separated. Needs a `redis` queue, or `rpc` with
`settings.rpc.url`.

```bash
xtralink job push nba-lieferung --inputs '{"antragsnummer": "4711"}' --label "Lieferung 4711" --priority 2000
```

- `--inputs`: a JSON object (default: none).
- `--label`: a human readable label.
- `--priority`: default 1000, higher runs first.

The other fields come from the kind's definition, then from what its workers registered.

### `job status`

Prints status, progress and a message, tab-separated.

```bash
xtralink job status 3f2b8c1e-...
# RUNNING	50%	Job running
```

The message is `Job accepted`, `Job running` or `Job completed successfully`, the job's last error
when it failed, and empty when it was dismissed.

### `job get`

Prints the whole job as JSON: inputs, outputs, errors, progress (`current`, `total`, `percent`),
setup, cleanup, partials, follow-ups and the exclusive fields. Times are Unix milliseconds, `-1`
while unset.

```bash
xtralink job get 3f2b8c1e-...
```

### `job list`

Prints one line per job: id, kind, status and progress, tab-separated.

```bash
xtralink job list
```

### `job process`

Runs a worker, s. Workers.

```bash
xtralink job process "*"
xtralink job process nba-plan
```

The kind must have a definition under `jobs:`; `"*"` fails if there is none.

### `job state get` / `job state reset`

Print the run state of an exclusive kind as JSON (`null` if there is none), or forget it, so the
next job starts without `_previous`. `job state reset` is not available over RPC: run it on the
rpc server.

```bash
xtralink job state get sync-dhk
xtralink job state reset sync-dhk
```

### `job kind get` / `job kind list`

`job kind get` prints what the workers of a kind registered, as JSON (`partials`, `exclusive`,
`onConflict`, `carryOutputs`, `exclusiveKey`), or `null` if no worker has registered it yet.
`job kind list` prints one line per registered kind: kind, partials, exclusive, onConflict,
carryOutputs and exclusiveKey, tab-separated, `-` where unset.

```bash
xtralink job kind get nba-lieferung
xtralink job kind list
```
