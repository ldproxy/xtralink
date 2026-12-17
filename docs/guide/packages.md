# Packages

A package is a remote source of files: a git repository, an OCI image, an S3 prefix or a local
directory. `pkg pull` copies it into a local mirror under `targetDir`. Workflows read and write the
mirror, and publications build images from it.

```yaml
packages:
  - type: GIT
    id: configs
    url: https://github.com/my-org/configs.git
    tag: main
    path: bplan
    localPath: synced/configs
    include: ["**/*.yml"]
```

## Fields

- `type`: `GIT`, `OCI`, `S3` or `FS`. Required.
- `id`: unique among packages and publications. Required.
- `url`: where the content comes from; the forms per type are below. Required.
- `tag`: which version to pull. What it means depends on the type.
- `path`: a directory in the remote content; only what is below it is mirrored. It must be a
  directory, not a file. Not used by `FS`.
- `localPath`: the mirror, relative to `targetDir`. Default: the `id`.
- `include` / `exclude`: restrict what lands in the mirror, s. [Filters](filters.md).
- `user` / `password`: the login, s. [Credentials](credentials.md).
- `format`: how an OCI image is unpacked. `OCI` only; on any other type it is a config error.

The full schema is in [Configuration](configuration.md).

## The local mirror

- The mirror is `<targetDir>/<localPath>`.
- A pull makes the mirror match the remote: changed files are replaced, and files that are not in
  the remote are deleted. Files whose content did not change are left alone.
- With `include`/`exclude`, every file the filter does not select is deleted after the pull.
- After every pull and push, xtralink records the files of the mirror (path, size, modification
  time) in `<targetDir>/.xtralink/manifests/<id>.json`. `pkg push` uses this record to find what
  changed. For a `GIT` package, the commit that was pulled is recorded next to it in `<id>.commit`;
  `gitTag` tags that commit (s. [Publishing](publish.md#git-tags)).
- A pull also records the remote's revision in `<id>.revision`. `pkg status` compares it with the
  remote's current one to tell whether a pull would bring something new.
- `.git` and `.xtralink` are never published.

## GIT

```yaml
packages:
  - type: GIT
    id: git-base
    url: https://github.com/example/repo.git
    tag: main
    path: configs/base
    localPath: config/synced/repo-base
```

- `url`: the repository URL, e.g. `https://github.com/example/repo.git`.
- `tag`: a branch or a tag name; a branch of that name is preferred. Default: `main`. A commit hash
  is not accepted.
- The clone is shallow: only the commit of `tag`, no history, no other branches or tags.
- Without `path` and filters, the mirror is the clone itself, `.git` included.
- With `path` or a filter, the repository is cloned into `$TMPDIR/xtralink-cache/git/`, one clone
  per URL and `tag`, and the mirror is a copy of the selected part.
- An update fetches the commit of `tag` and moves the clone to it; nothing is fetched if the commit
  did not change. Changing `tag` switches the clone to the new branch or tag.
- In a clone, a modified tracked file makes the pull fail and names the file; nothing is changed.
  So does a local commit that is not on the remote. Untracked files are left alone.
- A copied mirror is overwritten: local changes are lost and extra files are deleted.
- Git LFS files are downloaded and put in place of their pointers, over HTTP(S), with the package's
  credentials.
- A clone, fetch or ref listing that is cut off by the network or a 5xx response is tried up to
  three times.

## OCI

```yaml
packages:
  - type: OCI
    id: talos
    url: oci://ghcr.io/example/repo
    tag: "0.9.3"
    localPath: config/synced/oci-example-repo
```

- `url`: `oci://<registry>/<repository>`. The `oci://` prefix may be left out, and an `http://`
  or `https://` prefix is dropped. A tag or digest in the URL (`oci://ghcr.io/example/repo:0.9.3`)
  is used when `tag` is not set.
- `tag`: the image tag. Default: the reference in the URL, else `latest`.

`format` says what kind of image the package is:

- `xtrapkg` (default): an image published by `xtralink pub push`, or an older one with a zip layer.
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

- The image is unpacked into `$TMPDIR/xtralink-cache/oci/`, and the mirror is a copy of it. Local
  changes in the mirror are lost on the next pull.
- An update fetches the manifest of `tag` again. An `xtrapkg` image is downloaded again only when
  its layer changed. `artifact` and `image` content is cached by manifest digest: an image that has
  not changed is neither downloaded nor unpacked again.
- No format extracts anything outside its content root, including through symlinks.
- Like docker, a registry on `localhost` or a loopback address is tried over HTTPS first (a
  self-signed certificate is accepted) and over plain HTTP when that fails.

## S3

```yaml
packages:
  - type: S3
    id: bplan
    url: https://s3.example.net/my-bucket
    path: folder/subfolder
    localPath: config/synced/s3-data
```

- `url`: `https://<endpoint>/<bucket>[/<prefix>]` (path-style), or `s3://<bucket>[/<prefix>]` for
  AWS. With an `http(s)` URL, the endpoint is the scheme and host of the URL.
- `path`: the prefix inside the bucket. It replaces a prefix given in the URL.
- `tag` is not used.
- The endpoint can be overridden with `XTRA_SYNC_S3_ENDPOINT`. The region is
  `XTRA_SYNC_S3_REGION`, else `AWS_REGION`, else `us-east-1`.
- S3 always needs credentials: the access key is `user`, the secret is `password`.
- The objects are downloaded into `$TMPDIR/xtralink-cache/s3/`, and the mirror is a copy of it.
  When any object under the prefix changed (key, ETag, size or modification time), all of them are
  downloaded again; otherwise nothing is downloaded.
- A pull overwrites local changes in the mirror and deletes extra files.
- An S3 package can be pushed back, s. [Pushing changes back](#pushing-changes-back).

## FS

```yaml
packages:
  - type: FS
    id: inbox
    url: /data/inbox
```

- `url`: a local directory. A relative path is relative to the working directory, not `targetDir`.
- `tag` and `path` are not used.
- A pull copies the directory into the mirror. Local changes in the mirror are overwritten and extra
  files are deleted.
- An FS package can be pushed back, s. [Pushing changes back](#pushing-changes-back).

## Pushing changes back

`pkg push <id>` and the workflow action `pkg:push` carry the changes made to an `FS` or `S3`
mirror back to the package's remote. `GIT` and `OCI` packages can't be pushed; publish them
instead (s. [Publishing](publish.md)).

- The mirror must exist; pull the package first.
- What changed is decided against the record of the last pull or push: new and modified files are
  uploaded, and only files that were pulled and have since been removed locally are deleted.
- Files that reached the remote after the pull are left alone.
- Without a record (never pulled), every local file is uploaded and nothing is deleted.

```bash
xtralink pkg pull inbox
# ... change files in the mirror ...
xtralink pkg push inbox
```

## Commands and actions

- `pkg pull [<id>]`: pulls all packages, or one. S. [Commands](commands.md).
- `pkg push <id>`: s. above and [Commands](commands.md).
- `pkg inspect <id>`: pulls the package into a temporary directory (the mirror is not touched) and
  prints a JSON report.
- `pkg:pull` (`pkg`) pulls a package in a workflow and outputs its mirror as `path`. No other
  action pulls; it must come before the steps that read the mirror.
- `pkg:push` (`pkg`) pushes an `FS` or `S3` package in a workflow. S. [Workflows](workflows.md).
- `validate` checks that each package's remote can be read with its credentials and its tag exists.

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
