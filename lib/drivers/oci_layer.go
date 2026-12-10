package drivers

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	orasfile "oras.land/oras-go/v2/content/file"
)

// layerFile is an xtrapkg layer - a gzipped tar of a directory - written
// to a temporary file, so its digest and size are known before it is
// uploaded.
type layerFile struct {
	path       string
	descriptor ocispec.Descriptor
}

func (l *layerFile) open() (io.ReadCloser, error) { return os.Open(l.path) }

func (l *layerFile) remove() { _ = os.Remove(l.path) }

// buildLayer packs the files below root that filter selects, in the format
// the oras file store gives a directory added under the name ".": entries
// named relative to root, annotated with the digest of the uncompressed tar
// and flagged for unpacking. Only regular files are packed; their
// directories are implied by their paths.
func buildLayer(root string, filter Filter) (*layerFile, error) {
	if info, err := os.Stat(root); err != nil {
		return nil, fmt.Errorf("cannot read the content to publish: %w", err)
	} else if !info.IsDir() {
		return nil, fmt.Errorf("the content to publish is not a directory: %s", root)
	}

	out, err := os.CreateTemp("", "xtrapkg-layer-*.tar.gz")
	if err != nil {
		return nil, err
	}
	layer := &layerFile{path: out.Name()}

	compressedDigester := digest.Canonical.Digester()
	uncompressedDigester := digest.Canonical.Digester()
	gz := gzip.NewWriter(io.MultiWriter(out, compressedDigester.Hash()))
	tw := tar.NewWriter(io.MultiWriter(gz, uncompressedDigester.Hash()))

	err = writeTar(tw, root, filter)
	for _, closer := range []io.Closer{tw, gz, out} {
		if closeErr := closer.Close(); err == nil {
			err = closeErr
		}
	}
	if err != nil {
		layer.remove()
		return nil, fmt.Errorf("could not pack %s: %w", root, err)
	}

	info, err := os.Stat(layer.path)
	if err != nil {
		layer.remove()
		return nil, err
	}
	layer.descriptor = ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageLayerGzip,
		Digest:    compressedDigester.Digest(),
		Size:      info.Size(),
		Annotations: map[string]string{
			ocispec.AnnotationTitle:   ".",
			orasfile.AnnotationDigest: uncompressedDigester.Digest().String(),
			orasfile.AnnotationUnpack: "true",
		},
	}
	return layer, nil
}

func writeTar(tw *tar.Writer, root string, filter Filter) error {
	return filepath.WalkDir(root, func(file string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if alwaysExcluded[entry.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() && entry.Type()&fs.ModeSymlink == 0 {
			return nil
		}
		rel, err := filepath.Rel(root, file)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !filter.Matches(rel) {
			return nil
		}
		return writeTarEntry(tw, file, rel)
	})
}

// writeTarEntry packs a regular file or a symlink; a symlink is packed as
// one, never followed.
func writeTarEntry(tw *tar.Writer, file, name string) error {
	info, err := os.Lstat(file)
	if err != nil {
		return err
	}
	var linkTarget string
	if info.Mode()&fs.ModeSymlink != 0 {
		if linkTarget, err = os.Readlink(file); err != nil {
			return err
		}
		if !symlinkStaysInside(name, linkTarget) {
			return fmt.Errorf("symlink %s points outside the published content: %s", name, linkTarget)
		}
	}

	header, err := tar.FileInfoHeader(info, linkTarget)
	if err != nil {
		return err
	}
	header.Name = name
	header.Uid, header.Gid = 0, 0
	header.Uname, header.Gname = "", ""
	if err := tw.WriteHeader(header); err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return nil
	}

	in, err := os.Open(file)
	if err != nil {
		return err
	}
	defer in.Close()
	_, err = io.Copy(tw, in)
	return err
}

// symlinkStaysInside reports whether a symlink at name - slash-separated,
// relative to a content root - pointing at target resolves within that
// root.
func symlinkStaysInside(name, target string) bool {
	target = filepath.ToSlash(target)
	if path.IsAbs(target) || filepath.IsAbs(target) {
		return false
	}
	resolved := path.Join(path.Dir(name), target)
	return resolved != ".." && !strings.HasPrefix(resolved, "../")
}

// extractTarGzip unpacks a gzipped tar into destination. Only regular files,
// directories and symlinks are extracted; an entry that would land outside
// destination, or a symlink pointing out of it, is an error.
func extractTarGzip(archivePath, destination string) error {
	in, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer in.Close()

	gz, err := gzip.NewReader(in)
	if err != nil {
		return err
	}
	defer gz.Close()

	if err := os.MkdirAll(destination, 0o755); err != nil {
		return err
	}

	tr := tar.NewReader(gz)
	for {
		header, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}

		name := path.Clean(strings.TrimSpace(header.Name))
		if name == "." || name == "/" {
			continue
		}
		target := filepath.Join(destination, filepath.FromSlash(name))
		rel, err := filepath.Rel(destination, target)
		if err != nil {
			return err
		}
		if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("tar entry escapes destination: %s", header.Name)
		}

		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := writeReaderToFile(tr, target); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if !symlinkStaysInside(name, header.Linkname) {
				return fmt.Errorf("tar symlink %s points outside destination: %s", header.Name, header.Linkname)
			}
			if err := writeSymlink(header.Linkname, target); err != nil {
				return err
			}
		}
	}
}

func writeSymlink(linkTarget, path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return os.Symlink(linkTarget, path)
}
