# xtralink

`xtralink` synchronizes content from external sources into a local target directory,
and publishes parts of it as OCI images.
Supported package types:

- `GIT`
- `OCI`
- `S3`
- `FS` (a local directory, mainly for testing)

Main commands:

- `pkg pull` (synchronize configured packages)
- `pkg push` (carry the local changes of an FS/S3 package back to its remote)
- `pkg inspect` (analyze one package and print JSON report)
- `publish` (publish parts of packages as OCI images)

## What does the tool do?

- Reads a YAML control configuration (`.xtralink.yml`).
- Processes all entries under `packages`.
- Fetches/updates content depending on the remote type.
- Mirrors the result into your target (`targetDir` + `localPath`).
- Publishes the entries under `publications` as OCI images.

## Configuration schema

```yaml
settings:
  targetDir: .
  queue: local|redis|rpc # optional (default: local)
  cluster: "..." # optional, scopes Redis keys (default: hostname)
  redis: # needed for queue: redis; also enables the workflow lock
    nodes: ["host:6379"] # more than one switches to cluster mode
    clusterMode: false # optional; true for a cluster behind one address
    user: "..." # optional, ACL user; needs password (leave out for certificate auth)
    password: "..." # optional, e.g. ${REDIS_PASSWORD}
    db: 0 # optional (default: 0), not in cluster mode
    tls: # optional; present (even empty) turns TLS on
      ca: "..." # optional, PEM file; default: system roots
      cert: "..." # optional, client certificate (PEM), with key
      key: "..."
      serverName: "..." # optional, when it differs from the node host; for a cluster behind a service, the service name
      insecureSkipVerify: false
  # shorthand without auth: redis: ["host:6379"]
  # Keys and channels are named xtralink:{<cluster>}:... - the braces keep
  # them in one Redis Cluster hash slot.

credentials:
  - match: "..." # URL prefix the login is used for
    user: "..."
    password: "..."

packages: # sources only
  - type: GIT|OCI|S3|FS
    id: "..."
    url: "..."
    tag: "..." # optional (e.g. branch/tag/ref)
    user: "..." # optional, overrides credentials
    password: "..." # optional, overrides credentials
    path: "..." # optional, directory subpath only
    localPath: "..." # optional, target path relative to targetDir (default: id)
    include: ["..."] # optional, s. Filters
    exclude: ["..."] # optional, s. Filters
    format: xtrapkg|artifact|image # optional, OCI only (default: xtrapkg), s. OCI

publications:
  - id: "..." # unique, also among package ids
    to: "..." # OCI repository, e.g. oci://ghcr.io/my-org/bplan
    tag: "..." # optional; without it, publish needs --tag
    alsoTag: ["..."] # optional, more tags for the same image
    skipUnchanged: true # optional, like --skip-unchanged
    since: "..." # optional, like --since (needs skipUnchanged)
    gitTag: true # optional, needs at least one GIT source
    # either one package ...
    from: "..." # id of a package
    include: ["..."] # optional, s. Filters
    exclude: ["..."] # optional, s. Filters
    # ... or several, merged in order
    sources:
      - from: "..." # id of a package
        path: "..." # optional, directory of the package's mirror to start at
        include: ["..."] # optional, relative to path
        exclude: ["..."] # optional, relative to path
        into: "..." # optional, directory of the image to put the files in
```

### Important fields

- `targetDir`: Base target directory for all packages.
- `localPath`: Optional target path relative to `targetDir`.
  - Default: the package `id`.
- `path`: optional subdirectory in the remote content.
  - Must point to a **directory** (not a single file).

## Credentials

A login is resolved per URL, for packages and publication targets alike:

1. `user` / `password` directly on the package.
2. Otherwise the `credentials` entry whose `match` is the longest prefix of the URL.
   The scheme is ignored, and only whole host and path segments count:
   `ghcr.io/my-org` matches `oci://ghcr.io/my-org/bplan`, but not `ghcr.io/my-org-other/bplan`.
3. Otherwise, for OCI, the docker config (`$DOCKER_CONFIG/config.json`, or `~/.docker/config.json`).
4. Otherwise anonymous access.

