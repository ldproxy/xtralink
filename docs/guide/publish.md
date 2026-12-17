# Publishing

`pub push` builds an OCI image from the local mirrors of packages and pushes it to the publication's
`to` repository. Different publications can publish different parts of the same package.

## Publications

- `id`: unique among publications and packages. Required.
- `to`: the OCI repository, e.g. `oci://ghcr.io/my-org/bplan`. Required.
- `from`, `include`, `exclude`: one package and the files of its mirror to publish
  (s. [Filters](filters.md)). Or `sources`, s. [Merging several packages](#merging-several-packages).
- `tag`: the main tag. Without it, `pub push` needs `--tag`.
- `alsoTag`: more tags for the same image.
- `skipUnchanged`, `since`: s. [Skip unchanged](#skip-unchanged).
- `autoTag`: s. [autoTag](#autotag-calendar-versions).
- `gitTag`: s. [Git tags](#git-tags).
- `title`, `description`: s. [Labels](#labels).

The full schema is in [Configuration](configuration.md). The login for `to` comes from the
`credentials` entry matching it, else the docker config (s. [Credentials](credentials.md)).

```yaml
packages:
  - id: configs
    type: GIT
    url: https://github.com/my-org/configs.git
    tag: main

publications:
  - id: bplan
    from: configs
    include: ["bplan/**", "shared/**"]
    exclude: ["**/*.md"]
    to: oci://ghcr.io/my-org/bplan
    tag: 1.4.0
    gitTag: true
```

```bash
xtralink pub push            # all publications
xtralink pub push bplan      # one publication
xtralink pub push bplan --tag 1.4.1
xtralink pub push --no-sync  # use the existing mirrors, do not pull
```

## Flags

- `--tag`: the main tag, instead of the configured `tag`. Not with `autoTag`.
- `--also-tag` (repeatable): the extra tags, instead of the configured `alsoTag` list.
- `-n`, `--no-sync`: publish the existing mirrors without pulling the packages first. A mirror that
  does not exist is an error.
- `--skip-unchanged`: push nothing when the content is unchanged, s. [Skip unchanged](#skip-unchanged).
  Not with `autoTag`.
- `--since`: the tag `--skip-unchanged` compares with. Only with `--skip-unchanged` or a configured
  `skipUnchanged`. Not with `autoTag`.
- `--dry-run`: run every check, but push nothing: no image, no extra tags, no git tags. Prints
  `<publication id> push <version>` or `<publication id> skip` (unchanged content) per publication.
  Without `--no-sync`, the packages are still pulled first, so the answer is about their current
  content.

`xtralink pub status` tells without pulling or pushing whether `pub push` would publish something
new, s. [Commands](commands.md#pub-status).

## What it does

- Without `--no-sync`, the packages published from are pulled first, each once, however many
  publications and sources share it.
- The options are checked before anything is pulled or pushed: a publication without a tag, an
  invalid `--tag` or `--also-tag`, or `--since` without skipping unchanged content fails at once.
- For every publication it pushes, `pub push` prints `<publication id> <version>` on stdout, the
  version being the main tag. Logs go to stderr, so stdout carries only these lines.
- Every published index records its main tag as `org.opencontainers.image.version`. The same
  content published under two versions is therefore two indexes with two digests: `latest` gets a
  new digest even when only the version changed. The layer is not uploaded again, nor are the images
  while their [labels](#labels) are unchanged.
- The image is an index over an `amd64` and an `arm64` image with artifact type
  `application/vnd.iide.xtrapkg`, holding exactly the selected files as one tar+gzip layer.
  `.git` and `.xtralink` directories are never included.
- Publications are published in order. The first one that fails stops the run.

## Labels

Every image is labelled with these OCI annotations. A label without a value is left out.

| Label                                  | Value                                               |
| -------------------------------------- | --------------------------------------------------- |
| `org.opencontainers.image.title`       | `title`, default: the publication `id`              |
| `org.opencontainers.image.description` | `description`                                       |
| `org.opencontainers.image.vendor`      | `settings.publish.vendor`                           |
| `org.opencontainers.image.licenses`    | `settings.publish.licenses`                         |
| `org.opencontainers.image.revision`    | the commit the GIT sources were pulled at, s. below |
| `org.opencontainers.image.version`     | the main tag                                        |
| `org.opencontainers.image.created`     | the time of the push, UTC                           |

```yaml
settings:
  publish:
    vendor: Example GmbH
    licenses: LicenseRef-Proprietary

publications:
  - id: bplan
    title: Bebauungspläne
    description: Configuration of the Bebauungsplan API
    from: configs
    to: oci://ghcr.io/my-org/bplan
    autoTag: true
```

- `revision` is set when the GIT sources of a publication were all pulled at the same commit,
  however many other sources it has. With GIT sources at different commits, or none, it is left out.
- Title, description, vendor, licenses and revision are image config labels (what
  `docker inspect` shows) and annotations of the index (what registries show). Version and created
  are annotations of the index only.
- Skipping unchanged content compares the content only. A publication whose labels changed but whose
  content did not is still skipped.

## Merging several packages

With `sources`, one image is assembled from several packages, replacing `cp -r` sequences:

```yaml
publications:
  - id: xs-nav-wfs
    to: oci://oci.example.net/hgdo/config/xs-nav-wfs
    tag: next
    sources: # applied in order, later wins on the same file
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

- `path` is the directory of the package's mirror a source starts at; its filters are relative to it.
- `into` is the directory of the image its files go to.
- A file from a later source replaces the same file from an earlier one. A file in one source
  where an earlier one has a directory (or the reverse) is an error naming both sources.
- `from` with `include`/`exclude` on the publication is shorthand for a single source.

[docs/examples/merge.md](../examples/merge.md) translates two complete merge tasks.

## Extra tags

`alsoTag` (or `--also-tag`, repeatable, which replaces the configured list) tags the pushed image
under more names. The image is uploaded once; the extra tags only point at it. `--tag` and
`--also-tag` must be valid image tags, checked before anything is pulled or pushed.

## Skip unchanged

Every published index carries the annotation `de.ii.xtralink.content-digest`: a sha256 over the
published files - their paths, whether they are executable, and their contents (or symlink
targets), not their timestamps or the umask they were checked out with - so the same content
checked out again has the same digest.

`--skip-unchanged` compares it with the image under `--since` (default: the tag being published).
If they are equal, nothing is pushed - no tag, no extra tags, no git tag - and `pub push` logs that
the publication is unchanged and which tag it was compared with. A missing tag, or an image without
the annotation, counts as changed. The comparison costs no upload.

A release that is only published when something changed:

```bash
xtralink pub push xs-nav-wfs --tag v1.3.0 --also-tag latest --skip-unchanged --since latest
```

The same, with everything but the version configured. Leaving out `tag` makes `--tag` required, so
a release can't go out under a forgotten default:

```yaml
publications:
  - id: xs-nav-wfs
    # ...
    alsoTag: [latest]
    skipUnchanged: true
    since: latest
```

```bash
xtralink pub push xs-nav-wfs --tag v1.3.0
```

`--skip-unchanged` adds to a configured `skipUnchanged` but can't turn it off; `--since` replaces
the configured `since`.

A hotfix of an older line must not pass `--also-tag latest`: `latest` would move back to the older line.

## autoTag (calendar versions)

With `autoTag: true`, a release needs no hand-picked version. The publication is pushed only when
its content changed, under the next calendar version, and `latest` moves along:

```yaml
publications:
  - id: ldp-dhk-oci
    from: ldp-dhk
    to: oci://oci.iide.io/hgdo/configs/ldp-dhk
    autoTag: true
    alsoTag: [stable]   # optional, adds to the implied latest
```

```bash
xtralink pub push ldp-dhk-oci   # prints e.g. "ldp-dhk-oci 2026.12.101" when it released
```

- The version is `<year>.<month>.<counter>`, valid semver: `2026.12.100`, `2026.9.101` (the month
  has no leading zero). The month is taken in UTC at publish time.
- The counter starts at `100` every month. The next one is one more than the highest version of
  the current month among the repository's tags, else `<year>.<month>.100`. Tags of another month
  or another form (`2026.09.100`, `v1.3.0`) don't count. `latest` doesn't decide the counter, so
  moving it back to an older release (or a `latest` from another month after clock skew) does not
  block the next release.
- `autoTag` implies `alsoTag: [latest]`, `skipUnchanged: true` and `since: latest`. Setting `tag`,
  `skipUnchanged` (even `false`) or `since` next to it is a config error; more `alsoTag` entries
  are added.
- Unchanged content (compared with `latest`) pushes nothing and prints nothing; the log says
  unchanged and names the version on `latest`.
- Two runs at the same time are caught on a best-effort basis, not prevented: there is no lock.
  If the computed tag already exists just before the push, `pub push` fails without pushing. After
  the push, it checks that the version and `latest` still point at the image just pushed, and fails
  loudly (before any git tag) if another run took either in between.
- `--tag`, `--since` and `--skip-unchanged` are errors with an `autoTag` publication named by id.
  When publishing all publications, they apply to the others, and each `autoTag` publication logs
  that it ignores them. `--also-tag` replaces only the extra tags; `latest` stays.
- `gitTag: true` tags `<publication id>/<version>`, e.g. `ldp-dhk-oci/2026.12.101`.

## Git tags

With `gitTag: true`, after the image is pushed, the commit that was pulled of every `GIT` source is
tagged `<publication id>/<tag>` (e.g. `bplan/1.4.0`), with the image digest in the tag message,
and the tag is pushed to that package's remote with the package's credentials.

- Only for publications with at least one `GIT` source, and never for the tag `latest`.
- Only the main tag is used, never the `alsoTag` ones.
- `GIT` packages from the same repository get one tag. They must have been pulled at the same
  commit; otherwise `pub push` fails, naming both, before anything is pushed.
- A tag of that name already on the same commit counts as success; on another commit it is an
  error, reported before the image is pushed. Tags are never force-pushed.
