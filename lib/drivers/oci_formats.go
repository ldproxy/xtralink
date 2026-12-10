package drivers

import (
	"archive/tar"
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2"
	orasfile "oras.land/oras-go/v2/content/file"
)

// The formats an OCI package can be pulled as (s. Remote.Format).
const (
	// OCIFormatXtrapkg is an image Push built: one layer holding the whole
	// package.
	OCIFormatXtrapkg = "xtrapkg"
	// OCIFormatArtifact is any artifact, pulled like `oras pull` with its
	// tar layers unpacked.
	OCIFormatArtifact = "artifact"
	// OCIFormatImage is a container image, pulled as its root filesystem
	// like `crane export`.
	OCIFormatImage = "image"
)

// OCIFormats lists the valid values of Remote.Format.
var OCIFormats = []string{OCIFormatXtrapkg, OCIFormatArtifact, OCIFormatImage}

const (
	whiteoutPrefix = ".wh."
	opaqueWhiteout = ".wh..wh..opq"
)

// syncUnpacked pulls the artifact or image at reference into the cache, as
// format says, and returns the directory holding its content. The cache is
// keyed by the manifest reference resolves to: an unchanged image is
// neither downloaded nor unpacked again.
func (d *ociDriver) syncUnpacked(ctx context.Context, repo oras.ReadOnlyTarget, repoRef, reference, format string) (string, error) {
	choose := anyManifestForThisArch
	if format == OCIFormatImage {
		choose = linuxManifestForThisArch
	}
	manifest, manifestRaw, err := fetchManifest(ctx, repo, reference, choose)
	if err != nil {
		return "", fmt.Errorf("could not fetch oci manifest %s:%s: %w", repoRef, reference, err)
	}
	manifestDigest := digest.FromBytes(manifestRaw).String()

	cacheRoot := filepath.Join(os.TempDir(), "xtralink-cache", "oci", hashStringOCI(format+"|"+repoRef+"|"+reference))
	digestState := filepath.Join(cacheRoot, ".manifest-digest")
	unpacked := filepath.Join(cacheRoot, "data")
	if _, err := os.Stat(unpacked); err == nil && ociCacheHasLayerDigest(digestState, manifestDigest) {
		d.logger.Debug().Str("repository", repoRef).Str("reference", reference).Msg("oci cache unchanged")
		return unpacked, nil
	}

	// Unpacked aside and moved into place when complete, so a failed pull
	// never leaves half an image to be taken for a cached one.
	staging := unpacked + ".partial"
	if err := os.RemoveAll(staging); err != nil {
		return "", err
	}
	if format == OCIFormatImage {
		err = unpackImage(ctx, repo, manifest, staging)
	} else {
		err = unpackArtifact(ctx, repo, manifest, staging)
	}
	if err != nil {
		os.RemoveAll(staging)
		return "", fmt.Errorf("could not unpack %s:%s: %w", repoRef, reference, err)
	}
	if err := os.RemoveAll(unpacked); err != nil {
		return "", err
	}
	if err := os.Rename(staging, unpacked); err != nil {
		return "", err
	}
	if err := os.WriteFile(digestState, []byte(manifestDigest), 0o644); err != nil {
		return "", fmt.Errorf("could not write oci cache manifest digest (%s): %w", digestState, err)
	}

	d.logger.Info().
		Str("repository", repoRef).
		Str("reference", reference).
		Str("format", format).
		Str("cache_root", cacheRoot).
		Msg("refreshed oci cache")
	return unpacked, nil
}

