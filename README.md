# xtralink

A cloud native glue tool.

Complex systems are built from many tools, and most of them are not cloud native: they read
and write local files, take arguments and exit with a status. Teaching each of them to talk
to S3, to OCI registries, to a job queue or to each other makes every tool bigger and every
integration specific. xtralink keeps the tools simple and does the wiring instead.

It pulls the content a tool needs from Git, OCI registries and S3 into local directories.
It runs the tool as a step in a declarative workflow, passing it inputs and reading its
outputs. It carries the results back to where they belong, or publishes them as OCI images.
Workflows run directly or as queued jobs across a cluster. The whole system is described in
one `.xtralink.yml`, which `xtralink validate` checks, connections included.

## What it's for

- **Connecting tools that don't know each other.** One tool's output becomes another's
  input through a [workflow](docs/guide/workflows.md). Neither needs an API client for the
  other or for the storage between them.
- **Giving file-based tools a cloud backend.** A command-line tool works on a local
  directory. xtralink pulls it from S3 beforehand and pushes the changes afterwards, so the
  tool never needs an S3 client (s. [packages](docs/guide/packages.md)).
- **Serving configuration to applications.** Assemble an application's configuration from
  several repositories and images into the directory it reads, in place of chains of
  `git clone`, `oras pull` and `cp -r` (s. [example](docs/examples/merge.md)).
- **Releasing content as images.** [Publish](docs/guide/publish.md) selected parts of a Git
  repository as OCI images. An image is only pushed when its content changed. Versions can be
  calendar-based, and the source commit can be tagged.
- **Running jobs across a cluster.** Queue workflow runs and process them on any number of
  workers. Jobs can be made to run one at a time, and each run can hand state to the next
  (s. [jobs](docs/guide/jobs.md)).
- **Embedding the queue.** Applications in Node or Java push and process the same jobs
  through the [shared library](docs/guide/library.md).

## Getting started

xtralink is published as a container image, `ghcr.io/ldproxy/xtralink`, for `linux/amd64` and
`linux/arm64`.

Describe what to fetch in `.xtralink.yml`:

```yaml
settings:
  targetDir: .

packages:
  - type: GIT
    id: configs
    url: https://github.com/my-org/configs.git
    tag: main
```

Check the config and its connections, then pull, with the current directory mounted:

```bash
alias xtralink='docker run --rm --user "$(id -u):$(id -g)" -v "$PWD:/work" -w /work ghcr.io/ldproxy/xtralink:next'

xtralink validate
xtralink pkg pull
```

The content of `configs` is now in `./configs`. Credentials and other secrets are passed as
environment variables (`-e GH_TOKEN`, s. [credentials](docs/guide/credentials.md)).

From here, see the [guide](docs/guide/README.md) and the [command reference](docs/guide/commands.md).

## Development

The toolchain is pinned in `mise.toml`:

```bash
mise install
mise run build-cli   # dist/xtralink
mise run build       # CLI and shared library
mise run test        # Go tests
mise run test-node   # Node FFI tests (builds the library first)
mise run genffi      # regenerate FFI bindings from genffi.config.ts
docker build -t xtralink .
```

Integration tests of the drivers:

```bash
go test ./lib/drivers -run TestIntegrationSync_ -v -count=1
```

Git and OCI caches live in `"$TMPDIR"xtralink-cache/git` and `"$TMPDIR"xtralink-cache/oci`.

Design notes are in [docs/specs](docs/specs), worked examples in [docs/examples](docs/examples).
