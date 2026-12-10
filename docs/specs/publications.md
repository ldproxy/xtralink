# Spec: publications, filters, shared credentials

Status: agreed 2026-12-10, ready to build.

## Why

- Pulling from git and pushing to OCI only works by declaring the OCI target as a package and linking the two through the local path. `pkg pull` (all) then also tries to pull every push target.
- There is no way to publish different parts of one repo as different images.
- The same registry login has to be repeated per package (`USER_<ID>` / `PASSWORD_<ID>`).
- The CLI `pkg push` (build a new OCI artifact) and the workflow `pkg:push` (sync a package back to its own remote) mean different things.

## Target configuration

```yaml
credentials:
  - match: ghcr.io/my-org          # URL prefix, scheme ignored, longest match wins
    user: ${GHCR_USER}
    password: ${GHCR_TOKEN}
  - match: github.com/my-org
    user: ${GH_USER}
    password: ${GH_TOKEN}

packages:                          # sources only
  - id: configs
    type: GIT
    url: https://github.com/my-org/configs.git
    tag: main
    include: ["**/*.yml"]          # optional, applies to the pulled mirror
    exclude: ["drafts/**"]

publications:
  - id: bplan
    from: configs                  # id of a package
    include: ["bplan/**", "shared/**"]
    exclude: ["**/*.md"]
    to: oci://ghcr.io/my-org/bplan
    tag: 1.4.0                     # CLI --tag overrides
    gitTag: true                   # only valid when `from` is a GIT package
```

## Requirements

### Credentials
1. Top-level `credentials` list: `match`, `user`, `password`. Resolution for any URL (package or publication target): explicit `user`/`password` on the entry wins, else the longest `match` that is a prefix of the URL (scheme stripped, compared on host + path segment boundaries, so `ghcr.io/my-org` does not match `ghcr.io/my-org-other`), else for OCI the docker config (`~/.docker/config.json`, or `$DOCKER_CONFIG`), else anonymous.
2. `${VAR}` expansion in all string values of the config, from env and the auto-loaded `.env`. An unset variable is a load error naming the variable and the key. `$$` escapes a literal `$`.
3. `USER_<ID>` / `PASSWORD_<ID>` resolution is removed. No compatibility shim.

### Filters
4. One filter type (`include`, `exclude`; doublestar globs, slash-separated, relative to the content root after `path`). Empty `include` = everything. `exclude` wins over `include`.
5. `.git` (and `.xtralink`) are always excluded from anything published, regardless of filters.
6. On `packages`, filters restrict what lands in the local mirror. On `publications`, they restrict what goes into the image, applied while building the layer, without copying a filtered tree to disk.

### Publications
7. `publications` is a top-level list: `id` (unique, also unique against package ids), `from` (must reference an existing package), `to` (OCI URL), `tag` (default `latest`), `include`, `exclude`, `gitTag`. Validated at config load.
8. New command `xtralink publish [id] [--tag <tag>] [--no-sync]`. Without id: all publications. Each source package is pulled at most once per invocation, even when several publications share it. `--no-sync` skips the pull and uses the existing mirror.
9. The image format stays what `Push` produces today (xtrapkg artifact type, index over amd64/arm64), and the published content is exactly the filtered file set.

### Git tag on publish
10. With `gitTag: true`, after a successful image push, create an annotated tag `<publication id>/<tag>` on the commit that was pulled, with the image digest in the tag message, and push it to the source remote using the resolved git credentials.
11. Refuse (config error, or CLI error when the tag comes from `--tag`) to git-tag `latest`. An existing git tag with the same name pointing at the same commit is success; pointing at a different commit is an error. Never force-push.
12. `gitTag` on a publication whose `from` is not GIT is a config error.

### CLI push
13. `xtralink pkg push <id>` behaves exactly like the workflow action `pkg:push`: sync the local mirror's changes back to the package's own remote using the manifest (FS/S3 only, same errors). Both call one shared function. The old CLI push (source/target/tag) is removed.

### Bug fixes found in review
14. A GIT package without `path` must not end up with `.git` inside anything published (covered by 5; add a test).
15. `pkg pull` of an image produced by `publish` must work: pull currently resolves the tag, decodes it as a manifest and expects an `archive/zip` first layer, but publish writes an index with a tar+gzip layer. Pull must accept an index (pick the manifest for the host arch, fall back to the first) and a tar+gzip layer, while keeping zip support for existing images.

### Docs
16. README rewritten for the new schema (`credentials`, filters, `publications`, `publish`, `pkg push`). Remove the `USER_<ID>` section.

## Done when

- `go test ./...` passes, `go vet ./...` clean.
- Unit tests for: credential matching (longest prefix, segment boundary, explicit override, docker config fallback), `${VAR}` expansion (set, unset error, `$$`), filter matching (include/exclude precedence, always-excluded `.git`), config validation (unknown `from`, duplicate ids, `gitTag` on non-GIT, `gitTag` with `latest`), single pull per source across several publications, CLI `pkg push` and `pkg:push` sharing one code path.
- A round-trip test against a local registry (e.g. `oras`' in-memory or a `registry:2` test target, whatever the existing OCI tests use): publish from an FS or local git source with filters → pull it back as an OCI package → mirror contains exactly the filtered files, no `.git`.
- A git-tag test against a local bare repo: publish with `gitTag` creates `<id>/<tag>` on the pulled commit; a second identical publish succeeds; a different commit with the same tag fails.

## Out of scope

- A workflow action for publishing.
- Moving tags (`latest`) in git.
- Other push targets than OCI.
