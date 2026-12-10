package drivers

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

var (
	gzipMagic = []byte{0x1f, 0x8b}
	zstdMagic = []byte{0x28, 0xb5, 0x2f, 0xfd}
)

// forEachTarEntry reads the tar at archivePath - plain or gzipped, told by
// its first bytes rather than by a media type that may well be wrong - and
// hands every entry to visit.
func forEachTarEntry(archivePath string, visit func(header *tar.Header, content io.Reader) error) error {
	in, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer in.Close()

	buffered := bufio.NewReader(in)
	magic, _ := buffered.Peek(len(zstdMagic))
	var stream io.Reader = buffered
	switch {
	case bytes.HasPrefix(magic, gzipMagic):
		gz, err := gzip.NewReader(buffered)
		if err != nil {
			return err
		}
		defer gz.Close()
		stream = gz
	case bytes.HasPrefix(magic, zstdMagic):
		return fmt.Errorf("zstd-compressed layers are not supported")
	}

	tr := tar.NewReader(stream)
	for {
		header, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if err := visit(header, tr); err != nil {
			return err
		}
	}
}

// extractTarGzip unpacks a gzipped tar into destination (s. tarUnpacker).
func extractTarGzip(archivePath, destination string) error {
	unpacker, err := newTarUnpacker(destination)
	if err != nil {
		return err
	}
	return forEachTarEntry(archivePath, unpacker.unpack)
}

// tarUnpacker writes tar entries below root: regular files, directories,
// symlinks and hard links; other kinds are skipped. An entry replaces
// whatever is at its path rather than writing through it, as a later image
// layer replaces an earlier one.
// Nothing may land outside root - neither an entry, nor a symlink's target,
// nor a write through a symlink an earlier entry left behind.
type tarUnpacker struct {
	root string
	// absoluteLinksFromRoot reads an absolute symlink target as relative
	// to root, the way it resolves inside the container whose filesystem
	// root is. Without it, an absolute target leaves root and is refused.
	absoluteLinksFromRoot bool
}

func newTarUnpacker(root string) (*tarUnpacker, error) {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	// The physical path, so that resolved paths below it can be compared
	// with it (on macOS, the temp dir itself lies behind a symlink).
	physicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	return &tarUnpacker{root: physicalRoot}, nil
}

func (u *tarUnpacker) unpack(header *tar.Header, content io.Reader) error {
	name, isRoot, err := entryName(header.Name)
	if err != nil || isRoot {
		return err
	}
	target, err := u.place(name)
	if err != nil {
		return err
	}

	switch header.Typeflag {
	case tar.TypeDir:
		if info, err := os.Lstat(target); err == nil && info.IsDir() {
			return nil
		}
		if err := os.RemoveAll(target); err != nil {
			return err
		}
		return os.MkdirAll(target, 0o755)
	case tar.TypeReg:
		if err := os.RemoveAll(target); err != nil {
			return err
		}
		return writeReaderToFile(content, target)
	case tar.TypeSymlink:
		linkTarget, err := u.linkTarget(target, header.Linkname)
		if err != nil {
			return fmt.Errorf("tar symlink %s: %w", header.Name, err)
		}
		if err := os.RemoveAll(target); err != nil {
			return err
		}
		return os.Symlink(linkTarget, target)
	case tar.TypeLink:
		linkedName, _, err := entryName(header.Linkname)
		if err != nil {
			return fmt.Errorf("tar hard link %s: %w", header.Name, err)
		}
		linked, err := u.place(linkedName)
		if err != nil {
			return err
		}
		if err := os.RemoveAll(target); err != nil {
			return err
		}
		return os.Link(linked, target)
	default:
		return nil
	}
}

// entryName cleans a tar entry name into a slash-separated path relative to
// the root it is unpacked into; a leading "/" means that root as well.
func entryName(raw string) (name string, isRoot bool, err error) {
	name = path.Clean(strings.TrimLeft(strings.TrimSpace(raw), "/"))
	if name == ".." || strings.HasPrefix(name, "../") {
		return "", false, fmt.Errorf("tar entry escapes destination: %s", raw)
	}
	return name, name == ".", nil
}

// place returns where the entry name lands, following the symlinks that
// earlier entries left in its parent directories, which must not lead
// outside root.
func (u *tarUnpacker) place(name string) (string, error) {
	parent := filepath.Join(u.root, filepath.FromSlash(path.Dir(name)))
	existing, missing := parent, ""
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		}
		missing = filepath.Join(filepath.Base(existing), missing)
		existing = filepath.Dir(existing)
	}
	resolved, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return "", err
	}
	if !isInside(resolved, u.root) {
		return "", fmt.Errorf("tar entry %s would be written outside destination, through a symlink", name)
	}
	target := filepath.Join(resolved, missing, path.Base(name))
	return target, os.MkdirAll(filepath.Dir(target), 0o755)
}

// linkTarget checks the target of a symlink about to be created at the
// path at, judged from where that path actually lies below root. The target
// is cleaned: "a/x/../.." is "." when read as text, but leads out of root
// when a is itself a link to root.
func (u *tarUnpacker) linkTarget(at, target string) (string, error) {
	rel, err := filepath.Rel(u.root, at)
	if err != nil {
		return "", err
	}
	name := filepath.ToSlash(rel)
	if u.absoluteLinksFromRoot && path.IsAbs(target) {
		target = relativeToRoot(name, target)
	}
	if !symlinkStaysInside(name, target) {
		return "", fmt.Errorf("points outside destination: %s", target)
	}
	return path.Clean(target), nil
}

// relativeToRoot turns the absolute target of a symlink at name into the
// relative one that reaches the same path below the root.
func relativeToRoot(name, target string) string {
	levelsBelowRoot := strings.Count(name, "/")
	relative := path.Join(strings.Repeat("../", levelsBelowRoot), strings.TrimPrefix(path.Clean(target), "/"))
	if relative == "" {
		return "."
	}
	return relative
}

// isInside reports whether path is dir or lies below it.
func isInside(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
