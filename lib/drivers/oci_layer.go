package drivers

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	orasfile "oras.land/oras-go/v2/content/file"
)

// ContentDigestAnnotation carries, on a published index, the digest of
// the content it was built from (s. Layer.ContentDigest).
const ContentDigestAnnotation = "de.ii.xtralink.content-digest"

// ContentSource is one part of the content to publish: the files below
// the directory Path of Mirror that Filter selects, placed in the
// directory Into. Name says which part it is in errors.
type ContentSource struct {
	Name   string
	Mirror string
	Path   string
	Filter Filter
	Into   string
}

// Layer is an xtrapkg layer - a gzipped tar of the content to publish -
// written to a temporary file, so its digest and size are known before it
// is uploaded.
type Layer struct {
	path       string
	descriptor ocispec.Descriptor
	// ContentDigest identifies the packed files by their paths, modes (s.
	// unixMode) and contents alone, so the same content packed again - checked out anew,
	// with other timestamps - has the same one. It is the sha256 over one
	// line per file, sorted by path:
	//   <path> NUL <unix mode, octal> NUL <sha256 of the content, or of the symlink target> LF
	ContentDigest digest.Digest
}

func (l *Layer) open() (io.ReadCloser, error) { return os.Open(l.path) }

// Remove deletes the layer's temporary file.
func (l *Layer) Remove() { _ = os.Remove(l.path) }

// contentFile is one file of the content to publish.
type contentFile struct {
	name   string // slash-separated path in the published content
	path   string
	source string
	info   fs.FileInfo
}

// BuildLayer packs the merged files of sources, in the format the oras file
// store gives a directory added under the name ".": entries named relative
// to the content root, annotated with the digest of the uncompressed tar
// and flagged for unpacking. Only regular files and symlinks are packed;
// their directories are implied by their paths.
func BuildLayer(sources []ContentSource) (*Layer, error) {
	files, err := mergeContent(sources)
	if err != nil {
		return nil, err
	}

	out, err := os.CreateTemp("", "xtrapkg-layer-*.tar.gz")
	if err != nil {
		return nil, err
	}
	layer := &Layer{path: out.Name()}

	compressedDigester := digest.Canonical.Digester()
	uncompressedDigester := digest.Canonical.Digester()
	gz := gzip.NewWriter(io.MultiWriter(out, compressedDigester.Hash()))
	tw := tar.NewWriter(io.MultiWriter(gz, uncompressedDigester.Hash()))

	layer.ContentDigest, err = writeTar(tw, files)
	for _, closer := range []io.Closer{tw, gz, out} {
		if closeErr := closer.Close(); err == nil {
			err = closeErr
		}
	}
	if err != nil {
		layer.Remove()
		return nil, fmt.Errorf("could not pack the content to publish: %w", err)
	}

	info, err := os.Stat(layer.path)
	if err != nil {
		layer.Remove()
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

// mergeContent lists the files of sources, sorted by their published path.
// A later source's file replaces an earlier one's at the same path; a file
// where another source has a directory, or the reverse, is an error.
func mergeContent(sources []ContentSource) ([]contentFile, error) {
	files := map[string]contentFile{}
	dirOwners := map[string]string{} // published directory -> first source with files below it

	for _, source := range sources {
		err := walkContent(source, func(file contentFile) error {
			if owner, isDir := dirOwners[file.name]; isDir {
				return mergeConflict(file.name, owner, source.Name)
			}
			for dir := path.Dir(file.name); dir != "."; dir = path.Dir(dir) {
				if existing, isFile := files[dir]; isFile {
					return mergeConflict(dir, existing.source, source.Name)
				}
				if _, known := dirOwners[dir]; !known {
					dirOwners[dir] = source.Name
				}
			}
			files[file.name] = file
			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	merged := make([]contentFile, 0, len(files))
	for _, file := range files {
		merged = append(merged, file)
	}
	sort.Slice(merged, func(i, j int) bool { return merged[i].name < merged[j].name })
	return merged, nil
}

func mergeConflict(name, earlier, later string) error {
	return fmt.Errorf("%s is a file in one and a directory in the other of %s and %s", name, earlier, later)
}

// walkContent hands every file of source its filter selects to visit.
func walkContent(source ContentSource, visit func(contentFile) error) error {
	root, err := resolveSubdir(source.Mirror, source.Path)
	if err != nil {
		return fmt.Errorf("%s: %w", source.Name, err)
	}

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
		if !source.Filter.Matches(rel) {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		return visit(contentFile{name: path.Join(source.Into, rel), path: file, source: source.Name, info: info})
	})
}

// ContentDigest is the content digest BuildLayer gives sources (s.
// Layer.ContentDigest), without writing or compressing a layer.
func ContentDigest(sources []ContentSource) (digest.Digest, error) {
	files, err := mergeContent(sources)
	if err != nil {
		return "", err
	}
	return writeTar(tar.NewWriter(io.Discard), files)
}

// writeTar packs files in order and returns their content digest (s.
// Layer.ContentDigest), computed from the very bytes packed.
func writeTar(tw *tar.Writer, files []contentFile) (digest.Digest, error) {
	contentDigester := digest.Canonical.Digester()
	for _, file := range files {
		mode := unixMode(file.info.Mode())
		dataDigest, err := writeTarEntry(tw, file, mode)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(contentDigester.Hash(), "%s\x00%o\x00%s\n", file.name, mode, dataDigest)
	}
	return contentDigester.Digest(), nil
}

// unixMode is the file mode as stat reports it on unix - type and
// permission bits - reduced to what stays the same wherever the content is
// checked out. The other permission bits depend on the umask, so like git,
// a file is 0755 when anyone may execute it and 0644 otherwise. A
// symlink's permissions mean nothing and differ between systems, so they
// are always 0777.
func unixMode(mode fs.FileMode) uint32 {
	const regularFile, symlink = 0o100000, 0o120000
	switch {
	case mode&fs.ModeSymlink != 0:
		return symlink | 0o777
	case mode.Perm()&0o111 != 0:
		return regularFile | 0o755
	default:
		return regularFile | 0o644
	}
}

// writeTarEntry packs a regular file or a symlink - a symlink as one,
// never followed - and returns the sha256 of the file's content or of the
// symlink's target.
func writeTarEntry(tw *tar.Writer, file contentFile, mode uint32) (string, error) {
	var linkTarget string
	if file.info.Mode()&fs.ModeSymlink != 0 {
		var err error
		if linkTarget, err = os.Readlink(file.path); err != nil {
			return "", err
		}
		if !symlinkStaysInside(file.name, linkTarget) {
			return "", fmt.Errorf("symlink %s points outside the published content: %s", file.name, linkTarget)
		}
	}

	header, err := tar.FileInfoHeader(file.info, linkTarget)
	if err != nil {
		return "", err
	}
	header.Name = file.name
	header.Mode = int64(mode & 0o777)
	header.Uid, header.Gid = 0, 0
	header.Uname, header.Gname = "", ""
	if err := tw.WriteHeader(header); err != nil {
		return "", err
	}

	data := sha256.New()
	if linkTarget != "" {
		data.Write([]byte(linkTarget))
		return hex.EncodeToString(data.Sum(nil)), nil
	}
	in, err := os.Open(file.path)
	if err != nil {
		return "", err
	}
	defer in.Close()
	if _, err := io.Copy(io.MultiWriter(tw, data), in); err != nil {
		return "", err
	}
	return hex.EncodeToString(data.Sum(nil)), nil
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

func writeSymlink(linkTarget, path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return os.Symlink(linkTarget, path)
}
