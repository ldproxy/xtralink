# xtralink

`xtralink` synchronizes content from external sources into a local target directory,
and publishes parts of it as OCI images. It also runs workflows and jobs on that content,
locally or distributed over Redis.

Package types: `GIT`, `OCI`, `S3` and `FS` (a local directory, mainly for testing).

## Getting started

Build the CLI (the toolchain is pinned in `mise.toml`):

```bash
mise install
mise run build-cli   # → dist/xtralink
```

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

Check the config and its connections, then pull:

```bash
xtralink validate
xtralink pkg pull
```

The content of `configs` is now in `./configs`. From here, see the [guide](docs/guide/README.md):
[packages](docs/guide/packages.md), [publishing](docs/guide/publish.md),
[workflows](docs/guide/workflows.md), [jobs](docs/guide/jobs.md) and the full
[command reference](docs/guide/commands.md).

## Development

```bash
mise run build       # CLI and shared library (dist/)
mise run test        # Go tests
mise run test-node   # Node FFI tests (builds the library first)
mise run genffi      # regenerate FFI bindings from genffi.config.ts
```

Integration tests of the drivers:

```bash
go test ./lib/drivers -run TestIntegrationSync_ -v -count=1
```

Git and OCI caches live in `"$TMPDIR"xtralink-cache/git` and `"$TMPDIR"xtralink-cache/oci`.

Design notes are in [docs/specs](docs/specs), worked examples in [docs/examples](docs/examples).
