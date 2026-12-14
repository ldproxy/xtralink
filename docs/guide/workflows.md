# Workflows

A workflow is a named list of steps under `workflows:`. Each step runs one action, such as
pulling a package, moving a file or running a command. A workflow runs with `xtralink flow run`,
or as a job (s. [jobs](jobs.md)).

```yaml
workflows:
  - id: inbox-to-archive
    description: Move the next XML file from the inbox to the archive
    parameters:
      - { name: pattern, default: "*.xml" }
    steps:
      - action: pkg:pull
        pkg: inbox
      - action: pkg:pull
        pkg: archive
      - id: file
        action: pkg:find_any
        pkg: inbox
        path: ${parameters.pattern}
      - action: pkg:mv_file
        from: inbox
        to: archive
        path: ${outputs.file.path}
      - action: pkg:push
        pkg: inbox
      - action: pkg:push
        pkg: archive
```

## Workflow fields

```yaml
workflows:
  - id: "..." # unique
    description: "..." # optional, one line, shown by flow list and flow get
    parameters: # optional
      - name: "..." # unique within the workflow
        type: string # optional: string (default), int, bool
        default: ... # optional
        required: false # optional
    defaults: # optional
      retry_policy: { ... } # used by every step without its own
    steps: # run in order
      - { ... }
    handlers: # optional, s. Handlers
      failure: [ ... ]
      success: [ ... ]
      always: [ ... ]
```

## Steps

```yaml
steps:
  - id: "..." # optional; default: the step's index ("0", "1", ...)
    action: "..." # required, s. Actions
    if: ${...} # optional, s. Branching
    continue_on_error: false # optional, s. Branching
    retry_policy: # optional
      limit: 3 # retries after the first failure
      interval_sec: 5 # delay before the first retry
      backoff: 2 # optional; multiplies the delay per retry; true = 2, 0 or false = fixed
      max_interval_sec: 60 # optional, caps the delay
    # every other key is a parameter of the action
```

- Step ids must be unique within `steps:` (and within each handler).
- The delay before retry n is `interval_sec * backoff^(n-1)`, capped by `max_interval_sec`.
- A step's `retry_policy` replaces `defaults.retry_policy` as a whole; fields are not merged.
- A step's outputs are `${outputs.<id>.<name>}` for every later step.

## Parameters

- `flow run --input name=value` sets a parameter. Values from the command line are converted to
  the declared `type`: `int` (or `integer`) and `bool` (or `boolean`); any other type is an error.
- A parameter without a value falls back to its `default`. A `required` one without either fails
  the run before anything happens.
- An optional parameter without a value or default is left out: `${parameters.name}` is then an
  error, `${parameters.name ?? 'x'}` is not.
- For a job, the parameters come from the job's inputs, s. [jobs](jobs.md#how-a-job-runs-its-workflow).
  Those are not converted: a number in the inputs stays a number.

## Templates

Strings in step parameters, `if` and `continue_on_error` may contain `${...}` placeholders,
resolved just before the step runs.

In scope:

- `parameters.<name>`: the workflow's parameters.
- `outputs.<step>.<name>`: outputs of an earlier step.
- `packages.<id>.id|type|url|tag|path|localPath`: the configured packages.
- `env.<VAR>`: the environment of the process running the workflow (for a job, the processor, not
  the pusher).
- `error.message|step|action`: only in handlers, s. Handlers.

Expressions:

- Dotted paths, strings in `'...'` or `"..."` (a backslash escapes the quote and itself), `true`,
  `false`, `null` and parentheses.
- `!x` negates a condition.
- `a ?? b` is `b` if `a` is null or missing. `false`, `0` and `""` are kept.
- `c ? a : b`. It nests to the right: `a ? b : c ? d : e`.
- Precedence, tightest first: `!`, `??`, `? :`.
- There are no comparisons and no arithmetic. Use an action such as `semver:compare` and pick
  between its outputs.

