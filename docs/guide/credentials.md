# Credentials

A login is resolved per URL, for packages and publication targets alike:

1. `user` / `password` directly on the package. If either is set, `credentials` are not consulted.
   A publication has no `user` / `password` of its own.
2. Otherwise the `credentials` entry whose `match` is the longest prefix of the URL.
   The scheme is ignored, the host is compared case-insensitively, and only whole host and path
   segments count: `ghcr.io/my-org` matches `oci://ghcr.io/my-org/bplan`, but not
   `ghcr.io/my-org-other/bplan`. A tag or digest on an OCI URL is not a segment.
3. Otherwise, for OCI (packages and publication targets), the docker config
   (`$DOCKER_CONFIG/config.json`, or `~/.docker/config.json`). A registry the docker config cannot
   answer for, e.g. because its credential helper is not installed, is accessed anonymously.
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

Per type:

- GIT: sent as HTTP basic auth, for the clone, Git LFS downloads and pushing git tags. With only a
  `password` (a token), the user is `git`.
- OCI: the registry login, for pulling and for publishing to `to`.
- S3: the access key is `user`, the secret is `password`. Both are required; S3 has no anonymous
  access. Endpoint and region are set as described in [Packages](packages.md#s3).
- FS: not used.

`${VAR}` in any of these values is read from the environment (s. [Configuration](configuration.md#environment-variables)).
