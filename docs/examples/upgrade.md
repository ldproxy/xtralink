# Example: an upgrade that remembers what is applied

A simulated upgrade: each job tries to apply one semver version, which randomly succeeds or fails, and
skips it unless it is newer than the version already applied. `exclusive` makes the jobs run one at a
time in push order, and `carryOutputs` hands each one what its predecessor ended with (s.
`docs/specs/exclusive-jobs.md`). Every decision is made in the workflow itself (s.
`docs/specs/workflow-branching.md`); the script only does the upgrade.

## Configuration

```yaml
settings:
  targetDir: ./mirrors
  queue: redis
  redis: [localhost:6379]

workflows:
  - id: upgrade
    parameters:
      - { name: version, required: true }
      - { name: applied, default: "" }
    steps:
      - id: compare
        action: semver:compare
        version: ${parameters.version}
        than: ${parameters.applied}
      - id: upgrade
        if: ${outputs.compare.newer}
        continue_on_error: true
        action: cmd:exec
        cmd: ./apply-upgrade ${parameters.version}
      - id: result
        action: outputs:set
        tried: ${parameters.version}
        result: "${outputs.upgrade._skipped ? 'skipped' : outputs.upgrade._ok ? 'success' : 'failure'}"
        applied: "${outputs.upgrade._ok ? parameters.version : parameters.applied}"

jobs:
  - kind: upgrade
    workflow: upgrade
    exclusive: true
    carryOutputs: [tried, result, applied]
    parameters:
      version: ${parent.inputs.version}
      applied: ${parent.inputs._previous.outputs.applied}
    outputs:
      tried: ${outputs.result.tried}
      result: ${outputs.result.result}
      applied: ${outputs.result.applied}
```

- On the first run there is no predecessor, so `_previous.outputs.applied` is null and `applied`
  falls back to its default, `""`.
- `semver:compare` gives the booleans `older`, `olderOrEqual`, `equal`, `newerOrEqual` and `newer`;
  an empty `than` counts as `newer`. The `upgrade` step only runs if the version is newer.
- `continue_on_error` turns a failed upgrade into outputs instead of a failed job: only a successful
  job writes run state, and a failed one would leave the next run without the current `applied`.
- Every step reports `_ok`, `_skipped` and `_error`, which is what `result` reads. A skipped step
  has `_ok: null`, so `${outputs.upgrade._ok ? … : …}` takes the else branch for it, as it does for a
  failure.
- Values holding a ternary are quoted: unquoted, YAML reads the ` : ` in them as a nested mapping.

## apply-upgrade

```sh
#!/bin/sh
# Simulates applying version $1: succeeds or fails at random.
echo "applying $1"
[ $(( $(od -An -N1 -tu1 /dev/urandom) % 2 )) -eq 0 ]
```

## Running it

With `queue: rpc` instead of Redis, the process serving the queue (`rpc.listen`) needs `rpc.allowPush: true`, otherwise `job push` from a client (`rpc.url`) is refused.

The pusher needs no job definitions, for Redis and rpc alike: `job process` registers each kind it
processes in the queue (its partial, `exclusive`, `onConflict`, `carryOutputs`, `exclusiveKey`), and every push of
that kind gets them, so a config with only `settings:` can push `upgrade`. That holds once the
processor has started; a job pushed before that stays bare and is logged as having nothing to run.
`xtralink job kind get upgrade` shows what is registered.

```sh
chmod +x apply-upgrade
xtralink job process upgrade &
for v in 1.0.0 1.0.0 0.9.0 1.1.0-rc.1 1.1.0 1.1.0 1.2.0; do
  xtralink job push upgrade --inputs "{\"version\":\"$v\"}"
done
xtralink job state get upgrade
```

One run, all seven pushed at once; each started only after the one before it finished:

| version | `_previous.applied` | result | applied |
|---|---|---|---|
| 1.0.0 | – | success | 1.0.0 |
| 1.0.0 | 1.0.0 | skipped | 1.0.0 |
| 0.9.0 | 1.0.0 | skipped | 1.0.0 |
| 1.1.0-rc.1 | 1.0.0 | failure | 1.0.0 |
| 1.1.0 | 1.0.0 | failure | 1.0.0 |
| 1.1.0 | 1.0.0 | success | 1.1.0 |
| 1.2.0 | 1.1.0 | success | 1.2.0 |

`job state get upgrade` then shows the last job's outputs: `tried` 1.2.0, `result` success, `applied`
1.2.0. `xtralink job state reset upgrade` forgets the applied version, so the next run starts as the
first did.