// unpackArtifact gives what `oras pull` followed by `tar -xzf *.tar.gz`
// gives: a directory oras pushed is unpacked as that directory, a tar is
// unpacked into root, and any other layer is written as a file named by
// its title.
func unpackArtifact(ctx context.Context, repo oras.ReadOnlyTarget, manifest ocispec.Manifest, root string) error {
	unpacker, err := newTarUnpacker(root)
	if err != nil {
		return err
	}
	for _, layer := range manifest.Layers {
		title := layer.Annotations[ocispec.AnnotationTitle]
		err := withBlob(ctx, repo, layer, func(blob string) error {
			switch {
			case layer.Annotations[orasfile.AnnotationUnpack] == "true":
				return unpackOrasDirectory(unpacker, title, blob)
			case isTarName(title), title == "" && isTarMediaType(layer.MediaType):
				return forEachTarEntry(blob, unpacker.unpack)
			case title == "":
				return fmt.Errorf("layer %s has neither a title to name it by nor a tar media type (%s)", layer.Digest, layer.MediaType)
			default:
				return writeTitledFile(unpacker, title, blob)
			}
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// unpackOrasDirectory unpacks a directory `oras push` packed. Its entries
// are named with the directory's title as first segment - except for the
// title ".", which xtralink pushes - and must lie below it. Like oras-go's
// extractTarDirectory, the title is stripped and the rest unpacked into
// the directory, so nothing in it may reach outside it.
func unpackOrasDirectory(unpacker *tarUnpacker, title, blob string) error {
	dir, isRoot, err := entryName(title)
	if err != nil {
		return err
	}
	into := unpacker
	if !isRoot {
		placed, err := unpacker.place(dir)
		if err != nil {
			return err
		}
		if into, err = newTarUnpacker(placed); err != nil {
			return err
		}
	}

	belowDir := func(raw string) (string, error) {
		name, _, err := entryName(raw)
		if err != nil || isRoot {
			return name, err
		}
		if name == dir {
			return ".", nil
		}
		if rel, inside := strings.CutPrefix(name, dir+"/"); inside {
			return rel, nil
		}
		return "", fmt.Errorf("entry %s lies outside the directory %s it was pushed as", raw, title)
	}
	return forEachTarEntry(blob, func(header *tar.Header, content io.Reader) error {
		stripped := *header
		if stripped.Name, err = belowDir(header.Name); err != nil {
			return err
		}
		if header.Typeflag == tar.TypeLink {
			if stripped.Linkname, err = belowDir(header.Linkname); err != nil {
				return err
			}
		}
		return into.unpack(&stripped, content)
	})
}

func writeTitledFile(unpacker *tarUnpacker, title, blob string) error {
	name, _, err := entryName(title)
	if err != nil {
		return err
	}
	target, err := unpacker.place(name)
	if err != nil {
		return err
	}
	in, err := os.Open(blob)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.RemoveAll(target); err != nil {
		return err
	}
	return writeReaderToFile(in, target)
}

func isTarName(title string) bool {
	for _, suffix := range []string{".tar.gz", ".tgz", ".tar"} {
		if strings.HasSuffix(title, suffix) {
			return true
		}
	}
	return false
}

// isTarMediaType recognizes the OCI and docker layer media types of a
// tar, compressed or not ("...tar", "...tar+gzip", "...tar.gzip").
func isTarMediaType(mediaType string) bool {
	base, _, _ := strings.Cut(mediaType, "+")
	base = strings.TrimSuffix(base, ".gzip")
	return strings.HasSuffix(base, ".tar") || strings.HasSuffix(base, "/x-tar")
}

// unpackImage applies the layers of a container image in order, each
// first deleting what its whiteouts name in the layers below, then adding
// its own entries.
func unpackImage(ctx context.Context, repo oras.ReadOnlyTarget, manifest ocispec.Manifest, root string) error {
	unpacker, err := newTarUnpacker(root)
	if err != nil {
		return err
	}
	unpacker.absoluteLinksFromRoot = true

	for _, layer := range manifest.Layers {
		err := withBlob(ctx, repo, layer, func(blob string) error {
			if err := forEachTarEntry(blob, unpacker.applyWhiteout); err != nil {
				return err
			}
			return forEachTarEntry(blob, func(header *tar.Header, content io.Reader) error {
				if strings.HasPrefix(path.Base(header.Name), whiteoutPrefix) {
					return nil
				}
				return unpacker.unpack(header, content)
			})
		})
		if err != nil {
			return fmt.Errorf("layer %s: %w", layer.Digest, err)
		}
	}
	return nil
}

// applyWhiteout deletes what a whiteout entry hides: ".wh.<name>" the entry
// <name> next to it, ".wh..wh..opq" everything already in its directory.
func (u *tarUnpacker) applyWhiteout(header *tar.Header, _ io.Reader) error {
	name, _, err := entryName(header.Name)
	if err != nil {
		return err
	}
	base := path.Base(name)
	if !strings.HasPrefix(base, whiteoutPrefix) {
		return nil
	}

	if base == opaqueWhiteout {
		marker, found, err := u.find(name)
		if err != nil || !found {
			return err
		}
		dir := filepath.Dir(marker)
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := os.RemoveAll(filepath.Join(dir, entry.Name())); err != nil {
				return err
			}
		}
		return nil
	}

	hidden, found, err := u.find(path.Join(path.Dir(name), strings.TrimPrefix(base, whiteoutPrefix)))
	if err != nil || !found {
		return err
	}
	return os.RemoveAll(hidden)
}

// withBlob downloads the blob desc names to a temporary file, checking it
// against its digest, and hands that file to use.
func withBlob(ctx context.Context, repo oras.ReadOnlyTarget, desc ocispec.Descriptor, use func(path string) error) error {
	out, err := os.CreateTemp("", "xtralink-blob-*")
	if err != nil {
		return err
	}
	defer os.Remove(out.Name())

	err = downloadBlob(ctx, repo, desc, out)
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("could not fetch oci layer %s: %w", desc.Digest, err)
	}
	return use(out.Name())
}

func downloadBlob(ctx context.Context, repo oras.ReadOnlyTarget, desc ocispec.Descriptor, out io.Writer) error {
	in, err := repo.Fetch(ctx, desc)
	if err != nil {
		return err
	}
	defer in.Close()

	verifier := desc.Digest.Verifier()
	if _, err := io.Copy(io.MultiWriter(out, verifier), in); err != nil {
		return err
	}
	if !verifier.Verified() {
		return fmt.Errorf("content does not match its digest")
	}
	return nil
}

// manifestChooser picks the image to pull from the manifests of an index.
type manifestChooser func(manifests []ocispec.Descriptor) (ocispec.Descriptor, error)

// anyManifestForThisArch prefers the image for this machine's
// architecture, and else takes the first.
func anyManifestForThisArch(manifests []ocispec.Descriptor) (ocispec.Descriptor, error) {
	for _, m := range manifests {
		if m.Platform != nil && m.Platform.Architecture == runtime.GOARCH {
			return m, nil
		}
	}
	return manifests[0], nil
}

// linuxManifestForThisArch picks the linux image for this machine's
// architecture, and else the linux/amd64 one - the only kinds of image a
// container here would run.
func linuxManifestForThisArch(manifests []ocispec.Descriptor) (ocispec.Descriptor, error) {
	for _, arch := range []string{runtime.GOARCH, "amd64"} {
		for _, m := range manifests {
			if m.Platform != nil && m.Platform.OS == "linux" && m.Platform.Architecture == arch {
				return m, nil
			}
		}
	}
	return ocispec.Descriptor{}, fmt.Errorf("image index has no manifest for linux/%s or linux/amd64", runtime.GOARCH)
}
