package drivers

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
)

// alwaysExcluded are directory names that never belong to content: a git
// clone's metadata and xtralink's own bookkeeping. They are skipped at any
// depth, whatever a Filter says.
var alwaysExcluded = map[string]bool{".git": true, ".xtralink": true}

// Filter selects files by their slash-separated path relative to a content
// root, using doublestar globs. An empty Include selects everything, and
// Exclude wins over Include.
type Filter struct {
	Include []string
	Exclude []string
}

func (f Filter) IsEmpty() bool {
	return len(f.Include) == 0 && len(f.Exclude) == 0
}

// Validate reports the first pattern that is not a valid glob.
func (f Filter) Validate() error {
	for _, pattern := range append(append([]string{}, f.Include...), f.Exclude...) {
		if !doublestar.ValidatePattern(pattern) {
			return fmt.Errorf("invalid glob pattern %q", pattern)
		}
	}
	return nil
}

// Matches reports whether the file at relPath belongs to the selection.
func (f Filter) Matches(relPath string) bool {
	if IsAlwaysExcluded(relPath) {
		return false
	}
	if matchesAny(f.Exclude, relPath) {
		return false
	}
	return len(f.Include) == 0 || matchesAny(f.Include, relPath)
}

// IsAlwaysExcluded reports whether relPath lies in a directory that is never
// content (s. alwaysExcluded).
func IsAlwaysExcluded(relPath string) bool {
	for _, segment := range strings.Split(relPath, "/") {
		if alwaysExcluded[segment] {
			return true
		}
	}
	return false
}

func matchesAny(patterns []string, relPath string) bool {
	for _, pattern := range patterns {
		if doublestar.MatchUnvalidated(pattern, relPath) {
			return true
		}
	}
	return false
}

// PruneMirror removes every file below dir that filter does not select, and
// the directories left empty by that. A .git directory goes as a whole - a
// mirror copied from a clone brings it along - while .xtralink is
// xtralink's own state and is never touched.
func PruneMirror(dir string, filter Filter) error {
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == dir {
			return nil
		}
		switch {
		case entry.IsDir() && entry.Name() == ".xtralink":
			return filepath.SkipDir
		case entry.IsDir() && entry.Name() == ".git":
			if err := os.RemoveAll(path); err != nil {
				return err
			}
			return filepath.SkipDir
		case entry.IsDir():
			return nil
		}

		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if filter.Matches(filepath.ToSlash(rel)) {
			return nil
		}
		return os.Remove(path)
	})
	if err == nil {
		err = removeEmptyDirs(dir)
	}
	if err != nil {
		return fmt.Errorf("could not apply the filter to %s: %w", dir, err)
	}
	return nil
}

// removeEmptyDirs removes the directories below dir that hold no files,
// leaving dir itself in place.
func removeEmptyDirs(dir string) error {
	var dirs []string
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() && path != dir {
			dirs = append(dirs, path)
		}
		return nil
	})
	if err != nil {
		return err
	}

	// Deepest first, so a parent is only looked at once its children are gone.
	for i := len(dirs) - 1; i >= 0; i-- {
		if entries, err := os.ReadDir(dirs[i]); err == nil && len(entries) == 0 {
			if err := os.Remove(dirs[i]); err != nil {
				return err
			}
		}
	}
	return nil
}
