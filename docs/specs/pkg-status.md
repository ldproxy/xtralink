# Spec: pkg status

Status: agreed 2026-12-17.

## Why

A caller that wants to pull only when a remote has new content has to pull to find out. Each
driver already compares the remote against something before it downloads (GIT the ls-remote hash,
OCI the layer or manifest digest, S3 a signature of the object listing), but only against its own
cache in the temp directory. That cache is keyed by URL and ref, not by package, so a fresh cache
says nothing about whether a package's target is current, and a wiped cache looks like a change.

## Example

```sh
xtralink pkg status            # all packages
xtralink pkg status bplan      # one package
xtralink pkg status --json

xtralink pkg status bplan || xtralink pkg pull bplan
```

```
bplan	GIT	changed	3f2a9c1e0b7d55aa…	8e41d07c5a92e0f1…
fplan	OCI	up-to-date	sha256:9b0c…	sha256:9b0c…
inbox	S3	never-pulled		c81e728d9d4c33b0…
```

## Requirements

### Revision

1. Every sync driver can tell a package's remote revision without downloading content:
   - GIT: the hash the package's branch or tag points to (ls-remote).
   - OCI: the digest of the first layer for `xtrapkg`, the digest of the platform manifest for
     `artifact` and `image`, the same values `Sync` compares its cache with.
   - S3: a hash of the object listing under the package's prefix (key, ETag, size, modification
     time), the same signature `Sync` compares its cache with.
   - FS: a hash of the source directory's file list with size and modification time.
2. `pkg pull` (and the workflow action `pkg:pull`) reads the revision before it syncs and records it
   in `<targetDir>/.xtralink/manifests/<id>.revision` after a successful sync. Read before, so a
   change that lands during the pull shows up as `changed` next time instead of being missed.

### Command

3. `xtralink pkg status [<id>] [--json]` reports per package:
   - `up-to-date`: the remote revision equals the recorded one.
   - `changed`: it differs.
   - `never-pulled`: no revision is recorded. This includes packages pulled before this feature.
   - `error`: the remote revision could not be read. The error is reported, the other packages are
     still checked.
4. Without `--json` it prints one line per package, `<id>\t<type>\t<status>\t<pulled>\t<remote>`,
   like the other list commands. With `--json` it prints an array of
   `{id, type, status, pulled, remote, error}`, with empty fields left out.
5. Exit code: 0 when every package is `up-to-date`, 2 when at least one is `changed` or
   `never-pulled`, 1 when at least one is `error` or the command fails (unknown id, no packages).
6. It never writes to the target directory.

## Limits

- GIT and OCI packages with `path`, and any package with a filter, report a change of the whole
  ref, image or prefix, even if their part did not change. Narrowing that for GIT would mean
  fetching trees, which `status` is meant to avoid.
- `status` compares with the remote only. Local edits to a mirror are not reported.
