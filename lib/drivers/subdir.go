package drivers

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// resolveSubdir returns the directory subdir of root with every symlink on
// the way resolved: walking a symlink yields the link, not the files of the
// directory it points at. Wherever symlinks lead, the directory must lie
// inside root.
func resolveSubdir(root, subdir string) (string, error) {
	cleaned := filepath.Clean(strings.TrimSpace(subdir))
	if filepath.IsAbs(cleaned) {
		return "", fmt.Errorf("path must be relative: %s", subdir)
	}
	physicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(physicalRoot, cleaned))
	if err != nil {
		return "", fmt.Errorf("path not found (%s): %w", subdir, err)
	}
	if !isInside(resolved, physicalRoot) {
		return "", fmt.Errorf("path %s leads outside its root %s", subdir, root)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("path must point to a directory, but got a file: %s", subdir)
	}
	return resolved, nil
}
