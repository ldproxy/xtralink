# Commands

```
xtralink [-c <file>] [-v] <command> [flags]
```

Every command and subcommand prints its own usage with `--help`.

## Global flags

- `-c`, `--config=<file>`: the configuration file (default: `.xtralink.yml`). See
  [Configuration](configuration.md).
- `-v`, `--verbose`: more log output. `-v` logs at debug level, `-vv` at trace level. The
  environment variable `LOG_LEVEL` (e.g. `warn`) overrides both.
- `--version`: print the version and exit.
- `-h`, `--help`: print usage for the command.

Global flags go before or after the command: `xtralink -c ci.yml validate` and
`xtralink validate -c ci.yml` are the same.

## Output and exit codes

- Results go to stdout: JSON, tab-separated lines, or nothing. Logs go to stderr.
- Every command except `validate` loads the configuration first and stops if it does not load.
- Exit code `0`: success.
- Exit code `1`: the command failed. The error is printed to stderr as `xtralink: error: ...`.
- Exit code `2`: only `pkg status` and `pub status`, a pull or push would bring new content.
- Exit code `80`: the command line is wrong (unknown command or flag, missing argument).

## Packages

See [Packages](packages.md) for the package types and how pulling works.

### pkg pull

```
xtralink pkg pull [<id>]
```

`--config` is optional. If omitted, the default config file is `.xtralink.yml`.

Pull all configured packages (default config `.xtralink.yml`):

```bash
xtralink pkg pull
```

Pull only one package by id:

```bash
xtralink pkg pull bplan
```

Pull all packages with custom config:

```bash
xtralink --config config/exampleConfig.yaml pkg pull
```

- Fails if no packages are configured, or if `<id>` is not one of them.
- Prints nothing to stdout.

### pkg status

```
xtralink pkg status [<id>] [--json]
```

Tells for every package, or only `<id>`, whether a pull would bring new content, without pulling.
It reads the remote's current revision and compares it with the one the last pull recorded:

- `GIT`: the hash the branch or tag points to.
- `OCI`: the digest of the first layer (`xtrapkg`) or of the platform manifest (`artifact`, `image`).
- `S3`: a hash of the object listing (key, ETag, size, modification time).
- `FS`: a hash of the source directory's files with size and modification time.

```bash
xtralink pkg status bplan || xtralink pkg pull bplan
```

- Prints one line per package: `<id>\t<type>\t<status>\t<pulled>\t<remote>`. With `--json`, an
  array of `{id, type, status, pulled, remote, error}`, empty fields left out.
- Status is `up-to-date`, `changed`, `never-pulled` (no revision recorded, as for packages last
  pulled by an older xtralink) or `error` (the remote could not be read; the others are still
  checked).
- Exit code `0` if all are `up-to-date`, `2` if any is `changed` or `never-pulled`, `1` if any is
  `error`, or if no packages are configured or `<id>` is not one of them. Exit code `2` prints no
  error.
- A package with `path` or a filter reports a change anywhere in its repository, image or prefix.
  Local changes to the mirror are not reported.
- Writes nothing.

### pkg push

```
xtralink pkg push <id>
```

`pkg push <id>` carries the changes made to a package's local mirror back to the package's own
remote, exactly like the workflow action `pkg:push`. Only `FS` and `S3` packages support it.

What changed is decided against the state recorded at the last pull or push: new and modified
files are uploaded, and only files that were pulled and have since been removed locally are deleted.
The package must have been pulled first.

```bash
xtralink pkg push inbox
```

### pkg inspect

```
xtralink pkg inspect <id>
```

Inspect one package and print a JSON report:

```bash
xtralink pkg inspect bplan
```

`pkg inspect` currently reports:

- `entities`
  - service/provider type counts
- `substitutions`
  - all detected `${...}` placeholders in YAML files
  - includes `file`, `path`, `name`, and optional `default`
