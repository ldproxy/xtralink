# Filters

Packages and publication sources take the same two optional lists of
[doublestar](https://github.com/bmatcuk/doublestar) globs, matched against slash-separated paths
relative to the content root (after `path`):

- `include`: only matching files are selected. Empty means everything.
- `exclude`: matching files are left out, even when they match `include`.

`*` stays within one path segment, `**` spans any number of them.
An invalid glob is an error when the configuration is loaded.
`.git` and `.xtralink` directories are always left out of anything published, whatever the filters say.

On a package, the filters restrict what lands in the local mirror: whatever else is in it is deleted
after every pull, `.git` included. That is why a filtered package's mirror may not contain
`<targetDir>/.xtralink` (so it can't be `targetDir` itself) or another package's mirror; the
configuration is refused otherwise.
On a publication source, they restrict what of it goes into the image.

Symlinks are published and pulled as symlinks. One pointing outside the content is an error.
A `path` may run through a symlink, as long as it stays inside the package's content.

Pulled files keep the permissions their image gives them. Published files are packed like git
checks them out: `0755` when executable, `0644` otherwise.
