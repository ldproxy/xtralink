# Spec: merged publications, extra tags, skip unchanged

Status: agreed 2026-12-10, ready to build. Builds on `publications.md`.

## Why

- Projects like hgdo assemble one config image from several packages (a base image's filesystem, a shared schema image, a project config repo) with hand-written `oras pull` / `crane export` / `cp -r` tasks. xtralink should do that itself.
- Releases should not be pushed when nothing changed since the last one.

## Target configuration

```yaml
packages:
  - id: xs-nav-wfs-base
    type: OCI
    format: artifact               # like `oras pull`, .tar.gz layers unpacked
    url: oci://docker.dl.interactive-instruments.de/aaa-suite-cloud/aaa-suite-alkis-vereinf
    tag: latest
  - id: xs-proj
    type: OCI
    format: image                  # container root filesystem, like `crane export`
    url: oci://docker.dl.interactive-instruments.de/xtraserver-cloud/xtraserver
    tag: latest
    path: opt/xtraserver/share/proj
  # ...

publications:
  - id: xs-nav-wfs
    to: oci://oci.iide.io/hgdo/config/xs-nav-wfs
    tag: next
    alsoTag: [latest]
    sources:                       # applied in order, later wins on the same file
      - from: xs-nav-wfs-base
        path: opt/xtraserver/projects/AAA-Suite
        include: [config/**, www/**]
      - from: xs-base
        path: opt/xtraserver/share
        include: [schema/**]
        into: www
      - from: xs-nav-wfs-config
        include: [config/**, custom-config/**, proj/**, www/schema/**]
```

## Requirements

### OCI package formats
1. OCI packages get `format`: `xtrapkg` (default, today's behaviour, unchanged), `artifact`, `image`. Anything else is a config error.
2. `artifact`: fetch every layer of the manifest (resolving an index to the host platform, falling back to the first manifest, as for xtrapkg). A layer whose media type or `org.opencontainers.image.title` marks it as tar+gzip or tar is unpacked into the content root; any other layer is written as a file named by its title (layers without a title are an error). This must reproduce what `oras pull` followed by `tar -xzf *.tar.gz` gives today.
3. `image`: the container image's root filesystem. Layers applied in order, honouring OCI whiteouts (`.wh.<name>` deletes, `.wh..wh..opq` makes a directory opaque). Resolve an index to `linux/<host arch>`, falling back to `linux/amd64`. This must reproduce what `crane export` gives.
4. For both: the extracted content is cached by manifest digest, so an unchanged image is not downloaded or unpacked again; `path` and the package filters apply to the extracted content as for every package. Extraction refuses entries (and symlinks) escaping the root, as the xtrapkg extraction already does.

### Merged publications
5. A publication has either `from` (+ `include`/`exclude`, today's form) or `sources`, never both; neither is a config error. `from` is shorthand for a single source.
6. Each source: `from` (package id, required), `path` (subdirectory of the package's mirror, optional), `include`/`exclude` (relative to `path`), `into` (subdirectory of the published content, optional). `path` and `into` must be relative and must not leave their root.
7. Sources are applied in order; a file from a later source replaces the same path from an earlier one. A file in one source where an earlier one has a directory (or the reverse) is an error naming both sources. `.git` and `.xtralink` are always excluded.
8. The merged file set is built in memory/streamed into the layer like the single-source case, without a merged copy on disk.
9. Every package referenced by any selected publication is pulled at most once per `publish` run (extends today's rule to sources).
10. `gitTag: true` requires at least one GIT source and tags every GIT source with `<publication id>/<tag>`, each on its own pulled commit. All tags are checked before the image push, as today.

### Extra tags
11. Publications get `alsoTag` (list); the CLI gets `--also-tag <tag>` (repeatable). The CLI flag, when given, replaces the configured list. The pushed index is additionally tagged with each of them in the registry without uploading anything again. `gitTag` only ever uses the main tag.

### Skip unchanged
12. Every publish adds an annotation `de.ii.xtralink.content-digest` to the index: `sha256:` over the sorted final file set, each entry being path, file mode (permission bits plus type), and sha256 of the content for files or the link target for symlinks. Timestamps and ownership are not part of it, so the same content checked out again gives the same digest.
13. `publish --skip-unchanged [--since <tag>]` resolves `<to>:<since>` (default: the main tag being published), reads that annotation, and if it equals the new content digest pushes nothing: no main tag, no extra tags, no git tag. It logs that the publication is unchanged and which tag it compared against, and exits 0. A missing tag or a missing annotation counts as changed.
14. The content digest is computed before anything is pushed; `--skip-unchanged` costs no upload.

### Docs
15. README: package formats, `sources`, `alsoTag`/`--also-tag`, `--skip-unchanged`/`--since`, with the release example `publish --tag v1.3.0 --also-tag latest --skip-unchanged --since latest` and the note that a hotfix of an older line should not pass `--also-tag latest`.
16. A worked example `docs/examples/merge.md` translating hgdo's `merge-nav-wfs` and `merge-alkis-wms` tasks (below) into packages and publications.

Reference, the tasks being replaced:

```sh
# pull-oras
oras pull .../aaa-suite-cloud/aaa-suite-alkis-vereinf:latest -o ./xs-nav-wfs-base  && untar *.tar.gz
oras pull .../aaa-suite-cloud/aaa-suite-alkis-wms:dev-2026.722.1549 -o ./xs-alkis-wms-base && untar
oras pull .../xtraserver-cloud/xtraserver-shared-schema:latest -o ./xs-base && untar
crane export .../xtraserver-cloud/xtraserver:latest - | tar -xf - opt/xtraserver/share/proj   # -> ./xs-proj

# merge-alkis-wms
cp -r xs-alkis-wms-base/opt/xtraserver/projects/AAA-Suite/config  xs-alkis-wms/
cp -r xs-alkis-wms-base/opt/xtraserver/projects/AAA-Suite/www     xs-alkis-wms/
cp -r xs-base/opt/xtraserver/share/schema                         xs-alkis-wms/www/
cp -r xs-alkis-wms-config/custom-config                           xs-alkis-wms/
cp -r xs-alkis-wms-config/www-hgdo/*  xs-alkis-wms/www/wms-resources/external-graphics/alkis/wms/

# merge-nav-wfs
cp -r xs-nav-wfs-base/opt/xtraserver/projects/AAA-Suite/config    xs-nav-wfs/
cp -r xs-nav-wfs-base/opt/xtraserver/projects/AAA-Suite/www       xs-nav-wfs/
cp -r xs-base/opt/xtraserver/share/schema                         xs-nav-wfs/www/
cp -r xs-proj/opt/xtraserver/share/proj                           xs-nav-wfs/
cp -r xs-nav-wfs-config/config                                    xs-nav-wfs/
cp -r xs-nav-wfs-config/custom-config                             xs-nav-wfs/
cp -r xs-nav-wfs-config/proj                                      xs-nav-wfs/
cp -r xs-nav-wfs-config/www/schema                                xs-nav-wfs/www/
```

## Done when

- `go test ./...` passes, `go vet ./...` clean, `gofmt -l .` empty.
- Tests against the in-process registry (`lib/drivers/registrytest`, extend it as needed) for: `artifact` format (tar.gz layer unpacked, plain titled layer written as file, untitled layer error), `image` format (multi-layer with a whiteout and an opaque dir; escape refused), cache hit on unchanged manifest digest.
- Tests for sources: order and later-wins, file/directory conflict error, `path`/`into`, `from` shorthand equivalence, config validation (both/neither of `from`/`sources`, escaping `path`/`into`, unknown package), one pull per package across sources and publications, `gitTag` across two GIT sources.
- An end-to-end test that builds the `merge-nav-wfs` layout from fixture packages (an `artifact` base, an `image` with `opt/xtraserver/share/proj`, a GIT config repo) and asserts the published file tree equals what the `cp -r` sequence above produces on the same fixtures.
- Tests for extra tags (index reachable under every tag, one upload) and skip-unchanged: same content → nothing pushed and no git tag; changed content → pushed; missing `--since` tag or annotation → pushed; digest stable across a fresh re-clone (timestamps differ, digest equal).

## Out of scope

- Semver-aware lookup of the "last release"; guarding `latest` against moving backwards.
- Publishing formats other than xtrapkg.