- `data-sources`
  - detected sources from `resources/features` and `db`
  - usage detection based on provider configs under `entities/instances/providers`
  - source classes currently include `GPKG`, `PGIS/DUMP`, and `PGIS/REF`
  - when resolving data-source related values from YAML, substitution defaults are used if available

## Publishing

### pub push

```
xtralink pub push [<id>] [flags]
```

Publishes parts of packages as OCI images. Without `<id>`, every configured publication is
published. Concepts and examples: [Publishing](publish.md).

- `--tag=<tag>`: image tag, instead of the configured `tag`. Not with `autoTag`.
- `--also-tag=<tag>`: another tag for the image, instead of the configured `alsoTag` list.
  Repeatable. With `autoTag`, `latest` is kept.
- `-n`, `--no-sync`: publish the existing local mirrors, without pulling the source packages
  first.
- `--skip-unchanged`: push nothing when the content equals what the image under `--since` was
  published with. Not with `autoTag`.
- `--since=<tag>`: the tag `--skip-unchanged` compares with (default: the tag being published).
  Not with `autoTag`.
- `--dry-run`: check everything, push nothing (no image, no tags, no git tags).

Stdout: one line `<publication id> <tag>` per publication pushed. With `--dry-run`,
`<publication id> push <tag>` or `<publication id> skip` per publication.

```bash
xtralink pub push bplan --tag 1.4.0
```

### pub status

```
xtralink pub status [<id>] [--since=<tag>] [--json]
```

Tells for every publication, or only `<id>`, whether `pub push` would publish something new. It
pulls and pushes nothing: it compares the content of the local mirrors with the image under the
comparison tag, and asks the source packages' remotes for new content like `pkg status`.

- The comparison tag is `--since`, else the configured `since`, else `tag`; `latest` with
  `autoTag`. A publication with none of them is `error`.
- Prints one line per publication: `<id>\t<status>\t<version>\t<outdated sources>`, the version
  being that of the compared image and the outdated sources the packages with new content since
  their last pull, comma-separated. With `--json`, an array of `{id, status, version,
  outdatedSources, to, comparedWith, publishedDigest, localDigest, error}`, empty fields left out.
- Status is `up-to-date` (same content digest), `changed`, `unpublished` (no image under the tag)
  or `error` (a remote could not be read, or a mirror is missing; the others are still checked).
- Exit code `0` if all are `up-to-date` without outdated sources, `2` if any is `changed`,
  `unpublished` or has outdated sources, `1` if any is `error`.

## Workflows

Concepts, steps and actions: [Workflows](workflows.md).

### flow run

```
xtralink flow run <id> [flags]
```

Runs the workflow `<id>`.

- `--input=<name>=<value>`: sets the workflow parameter `<name>`. Repeatable.
- `--workers`: after the workflow, also process the jobs it pushed, like `job process "*"`, until
  interrupted. Meant for development.

