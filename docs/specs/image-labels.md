# Spec: image labels

Status: agreed 2026-12-17.

## Why

A published image records only its version and content digest. A registry UI or `docker inspect`
says nothing about what the image holds, who publishes it, or under which license. We mostly
publish configuration from private repositories, so labels that point to public places (url,
documentation, source) are left out, and authors would only repeat the vendor.

## Target configuration

```yaml
settings:
  publish:
    vendor: Example GmbH
    licenses: LicenseRef-Proprietary

publications:
  - id: bplan
    title: Bebauungspläne # default: id
    description: Configuration of the Bebauungsplan API # optional
    from: configs
    to: oci://ghcr.io/my-org/bplan
```

## Requirements

- Global: `org.opencontainers.image.vendor` and `.licenses` from `settings.publish`.
- Per publication: `.title` (default: the id) and `.description`.
- Automatic: `.version` (the main tag, as before), `.created` (time of the push, UTC), and
  `.revision`, the commit the publication's GIT sources were pulled at, when that is one commit.
  Other source types do not count, so one GIT source among FS or OCI sources sets it.
- A label without a value is left out.
- Title, description, vendor, licenses and revision go into each image config's `Labels` and onto
  the index. Version and created go onto the index only, so unchanged content with unchanged labels
  does not produce new images.
- Skipping unchanged content still compares the content only: changed labels alone push nothing.
- A GIT source whose pulled commit is unknown (mirror from an older version) leaves the revision out
  with a warning instead of failing the publish.
