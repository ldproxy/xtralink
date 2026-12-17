# Example: merging config images

hgdo assembled its config images with hand-written tasks: `oras pull` and `crane export` to fetch,
then `cp -r` to merge. This is the same done by xtralink, with the tasks being replaced quoted
next to each part.

## Packages: what `pull-oras` fetched

```sh
oras pull .../aaa-suite-cloud/aaa-suite-alkis-vereinf:latest -o ./xs-nav-wfs-base  && untar *.tar.gz
oras pull .../aaa-suite-cloud/aaa-suite-alkis-wms:dev-2026.722.1549 -o ./xs-alkis-wms-base && untar
oras pull .../xtraserver-cloud/xtraserver-shared-schema:latest -o ./xs-base && untar
crane export .../xtraserver-cloud/xtraserver:latest - | tar -xf - opt/xtraserver/share/proj   # -> ./xs-proj
```

`oras pull` plus untar is `format: artifact`; `crane export` is `format: image`, and the `tar -xf`
of one directory is the package's `path`. The two config repositories are plain `GIT` packages
(their URLs are placeholders here).

```yaml
credentials:
  - match: docker.dl.interactive-instruments.de
    user: ${II_REGISTRY_USER}
    password: ${II_REGISTRY_TOKEN}
  - match: oci.iide.io/hgdo
    user: ${HGDO_REGISTRY_USER}
    password: ${HGDO_REGISTRY_TOKEN}

packages:
  - id: xs-nav-wfs-base
    type: OCI
    format: artifact
    url: oci://docker.dl.interactive-instruments.de/aaa-suite-cloud/aaa-suite-alkis-vereinf
    tag: latest
  - id: xs-alkis-wms-base
    type: OCI
    format: artifact
    url: oci://docker.dl.interactive-instruments.de/aaa-suite-cloud/aaa-suite-alkis-wms
    tag: dev-2026.722.1549
  - id: xs-base
    type: OCI
    format: artifact
    url: oci://docker.dl.interactive-instruments.de/xtraserver-cloud/xtraserver-shared-schema
    tag: latest
  - id: xs-proj
    type: OCI
    format: image
    url: oci://docker.dl.interactive-instruments.de/xtraserver-cloud/xtraserver
    tag: latest
    path: opt/xtraserver/share/proj
  - id: xs-nav-wfs-config
    type: GIT
    url: https://git.example.net/hgdo/xs-nav-wfs-config.git
  - id: xs-alkis-wms-config
    type: GIT
    url: https://git.example.net/hgdo/xs-alkis-wms-config.git
```

## `merge-nav-wfs`

```sh
cp -r xs-nav-wfs-base/opt/xtraserver/projects/AAA-Suite/config    xs-nav-wfs/
cp -r xs-nav-wfs-base/opt/xtraserver/projects/AAA-Suite/www       xs-nav-wfs/
cp -r xs-base/opt/xtraserver/share/schema                         xs-nav-wfs/www/
cp -r xs-proj/opt/xtraserver/share/proj                           xs-nav-wfs/
cp -r xs-nav-wfs-config/config                                    xs-nav-wfs/
cp -r xs-nav-wfs-config/custom-config                             xs-nav-wfs/
cp -r xs-nav-wfs-config/proj                                      xs-nav-wfs/
cp -r xs-nav-wfs-config/www/schema                                xs-nav-wfs/www/
```

Each `cp -r <dir> <target>/` becomes a source: the directory's parent is the `path`, the directory
itself an `include` pattern, and `<target>` the `into`. Consecutive copies from the same package
into the same place share one source. Sources apply in the order of the copies, so a later one
replaces the same file from an earlier one, as `cp` does.

```yaml
publications:
  - id: xs-nav-wfs
    to: oci://oci.iide.io/hgdo/config/xs-nav-wfs
    tag: next
    sources:
      - from: xs-nav-wfs-base
        path: opt/xtraserver/projects/AAA-Suite
        include: [config/**, www/**]
      - from: xs-base
        path: opt/xtraserver/share
        include: [schema/**]
        into: www
      - from: xs-proj # its package path already is opt/xtraserver/share/proj
        into: proj
      - from: xs-nav-wfs-config
        include: [config/**, custom-config/**, proj/**, www/schema/**]
```

`TestPublish_MergeNavWfsEqualsTheCopySequence` (in `app/pkg`) runs these `cp` lines and this
publication on the same fixtures and checks that both give the same files.

## `merge-alkis-wms`

```sh
cp -r xs-alkis-wms-base/opt/xtraserver/projects/AAA-Suite/config  xs-alkis-wms/
cp -r xs-alkis-wms-base/opt/xtraserver/projects/AAA-Suite/www     xs-alkis-wms/
cp -r xs-base/opt/xtraserver/share/schema                         xs-alkis-wms/www/
cp -r xs-alkis-wms-config/custom-config                           xs-alkis-wms/
cp -r xs-alkis-wms-config/www-hgdo/*  xs-alkis-wms/www/wms-resources/external-graphics/alkis/wms/
```

The last line copies the *contents* of `www-hgdo`, so `www-hgdo` is the `path` rather than an
`include`. The same package may appear in several sources; it is still pulled once.

```yaml
publications:
  - id: xs-alkis-wms
    to: oci://oci.iide.io/hgdo/config/xs-alkis-wms
    tag: next
    sources:
      - from: xs-alkis-wms-base
        path: opt/xtraserver/projects/AAA-Suite
        include: [config/**, www/**]
      - from: xs-base
        path: opt/xtraserver/share
        include: [schema/**]
        into: www
      - from: xs-alkis-wms-config
        include: [custom-config/**]
      - from: xs-alkis-wms-config
        path: www-hgdo
        into: www/wms-resources/external-graphics/alkis/wms
```

One difference remains: the shell's `*` skips names starting with a dot directly in `www-hgdo`,
which the source takes. Should such files exist and need to stay out, add
`exclude: [".*", ".*/**"]` to that source.

## Running it

```bash
xtralink pub push                 # both images, every package pulled once
xtralink pub push xs-nav-wfs      # one of them
```

A release that is only pushed when the merged content changed since the last one:

```bash
xtralink pub push --tag v1.3.0 --also-tag latest --skip-unchanged --since latest
```
