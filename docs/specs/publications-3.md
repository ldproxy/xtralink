# Spec: autoTag (calver releases)

Status: agreed 2026-12-10, ready to build. Builds on `publications.md` and `publications-2.md`, plus commit 56dfdf9 (skipUnchanged/since in the config, no default tag).

## Why

Releases should need no hand-picked version: publish when the content changed, under the next calendar version, and move `latest` along.

## Configuration

```yaml
publications:
  - id: ldp-dhk-oci
    from: ldp-dhk
    to: oci://oci.iide.io/hgdo/configs/ldp-dhk
    autoTag: true
    alsoTag: [stable]   # optional, adds to the implied latest
```

## Requirements

1. `autoTag: true` on a publication implies `alsoTag` contains `latest`, `skipUnchanged: true` and `since: latest`. Configuring `tag`, `skipUnchanged` or `since` next to it is a config error. Extra `alsoTag` entries are allowed and added (no duplicate `latest`).
2. Every publish (autoTag or not) writes the annotation `org.opencontainers.image.version` with the main tag on the index, next to the existing content digest annotation.
3. The version is `<year>.<month>.<counter>`, valid semver: year in full, month without a leading zero, counter starting at 100. The month is taken in UTC at publish time.
4. The next version comes from the index under `latest`, read in the same request as its content digest: if its version annotation parses as a calver of the current UTC month, the counter is that plus one. Otherwise (no `latest`, no annotation, unparseable, an earlier month, a later month) it is `<this year>.<this month>.100`.
5. Skip unchanged applies first: when the content digest equals `latest`'s, nothing is pushed and no version is computed or logged as released; the log says unchanged and names the version on `latest`.
6. Before pushing, if the computed tag already exists in the repository, fail without pushing anything (protects against two parallel runs and hand-pushed tags).
7. `--tag` with an autoTag publication is an error before anything is pulled. `--also-tag` replaces only the extra `alsoTag` entries; `latest` stays. `--since` and `--skip-unchanged` with autoTag are errors (it fixes both).
8. `gitTag` works unchanged with the computed tag (`<id>/<version>`).
9. The released version is logged, and `publish` prints it on stdout as `<publication id> <version>` for each publication that was pushed, so scripts can pick it up. Unchanged publications print nothing.
10. README: autoTag section with the version scheme, the monthly reset, UTC, the existing-tag guard, and the hgdo-style example.

## Done when

- `go test ./...` passes, `go vet ./...` clean, `gofmt -l .` empty.
- Tests with an injectable clock: first release → `Y.M.100` + `latest`; second changed release same month → `.101`; unchanged → nothing pushed, nothing printed; new month → `.100`; `latest` with an unparseable or foreign version → `.100`; computed tag already exists → error, nothing pushed; config errors for `tag`/`skipUnchanged`/`since` next to `autoTag`; `--tag`/`--since`/`--skip-unchanged` errors; version annotation present on every publish; gitTag with autoTag; stdout output.
- Leading-zero check: a December and a September release produce `2026.12.x` and `2026.9.x`.

## Out of scope

- Other version schemes, a configurable start counter, local-time months.
