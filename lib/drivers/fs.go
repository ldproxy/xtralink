package drivers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/rs/zerolog"
)

// fsDriver treats remote.URL as a plain local directory - no network, no
// mock server, only useful for testing the package/workflow machinery. It
// implements both SyncDriver (pull: URL -> ResolvedLocalPath) and
// SyncBackDriver (push: ResolvedLocalPath -> URL) with the same
// syncPathMirror helper, just in opposite directions.
type fsDriver struct{ logger zerolog.Logger }

func NewFSDriver(logger zerolog.Logger) *fsDriver {
	return &fsDriver{logger: logger}
}

func (d *fsDriver) Sync(remote Remote) error {
	if err := syncPathMirror(remote.URL, remote.ResolvedLocalPath); err != nil {
		return fmt.Errorf("could not mirror fs source to target (%s -> %s): %w", remote.URL, remote.ResolvedLocalPath, err)
	}
	d.logger.Info().Str("source", remote.URL).Str("target", remote.ResolvedLocalPath).Msg("synced fs directory")
	return nil
}

// Revision is a hash of the source directory's files with their size and
// modification time.
func (d *fsDriver) Revision(remote Remote) (string, error) {
	files, err := ScanManifest(remote.URL)
	if err != nil {
		return "", fmt.Errorf("could not read fs source %s: %w", remote.URL, err)
	}
	listing, err := json.Marshal(files)
	if err != nil {
		return "", err
	}
	return hashString(string(listing)), nil
}

func (d *fsDriver) SyncBack(remote Remote) error {
	if remote.ManifestPath != "" {
		return d.syncBackChanges(remote)
	}
	if err := syncPathMirror(remote.ResolvedLocalPath, remote.URL); err != nil {
		return fmt.Errorf("could not mirror fs target back to source (%s -> %s): %w", remote.ResolvedLocalPath, remote.URL, err)
	}
	d.logger.Info().Str("source", remote.ResolvedLocalPath).Str("target", remote.URL).Msg("synced fs directory back")
	return nil
}

// syncBackChanges copies the files changed in the local mirror since its
// manifest was recorded to the remote directory and deletes the ones that
// were removed locally; files that reached the remote in the meantime are
// left alone.
func (d *fsDriver) syncBackChanges(remote Remote) error {
	c, err := changesSinceManifest(remote)
	if err != nil {
		return fmt.Errorf("could not sync fs target back to source (%s -> %s): %w", remote.ResolvedLocalPath, remote.URL, err)
	}
	for _, rel := range c.upload {
		src := filepath.Join(remote.ResolvedLocalPath, filepath.FromSlash(rel))
		dst := filepath.Join(remote.URL, filepath.FromSlash(rel))
		if err := copyLocalFile(src, dst); err != nil {
			return fmt.Errorf("could not copy %s back to %s: %w", rel, remote.URL, err)
		}
	}
	for _, rel := range c.remove {
		if err := os.Remove(filepath.Join(remote.URL, filepath.FromSlash(rel))); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("could not delete %s from %s: %w", rel, remote.URL, err)
		}
	}
	if err := WriteManifest(remote.ManifestPath, c.local); err != nil {
		return err
	}
	d.logger.Info().Str("source", remote.ResolvedLocalPath).Str("target", remote.URL).
		Int("uploaded", len(c.upload)).Int("deleted", len(c.remove)).Msg("synced fs changes back")
	return nil
}

// copyLocalFile copies the file src to dst, permissions included.
func copyLocalFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if err := writeReaderToFile(in, dst); err != nil {
		return err
	}
	return os.Chmod(dst, info.Mode().Perm())
}

// syncPathMirror makes dst an exact copy of the directory src: its files,
// directories and symlinks - a symlink is copied as one, never followed. A
// file whose content is unchanged is left alone, keeping the modification
// time the manifest tells changed files by.
func syncPathMirror(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return &os.PathError{Op: "sync", Path: src, Err: fs.ErrInvalid}
	}

	if dstInfo, err := os.Stat(dst); err == nil && !dstInfo.IsDir() {
		return fmt.Errorf("destination must be a directory: %s", dst)
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}

	if err := removeExtraneous(src, dst); err != nil {
		return err
	}
	return copyMissingOrChanged(src, dst)
}

// removeExtraneous deletes what dst holds that src does not, or holds as a
// different kind of entry (file, directory, symlink).
func removeExtraneous(src, dst string) error {
	if _, err := os.Stat(dst); os.IsNotExist(err) {
		return nil
	}
	return filepath.WalkDir(dst, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || path == dst {
			return walkErr
		}
		rel, err := filepath.Rel(dst, path)
		if err != nil {
			return err
		}
		srcInfo, err := os.Lstat(filepath.Join(src, rel))
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if err == nil && srcInfo.Mode().Type() == entry.Type() {
			return nil
		}
		if err := os.RemoveAll(path); err != nil {
			return err
		}
		if entry.IsDir() {
			return filepath.SkipDir
		}
		return nil
	})
}

func copyMissingOrChanged(src, dst string) error {
	return filepath.WalkDir(src, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)

		switch {
		case entry.IsDir():
			return os.MkdirAll(target, 0o755)
		case entry.Type()&fs.ModeSymlink != 0:
			linkTarget, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if current, err := os.Readlink(target); err == nil && current == linkTarget {
				return nil
			}
			return writeSymlink(linkTarget, target)
		case entry.Type().IsRegular():
			same, err := sameContent(path, target)
			if err != nil {
				return err
			}
			if !same {
				return copyLocalFile(path, target)
			}
			return syncPermissions(path, target)
		default:
			return nil
		}
	})
}

// syncPermissions gives dst the permissions of src, if they differ.
func syncPermissions(src, dst string) error {
	srcInfo, err := os.Stat(src)
	if err != nil {
		return err
	}
	dstInfo, err := os.Stat(dst)
	if err != nil || dstInfo.Mode().Perm() == srcInfo.Mode().Perm() {
		return err
	}
	return os.Chmod(dst, srcInfo.Mode().Perm())
}

// sameContent reports whether the files a and b hold the same bytes; a
// missing b is no error, just different.
func sameContent(a, b string) (bool, error) {
	aInfo, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	bInfo, err := os.Stat(b)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil || aInfo.Size() != bInfo.Size() {
		return false, err
	}

	aFile, err := os.Open(a)
	if err != nil {
		return false, err
	}
	defer aFile.Close()
	bFile, err := os.Open(b)
	if err != nil {
		return false, err
	}
	defer bFile.Close()

	aChunk, bChunk := make([]byte, 64*1024), make([]byte, 64*1024)
	for {
		aRead, aErr := io.ReadFull(aFile, aChunk)
		bRead, bErr := io.ReadFull(bFile, bChunk)
		if !bytes.Equal(aChunk[:aRead], bChunk[:bRead]) {
			return false, nil
		}
		if aErr == io.EOF || aErr == io.ErrUnexpectedEOF {
			return bErr == aErr, nil
		}
		if aErr != nil {
			return false, aErr
		}
		if bErr != nil {
			return false, bErr
		}
	}
}

func writeReaderToFile(r io.Reader, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}

	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()

	if _, err := io.Copy(out, r); err != nil {
		return err
	}

	return out.Sync()
}