The same workflow id cannot run twice at the same time when Redis is configured: the second run
fails with `workflow "<id>" is already running` (s. [Queues](queues.md#workflow-lock)).

```bash
xtralink flow run release --input version=1.4.0
```

### flow get

```
xtralink flow get <id>
```

Prints the configured workflow as JSON.

### flow list

```
xtralink flow list
```

Prints one line per configured workflow: `<id>\t<description>`.

## Jobs

Concepts, job definitions and exclusive jobs: [Jobs](jobs.md). Where jobs are kept:
[Queues](queues.md). With `queue: local` the queue lives in the memory of one process, so `job push`,
`job list` and the other job commands only see the jobs of that process.

### job push

```
xtralink job push <kind> [flags]
```

Pushes a new job of `<kind>` and returns without waiting for it. Needs a queue other processes
can reach: `redis`, or `rpc` with `settings.rpc.url`. With a `local` queue, or `rpc` without a
url, it fails before pushing, since the job would live only inside this process.

- `--inputs=<json>`: inputs as a JSON object (default: none).
- `--label=<text>`: a human-readable label.
- `--priority=<n>`: higher runs first (default: `1000`).

Stdout: `<job id>\t<status>`.

```bash
xtralink job push tiles --inputs '{"layer":"buildings"}'
```

### job status

```
xtralink job status <id>
```

Stdout: `<status>\t<percent>%\t<message>`. The status is one of `ACCEPTED`, `RUNNING`,
`SUCCESSFUL`, `FAILED`, `DISMISSED`. An unknown id fails with `job not found: <id>`.

### job get

```
xtralink job get <id>
```

Prints the job with all its details as JSON.

### job list

```
xtralink job list
```

Prints one line per job: `<id>\t<kind>\t<status>\t<percent>%`.

### job process

```
xtralink job process <kind>
```

Runs the job runner until it gets `SIGINT` or `SIGTERM`.

- `<kind>`: a kind configured under `jobs:`, or `"*"` for every configured kind. `"*"` fails if
  `jobs:` is empty.
- Processes up to `settings.maxConcurrent` partial jobs at once (default: `1`).
- Registers each kind and its defaults in the queue first, so jobs pushed by a process without
  the job definition run all the same.
- With `queue: rpc` and `settings.rpc.listen`, also serves the queue on that address
  (s. [Queues](queues.md#rpc)).

```bash
xtralink job process "*"
```

### job state get

```
xtralink job state get <kind>
```

Prints the run state of an exclusive kind as JSON: `jobId`, `finishedAt` and the `outputs`
carried to the next job. Prints `null` if there is none.

### job state reset

```
xtralink job state reset <kind>
```

Forgets the run state of an exclusive kind, so its next job starts from scratch. Prints nothing.
Not available over RPC: run it in the process that owns the queue (the rpc server).

### job kind get

```
xtralink job kind get <kind>
```

Prints what the processors of `<kind>` registered in the queue as JSON: `partials`, `exclusive`,
`onConflict`, `carryOutputs`, `exclusiveKey`. Prints `null` if no processor has registered it.

### job kind list

```
xtralink job kind list
```

Prints one line per registered kind, sorted by kind:
`<kind>\t<partials>\t<exclusive>\t<onConflict>\t<carryOutputs>\t<exclusiveKey>`. Lists are comma-separated,
unset fields show as `-`.

## Checking

### validate

```
xtralink validate [flags]
```

Checks the config without changing anything: that it loads, that every
workflow's steps name existing actions and fitting packages, and then each
connection it names, in parallel.

```bash
xtralink validate            # exit 1 if anything failed
xtralink validate --offline  # config and workflows only
xtralink validate --json     # for CI
xtralink validate --strict   # warnings fail too
xtralink validate --timeout 30s
```

- `--offline`: only check the config itself, connect to nothing.
- `--timeout=<duration>`: time each connection check may take (default: `10s`).
- `--json`: print the results as a JSON array of `service`, `name`, `status`
  (`ok`, `warn`, `fail`, `skip`) and `detail`.
- `--strict`: fail on warnings too.

Without `--json`, each check is one line, marked `✓` (ok), `!` (warning), `✗` (failed) or `–`
(skipped). A config that does not load is reported as a failed check, not as an error of the
command. A config that defines no packages, publications, workflows or jobs is a warning.

- Packages: the remote can be read with its credentials and the tag exists.
- Publications: the OCI repository grants a token with push scope (a
  missing repository passes, the first push creates it).
- `targetDir`: writable (the nearest existing parent, if not created yet).
- `settings.rpc.url`: answers as a jobs RPC endpoint.
- Redis: connect (TLS, auth, every cluster shard), server version (Redis ≥
  7.0 or compatible Valkey), JSON support, `maxmemory-policy` (a warning
  unless `noeviction`), and access: every command xtralink uses is run on a
  temporary key below each of its key prefixes and on its channels, so ACL
  key and channel patterns are tested as they apply. The keys expire after
  a minute even if validate is interrupted.

The ACL a Redis user needs is listed under [Queues](queues.md#acl).
