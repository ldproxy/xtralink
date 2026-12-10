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

publications:
  - id: "..." # unique, also among package ids
    from: "..." # id of a package
    to: "..." # OCI repository, e.g. oci://ghcr.io/my-org/bplan
    tag: "..." # optional (default: latest)
    include: ["..."] # optional, s. Filters
    exclude: ["..."] # optional, s. Filters
    gitTag: true # optional, only for GIT packages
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
templates, which are resolved when a workflow runs.

If a `.env` file exists in the working directory, `xtralink` loads it automatically,
so variables can be defined there without shell `export` commands.

## Filters

Packages and publications take the same two optional lists of
[doublestar](https://github.com/bmatcuk/doublestar) globs, matched against slash-separated paths
relative to the content root (after `path`):

- `include`: only matching files are selected. Empty means everything.
- `exclude`: matching files are left out, even when they match `include`.

`*` stays within one path segment, `**` spans any number of them.
`.git` and `.xtralink` directories are always left out of anything published, whatever the filters say.

On a package, the filters restrict what lands in the local mirror: whatever else is in it is deleted.
That is why a filtered package's mirror may not be `targetDir` itself or contain another package's mirror.
On a publication, they restrict what goes into the image.

Symlinks are published and pulled as symlinks. One pointing outside the content is an error.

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

OCI packages can be images published by `xtralink publish`, as well as older images with a zip layer.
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

## Push command (`pkg push`)

`pkg push <id>` carries the changes made to a package's local mirror back to the package's own
remote, exactly like the workflow action `pkg:push`. Only `FS` and `S3` packages support it.

What changed is decided against the state recorded at the last pull or push: new and modified
files are uploaded, and only files that were pulled and have since been removed locally are deleted.
The package must have been pulled first.

```bash
xtralink pkg push inbox
```

## Publish command (`publish`)

`publish` builds an OCI image from a package's local mirror and pushes it to the publication's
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

- The source packages are pulled first, each once, however many publications share it.
- `--tag` overrides the configured `tag`.
- The image is an index over an `amd64` and an `arm64` image with artifact type
  `application/vnd.iide.xtrapkg`, holding exactly the filtered files as one tar+gzip layer.

### Git tags

With `gitTag: true`, after the image is pushed, the commit that was pulled is tagged
`<publication id>/<tag>` (e.g. `bplan/1.4.0`), with the image digest in the tag message,
and the tag is pushed to the package's remote with the package's credentials.

- Only for publications from a `GIT` package, and never for the tag `latest`.
- A tag of that name already on the same commit counts as success; on another commit it is an
  error, reported before the image is pushed. Tags are never force-pushed.

## Useful paths and test commands

Git cache directory:

```bash
echo "$TMPDIR"xtralink-cache/git
```

Run integration tests in drivers package:

```bash
go test ./lib/drivers -run TestIntegrationSync_ -v -count=1
```