Values:

- A string that is exactly one placeholder keeps the type of its value: `content: ${parameters.inputs}`
  passes a map, `ttlSeconds: ${parameters.ttl}` a number.
- A placeholder inside a longer string is turned into text; null becomes `""`.
- A missing key is an error, so typos surface. Exceptions: in a condition and on the left of `??`, a
  missing key reads as null. This also applies to `${env.VAR}`: unset is an error unless defaulted
  (`${env.VAR ?? 'fallback'}`) or used as a condition, where it counts as false.
- Walking into something that is not an object (`parameters.version.x` on a string) is always an
  error.

## Branching

### `if`

`if` decides whether a step runs: `true`, `false`, or one `${...}` placeholder that resolves to
`true`, `false` or null. Null and `false` skip the step. Anything else, including the string
`"false"`, is an error.

A skipped step does not resolve its parameters or run its action. The workflow continues with the
next step.

### `continue_on_error`

`continue_on_error` takes the same values as `if`. When it is true and the action fails after all
retries, the step reports the failure as outputs and the workflow continues. The failure is logged
at warn level.

It does not catch configuration errors, such as a template naming a missing key: those still fail
the run.

### Reserved outputs

Every step that is reached gets three outputs:

| Outcome | `_ok` | `_skipped` | `_error` |
|---|---|---|---|
| ran and succeeded | `true` | `false` | `null` |
| failed under `continue_on_error` | `false` | `false` | the error message |
| skipped by `if` | `null` | `true` | `null` |

Output names starting with `_` belong to the engine. An action that returns one fails the run.

```yaml
- id: upgrade
  if: ${outputs.compare.newer}
  continue_on_error: true
  action: cmd:exec
  cmd: ./apply-upgrade ${parameters.version}
- id: result
  action: outputs:set
  result: "${outputs.upgrade._skipped ? 'skipped' : outputs.upgrade._ok ? 'success' : 'failure'}"
```

A full example is in [upgrade](../examples/upgrade.md). To end the run with a structured failure
after a step failed, use `flow:fail`.

### Forks

An action can return no, one or several output sets:

- None ends the workflow here, successfully (`pkg:find_any` without a match, `pkg:find_each`
  without matches).
- Several run the remaining steps once per set, one branch after another (`pkg:find_each`). Each
  branch sees its own `outputs.<step>`.

