# Example: an upgrade that remembers what is applied

A simulated upgrade: each job tries to apply one semver version, which randomly succeeds or fails, and
skips it unless it is newer than the version already applied. `exclusive` makes the jobs run one at a
time in push order, and `carryOutputs` hands each one what its predecessor ended with (s.
`docs/specs/exclusive-jobs.md`).

## Configuration

```yaml
settings:
  targetDir: ./mirrors
  queue: redis
  redis: [localhost:6379]

packages:
  - id: upgrade        # holds result.json, the script's way of reporting back
    type: FS
    url: ./remote      # an existing, possibly empty directory

workflows:
  - id: upgrade
    parameters:
      - name: version
        required: true
      - name: applied
        default: ""
    steps:
      - action: pkg:pull
        pkg: upgrade
      - id: reset
        action: pkg:write_file
        pkg: upgrade
        path: result.json
        content: "{}"
      - id: compare
        action: semver:compare
        version: ${parameters.version}
        than: ${parameters.applied}
      - action: cmd:exec
        cmd: sh ./upgrade.sh ${parameters.version} "${parameters.applied}" ${outputs.compare.order} ${outputs.reset.path}
      - id: result
        action: pkg:read_json
        pkg: upgrade
        path: result.json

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
- `semver:compare` gives `older`, `equal` or `newer`; an empty `than` counts as `newer`. Workflows
  cannot branch, so the script acts on it.
- The `reset` step does two things: it starts every run from an empty `result.json`, and its `path`
  output is the absolute path the script writes to, which templates cannot otherwise name.
- A simulated failure is reported in `result`, not by failing the job: only a successful job writes
  run state, and a failed one would leave the next run without the current `applied`.

## upgrade.sh

```sh
#!/bin/sh
# Simulates applying version $1 over the currently applied $2 (empty on the
# first run), given how $1 orders against $2, and writes the outcome as JSON
# to $4.
version=$1 applied=$2 order=$3 result=$4

if [ "$order" != newer ]; then
  outcome=skipped
elif [ $(( $(od -An -N1 -tu1 /dev/urandom) % 2 )) -eq 0 ]; then
  outcome=success applied=$version
else
  outcome=failure
fi

printf '{"tried": "%s", "result": "%s", "applied": "%s"}\n' "$version" "$outcome" "$applied" > "$result"
```

## Running it

```sh
mkdir -p remote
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
| 1.1.0 | 1.0.0 | success | 1.1.0 |
| 1.1.0 | 1.1.0 | skipped | 1.1.0 |
| 1.2.0 | 1.1.0 | success | 1.2.0 |

`xtralink job state reset upgrade` forgets the applied version, so the next run starts as the
first did.