```yaml
credentials:
  - match: ghcr.io/my-org
    user: ${GHCR_USER}
    password: ${GHCR_TOKEN}
  - match: github.com/my-org
    user: ${GH_USER}
    password: ${GH_TOKEN}
```

For S3, the access key and secret are the `user` and `password`.

### Environment variables

`${VAR}` in any value of the configuration is replaced by the environment variable `VAR`.
A variable that is not set is an error when the configuration is loaded, naming the variable
and the key. `$$` stands for a literal `$`.

The `workflows` and `jobs` sections are the exception: they use `${...}` for their own
templates, which are resolved when a workflow runs. There, `${env.VAR}` reads the environment
of the process running the workflow (for a job, the processor, not the pusher). An unset
variable is an error, unless it has a default (`${env.VAR ?? 'fallback'}`) or is used as a
condition, where it counts as false.

If a `.env` file exists in the working directory, `xtralink` loads it automatically,
so variables can be defined there without shell `export` commands.

## Filters

Packages and publication sources take the same two optional lists of
[doublestar](https://github.com/bmatcuk/doublestar) globs, matched against slash-separated paths
relative to the content root (after `path`):

- `include`: only matching files are selected. Empty means everything.
- `exclude`: matching files are left out, even when they match `include`.

`*` stays within one path segment, `**` spans any number of them.
`.git` and `.xtralink` directories are always left out of anything published, whatever the filters say.

On a package, the filters restrict what lands in the local mirror: whatever else is in it is deleted.
That is why a filtered package's mirror may not be `targetDir` itself or contain another package's mirror.
On a publication source, they restrict what of it goes into the image.

Symlinks are published and pulled as symlinks. One pointing outside the content is an error.
A `path` may run through a symlink, as long as it stays inside the package's content.

Pulled files keep the permissions their image gives them. Published files are packed like git
checks them out: `0755` when executable, `0644` otherwise.

## Examples by type

### GIT

```yaml
packages:
  - type: GIT
    id: git-base
    url: https://github.com/example/repo.git
    tag: main
    path: configs/base
    localPath: config/synced/repo-base
```

### OCI

```yaml
packages:
  - type: OCI
    id: talos
    url: oci://ghcr.io/example/repo
    tag: "0.9.3"
    localPath: config/synced/oci-example-repo
```

`format` says what kind of image the package is:

- `xtrapkg` (default): an image published by `xtralink publish`, or an older one with a zip layer.
- `artifact`: any artifact, pulled like `oras pull` followed by `tar -xzf *.tar.gz`. A layer
  titled `*.tar.gz`, `*.tgz` or `*.tar` is unpacked into the content root, a directory pushed by
  `oras push` is unpacked as that directory, and any other layer is written as a file named by its
  title. A layer without a title is unpacked if its media type is a tar, and an error otherwise.
- `image`: a container image, pulled as its root filesystem like `crane export`. The layers are
  applied in order, honouring whiteouts. From a multi-platform image, `linux/<this machine's
  architecture>` is taken, else `linux/amd64`. An absolute symlink in the image is rewritten to the
  relative one reaching the same file inside the image.

`path` and the filters apply to the pulled content as for any package, e.g. to take one directory
out of a large image:

```yaml
packages:
  - type: OCI
    id: xs-proj
    format: image
    url: oci://docker.example.net/xtraserver-cloud/xtraserver
    tag: latest
    path: opt/xtraserver/share/proj
```

`artifact` and `image` content is cached by manifest digest: an image that has not changed is
neither downloaded nor unpacked again. No format extracts anything outside its content root,
including through symlinks.

Like docker, a registry on `localhost` or a loopback address is tried over HTTPS first (a self-signed
certificate is accepted) and over plain HTTP when that fails.

### S3

```yaml
packages:
  - type: S3
    id: bplan
    url: https://s3.example.net/my-bucket
    path: folder/subfolder
    localPath: config/synced/s3-data
```

## Run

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

## Workflow action `flow:fail`

`flow:fail` ends a workflow run with a failure. Its parameters are `status` (optional), `type`
(optional) and `detail`. A `status` of 400-499 (an integer, or a string of digits) together with
a `detail` makes it a structured failure: a job running the workflow gets the output
`failure` = `{status, type, detail}`, and `detail` alone as its error. Anything else is an
ordinary failure. `continue_on_error` and `retry_policy` are not allowed on it.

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

## Exclusive jobs

A job definition (or a push) can keep jobs from running at the same time, across the cluster:

```yaml
jobs:
  - kind: nba-delivery
    workflow: delivery
    exclusive: true                      # at most one job of this kind (or key) runs at a time
    exclusiveKey: nba-${inputs.profile}  # optional: the slot is the key, shared across kinds
  - kind: nba-profile-change
    workflow: profile-change
    exclusive: true
    exclusiveKey: nba-${inputs.profile}
    onConflict: fail                     # queue (default) | skipNew | skipWaiting | fail
```

- `exclusive: true` without a key gives each kind one slot; the next job waits until the active one
  has settled. `onConflict: skipNew` / `skipWaiting` keep only the oldest / newest waiting job, and
  `carryOutputs` hands named outputs to the next job of the kind (s. `docs/specs/exclusive-jobs.md`).
- `exclusiveKey` is a template over the job's `inputs`, resolved when the job is pushed. Jobs with the
  same key share one slot, whatever their kind; jobs with different keys run in parallel. It allows
  only `onConflict: queue` or `fail`, and no `carryOutputs`.
- `onConflict: fail` never waits: if the slot is held, or other jobs wait for it, the job is stored
  as `FAILED` without running anything, with the output `failure` = `{"status": 409, "detail": ...}`
  (s. `docs/specs/exclusive-keys.md`).

## Validate command (`validate`)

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

- Packages: the remote can be read with its credentials and the tag exists.
- Publications: the OCI repository grants a token with push scope (a
  missing repository passes, the first push creates it).
- `targetDir`: writable (the nearest existing parent, if not created yet).
- `rpc.url`: answers as a jobs RPC endpoint.
- Redis: connect (TLS, auth, every cluster shard), server version (Redis ≥
  7.0 or compatible Valkey), JSON support, `maxmemory-policy` (a warning
  unless `noeviction`), and access: every command xtralink uses is run on a
  temporary key below each of its key prefixes and on its channels, so ACL
  key and channel patterns are tested as they apply. The keys expire after
  a minute even if validate is interrupted.

An ACL user needs, for `<cluster>` as in `settings.cluster`:

```
ACL SETUSER xtralink on >... ~xtralink:{<cluster>}:* &xtralink:{<cluster>}:*
  -@all +@connection
  +set +get +expire +del +json.set +json.get +json.del +json.arrappend
  +json.numincrby +rpush +lpush +lrange +lpos +llen +lrem +zadd +zrevrange
  +sadd +smembers +srem +watch +multi +exec +unwatch +spublish +ssubscribe
  +cluster|slots                          # cluster mode only
  +info +command|info +cluster|info       # validate only
```

## Push command (`pkg push`)

`pkg push <id>` carries the changes made to a package's local mirror back to the package's own
remote, exactly like the workflow action `pkg:push`. Only `FS` and `S3` packages support it.

What changed is decided against the state recorded at the last pull or push: new and modified
files are uploaded, and only files that were pulled and have since been removed locally are deleted.
The package must have been pulled first.

```bash
xtralink pkg push inbox
```

## Workflow file actions

Workflow steps read and write files in a package's local mirror; the package must have been
pulled first, and `path` must stay inside the mirror.

- `pkg:write_file` (`pkg`, `path`, `content`, optional `format`) writes `content` to `path` in an
  FS/S3 package and outputs `path`. Without `format`, `content` must be text, a number or a
  boolean. With `format: json` or `format: yaml`, any value is serialized as a whole, with sorted
  keys (JSON: two-space indentation, no HTML escaping, trailing newline). A whole-value placeholder
  keeps its type, so `content: ${parameters.eingaben}` writes that map; an input that was not given
  is not in it.
- `pkg:read_json` (`pkg`, `path`) reads a JSON object and outputs its fields.
- `pkg:read_file` (`pkg`, `path`, optional `maxSize` in bytes, default 1048576) reads a UTF-8 text
  file from any package type and outputs it as `content`. A larger file, invalid UTF-8 or a missing
  file fails the step; a leading BOM is dropped, line endings are kept.

## Publish command (`publish`)

`publish` builds an OCI image from the local mirrors of packages and pushes it to the publication's
`to` repository. Different publications can publish different parts of the same package.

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
xtralink publish            # all publications
xtralink publish bplan      # one publication
xtralink publish bplan --tag 1.4.1
xtralink publish --no-sync  # use the existing mirrors, do not pull
```

- The packages published from are pulled first, each once, however many publications and sources share it.
- `--tag` overrides the configured `tag`.
- For every publication it pushes, `publish` prints `<publication id> <version>` on stdout, the
  version being the main tag. Logs go to stderr, so stdout carries only these lines.
- Every published index records its main tag as `org.opencontainers.image.version`. The same
  content published under two versions is therefore two indexes with two digests: `latest` gets a
  new digest even when only the version changed. The layer and the images are not uploaded again.
- The image is an index over an `amd64` and an `arm64` image with artifact type
  `application/vnd.iide.xtrapkg`, holding exactly the selected files as one tar+gzip layer.

### Merging several packages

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

[docs/examples/merge.md](docs/examples/merge.md) translates two complete merge tasks.

### Extra tags

`alsoTag` (or `--also-tag`, repeatable, which replaces the configured list) tags the pushed image
under more names. The image is uploaded once; the extra tags only point at it. `--tag` and
`--also-tag` must be valid image tags, checked before anything is pulled or pushed.

### Skip unchanged

Every published index carries the annotation `de.ii.xtralink.content-digest`: a sha256 over the
published files - their paths, whether they are executable, and their contents (or symlink
targets), not their timestamps or the umask they were checked out with - so the same content
checked out again has the same digest.

`--skip-unchanged` compares it with the image under `--since` (default: the tag being published).
If they are equal, nothing is pushed - no tag, no extra tags, no git tag - and `publish` logs that the
publication is unchanged and which tag it was compared with. A missing tag, or an image without the
annotation, counts as changed. The comparison costs no upload.

A release that is only published when something changed:

```bash
xtralink publish xs-nav-wfs --tag v1.3.0 --also-tag latest --skip-unchanged --since latest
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
xtralink publish xs-nav-wfs --tag v1.3.0
```

`--skip-unchanged` adds to a configured `skipUnchanged` but can't turn it off; `--since` replaces
the configured `since`.

A hotfix of an older line must not pass `--also-tag latest`: `latest` would move back to the older line.

### autoTag (calendar versions)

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
xtralink publish ldp-dhk-oci   # prints e.g. "ldp-dhk-oci 2026.12.101" when it released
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
  If the computed tag already exists just before the push, `publish` fails without pushing. After
  the push, it checks that the version and `latest` still point at the image just pushed, and fails
  loudly (before any git tag) if another run took either in between.
- `--tag`, `--since` and `--skip-unchanged` are errors with an `autoTag` publication named by id.
  When publishing all publications, they apply to the others, and each `autoTag` publication logs
  that it ignores them. `--also-tag` replaces only the extra tags; `latest` stays.
- `gitTag: true` tags `<publication id>/<version>`, e.g. `ldp-dhk-oci/2026.12.101`.

### Git tags

With `gitTag: true`, after the image is pushed, the commit that was pulled of every `GIT` source is
tagged `<publication id>/<tag>` (e.g. `bplan/1.4.0`), with the image digest in the tag message,
and the tag is pushed to that package's remote with the package's credentials.

- Only for publications with at least one `GIT` source, and never for the tag `latest`.
- Only the main tag is used, never the `alsoTag` ones.
- `GIT` packages from the same repository get one tag. They must have been pulled at the same
  commit; otherwise `publish` fails, naming both, before anything is pushed.
- A tag of that name already on the same commit counts as success; on another commit it is an
  error, reported before the image is pushed. Tags are never force-pushed.

## Useful paths and test commands

Git and OCI cache directories:

```bash
echo "$TMPDIR"xtralink-cache/git
echo "$TMPDIR"xtralink-cache/oci
```

Run integration tests in drivers package:

```bash
go test ./lib/drivers -run TestIntegrationSync_ -v -count=1
```