A failure in one branch fails the run, and the remaining branches do not run. A workflow run as a
job must end in exactly one branch (s. [jobs](jobs.md#how-a-job-runs-its-workflow)).

## Handlers

Handlers are steps that run after `steps:`, chosen by how the run went:

- `failure` if a step failed, `success` if none did.
- `always` either way, after `failure` or `success`.

```yaml
handlers:
  failure:
    - action: pkg:write_file
      pkg: outbox
      path: errors/${parameters.antragsnummer}.txt
      content: "step ${error.step} (${error.action}): ${error.message}"
    - action: pkg:push
      pkg: outbox
```

- Handler steps are ordinary steps: the same actions, `if`, `continue_on_error`, `retry_policy` and
  `defaults`.
- They see `parameters`, `packages`, `env` and `error`, but not the `outputs` of `steps:`. They can
  read the outputs of earlier steps of the same handler.
- `error.message`, `error.step` and `error.action` describe the failure; all three are `""` when
  nothing failed.
- If a handler fails after a successful run, the run fails. If the run had already failed, its own
  error comes first.

## Validation

When the configuration is loaded, for every command:

- Workflow ids, parameter names and step ids are unique, and every step has an `action`.
- Every template parses.
- `if` and `continue_on_error` are a bool or a single placeholder.
- Every `outputs.<id>` names an earlier step of the same list (handler steps: of the same handler).

Before a workflow runs (with `flow run` and for every job), and with `validate`:

- Every action exists.
- `pkg`, `from` and `to` name a configured package of a type the action supports.
- `pkg:write_file`'s `format` and `pkg:read_file`'s `maxSize` are valid.
- `job:push`'s parameters have the right types, and every `partials` entry has a `kind`.
- `outputs:set` sets no name starting with `_`.
- `flow:fail` has no `continue_on_error` and no `retry_policy`.

A parameter that contains `${` is not checked here: its value is only known when the step runs.

## Actions

| Action | Does |
|---|---|
| `cmd:exec` | runs a command |
| `flow:fail` | ends the run with a failure |
| `job:push` | pushes a job |
| `outputs:set` | sets outputs from expressions |
| `pkg:cp_file` | copies a file between mirrors |
| `pkg:find_any` | finds the first matching file |
| `pkg:find_each` | forks once per matching file |
| `pkg:mv_file` | moves a file between mirrors |
| `pkg:pull` | pulls a package |
| `pkg:push` | pushes a mirror's changes to the remote |
| `pkg:read_file` | reads a text file |
| `pkg:read_json` | reads a JSON object |
| `pkg:write_file` | writes a file |
| `semver:compare` | compares two versions |
| `uuid:gen` | generates a UUID |

The `pkg:` actions work on a package's local mirror. No action pulls implicitly: the package
must have been pulled first (by `pkg:pull`, or `pkg pull` on the command line), otherwise the step
fails. `path` and `targetPath` are relative to the package root and must stay inside the mirror.
Changes stay local until a `pkg:push` step.

### `cmd:exec`

Runs a command.

- `cmd` (required): the command line.
- Outputs: what the command writes to `$XTRALINK_OUTPUTS`.

The command is not run by a shell. `cmd` is split into arguments like a shell would (single and
double quotes, backslash escapes), but `$VAR`, `;`, `|`, `&&` and globs have no meaning, so a
value from a parameter cannot inject a command. For shell features, call a shell:

```yaml
- action: cmd:exec
  cmd: sh -c 'gzip -k "$1" && echo "size=$(wc -c < "$1.gz")" >> "$XTRALINK_OUTPUTS"' _ ${parameters.file}
```

- The command inherits the environment and working directory of xtralink, plus
  `XTRALINK_OUTPUTS`.
- Exit code 0 is success, anything else a failure. The error names the command, how long it ran,
  the exit status and the last 10 lines of its output.
- Its stdout and stderr are logged line by line at debug level (`-v`), each line cut at 2 KiB. The
  output is not a step output.

`$XTRALINK_OUTPUTS` is the path of an empty file, new for every attempt. Each line `name=value`
becomes an output:

```sh
echo "version=1.3.0" >> "$XTRALINK_OUTPUTS"
```

- The value is everything after the first `=`, kept as a string. A later line with the same name
  wins. Empty lines are skipped.
- A name starts with a letter and has only letters, digits and `_`. Any other line fails the step,
  naming the line number.
- The file is read even if the command failed: under `continue_on_error` its outputs appear next
  to `_ok: false`.
- Values are single-line strings. For more, write a file and read it with `pkg:read_file` or
  `pkg:read_json`.

### `flow:fail`

Ends the run with a failure.

- `status` (optional), `type` (optional), `detail`.
- `continue_on_error` and `retry_policy` are not allowed on it. A `defaults.retry_policy` does not
  retry it either.

A `status` of 400-499 (an integer, or a string of digits) together with a `detail` makes it a
structured failure: a job running the workflow gets the output `failure` = `{status, type, detail}`,
and `detail` alone as its error. Anything else is an ordinary failure, and an invalid `status` is
logged at warn level.

```yaml
workflows:
  - id: nba-lieferung-planen
    steps:
      - id: plan
        action: cmd:exec
        continue_on_error: true
        cmd: nba-cli deliver plan --base data -p ${parameters.antragsnummer}
      - id: abbruch
        if: ${!outputs.plan._ok}
        action: flow:fail
        status: ${outputs.plan.failureStatus ?? null}
        type: ${outputs.plan.failureType ?? null}
        detail: ${outputs.plan.failureDetail ?? outputs.plan._error}
```

```sh
# nba-cli, on a refusal
echo "failureStatus=409" >> "$XTRALINK_OUTPUTS"
echo "failureDetail=angehalten: letzte Lieferung nicht quittiert" >> "$XTRALINK_OUTPUTS"
exit 3
```

### `job:push`

Pushes a job onto the queue and continues at once; it does not wait for the job.

- `kind` (required).
- `label`, `description` (optional, strings; any other type fails the step).
- `priority` (optional, a number, default 1000; higher runs first).
- `inputs`, `context` (optional, maps).
- `ttlSeconds` (optional, number), s. [jobs](jobs.md#retention).
- `setup`, `cleanup`, `sequential` (optional, `true` or `false`).
- `partials` (optional): a list of `{kind: ...}`, at least one entry.
- `followUps` (optional): a list of jobs to push once this one has settled, each with the same
  parameters as the step itself, `followUps` included.
- `exclusive`, `onConflict`, `carryOutputs`, `exclusiveKey` (optional), s.
  [exclusive jobs](jobs.md#exclusive-jobs).
- Outputs: `id` and `status` (e.g. `ACCEPTED`) of the pushed job.

What each field means is in [jobs](jobs.md). Fields left out are filled from the job definition of
`kind`, if there is one, and then from what the kind's processors registered. A kind in
`partials` does not need a job definition here: another service may process it. A kind nobody
processes leaves the job waiting.

```yaml
- action: job:push
  kind: nba-lieferung
  label: Lieferung ${parameters.antragsnummer}
  inputs:
    antragsnummer: ${parameters.antragsnummer}
    eingaben: ${parameters.eingaben}
  partials:
    - kind: nba-plan
    - kind: nba-build
  sequential: true
```

### `outputs:set`

Its parameters, after resolving, become its outputs as they are. It is where a workflow names
values computed with expressions, for later steps or a job's `outputs:` mapping.

- Any parameters; none may start with `_`.
- Outputs: the parameters.

```yaml
- id: result
  action: outputs:set
  applied: "${outputs.upgrade._ok ? parameters.version : parameters.applied}"
```

### `pkg:cp_file`

Copies a file from one package's mirror to another's, leaving the source in place.

- `from` (required): source package, any type.
- `to` (required): target package, FS or S3.
- `path` (required): the file in `from`.
- `targetPath` (optional, default `path`): where it lands in `to`. Missing directories are created.
- Outputs: none.

An existing target file is overwritten.

### `pkg:find_any`

Finds the first file matching a glob, in alphabetical order.

- `pkg` (required): any package type.
- `path` (required): a glob relative to the package root (`*`, `?`, `[...]`; no `**`).
- Outputs: `path`, the match relative to the package root, `absLocalPath`, its absolute path, and
  `dir`, its directory (`""` at the root).

Directories never match. Without a match the workflow ends here, successfully.

### `pkg:find_each`

Like `pkg:find_any`, but returns every match, in alphabetical order: the remaining steps run once
per match, each with its own `path`, `absLocalPath` and `dir`. Without matches the workflow ends here,
successfully.

### `pkg:mv_file`

Moves a file from one package's mirror to another's.

- `from`, `to` (required): FS or S3 packages.
- `path` (required): the file in `from`.
- `targetPath` (optional, default `path`): where it lands in `to`. Missing directories are created.
- Outputs: none.

Several moves followed by one `pkg:push` per package land on the remote as one sync.

### `pkg:pull`

Pulls a package's remote into its local mirror, like `pkg pull`.

- `pkg` (required): any package type.
- Outputs: `path` and `absLocalPath`, both the absolute path of the local mirror. `path` is kept
  for existing workflows; use `absLocalPath`.

### `pkg:push`

Carries the changes of a package's mirror back to its remote, exactly like `pkg push`
(s. [commands](commands.md)).

- `pkg` (required): FS or S3.
- Outputs: none.

### `pkg:read_file`

Reads a UTF-8 text file.

- `pkg` (required): any package type.
- `path` (required).
- `maxSize` (optional, positive integer, bytes, default 1048576).
- Outputs: `content`.

A larger file, invalid UTF-8 or a missing file fails the step. A leading BOM is dropped, line
endings are kept.

### `pkg:read_json`

Reads a JSON object and outputs its fields.

- `pkg` (required): any package type.
- `path` (required).
- Outputs: the object's top-level fields.

Anything but an object (an array, a scalar, `null`) fails the step. A field starting with `_`
fails the run, since those names are reserved.

### `pkg:write_file`

Writes a file into a package's mirror.

- `pkg` (required): FS or S3.
- `path` (required). Missing directories are created; an existing file is overwritten.
- `content` (required).
- `format` (optional): `json` or `yaml`.
- Outputs: `path`, the path written, relative to the package (cleaned: `./a//b/../c.txt` gives
  `a/c.txt`), for later `pkg:*` steps; `absLocalPath`, the absolute path of the file, for `cmd:exec`.

Without `format`, `content` must be text, a number or a boolean. With `format: json` or
`format: yaml`, any value is serialized as a whole, with sorted keys (JSON: two-space indentation,
no HTML escaping, trailing newline). A whole-value placeholder keeps its type, so
`content: ${parameters.eingaben}` writes that map; an input that was not given is not in it.

```yaml
- action: pkg:write_file
  pkg: work
  path: requests/${parameters.antragsnummer}.json
  content: ${parameters.eingaben}
  format: json
```

### `semver:compare`

Compares `version` with `than` by semver precedence.

- `version` (required).
- `than` (optional). Empty means there is nothing to compare against yet, and counts as `newer`.
- Outputs: `order` (`older`, `equal` or `newer`) and the booleans `older`, `olderOrEqual`, `equal`,
  `newerOrEqual`, `newer`.

Both versions need major, minor and patch (`1.2.3`), with an optional leading `v`. Build metadata
is ignored.

```yaml
- id: compare
  action: semver:compare
  version: ${parameters.version}
  than: ${parameters.applied}
- if: ${outputs.compare.newer}
  action: cmd:exec
  cmd: ./apply-upgrade ${parameters.version}
```

### `uuid:gen`

Generates a random (version 4) UUID.

- No parameters.
- Outputs: `uuid`.

Before a forking step all branches share one UUID; after it each branch gets its own.

## Commands

### `flow run`

```bash
xtralink flow run inbox-to-archive
xtralink flow run nba-lieferung-planen --input antragsnummer=4711 --input dryRun=true
xtralink flow run nba-lieferung-planen --input antragsnummer=4711 --workers
```

- `--input name=value` (repeatable) sets a parameter. The value is everything after the first `=`.
- `--workers`: after the workflow, process the jobs it pushed, like `job process "*"`, until
  interrupted. For development; it fails if no jobs are configured.

The run validates the workflow first and fails without running anything if it is invalid. With
`settings.redis` configured, a workflow id runs only once at a time across the cluster: a second
`flow run` of the same id fails with `workflow "..." is already running`. Different workflows run
in parallel.

A failed run exits non-zero and logs the error. The values of `--input` are not logged, only their
names. A successful run logs `workflow completed`; step progress is logged at debug level (`-v`),
resolved step parameters at trace level (`-vv`). `LOG_LEVEL` overrides both.

### `flow get`

Prints a workflow as JSON, with the field names of the configuration file.

```bash
xtralink flow get inbox-to-archive
```

### `flow list`

Prints one line per workflow: id and description, tab-separated.

```bash
xtralink flow list
```

### `validate`

`validate` runs the checks of [Validation](#validation) for every workflow, without running any.
`validate --offline` does only that and the configuration checks, connecting to nothing. S.
[commands](commands.md).
