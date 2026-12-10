package actions

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/ldproxy/xtralink/app"
)

// mirrorPath resolves a package-root-relative, slash-form path (the form
// pkg:find_any/pkg:find_each hand out) to an absolute path inside p's local
// mirror, refusing one that would land outside it.
//
// Containment is checked rather than assumed: a path can also come from a
// hand-written workflow or an interpolated --input, and one climbing out
// with ".." would have a package's action write somewhere the package does
// not own - somewhere SyncBack would never carry to the remote, and that a
// move could delete from.
func mirrorPath(p *app.Package, relPath string) (string, error) {
	resolved := filepath.Join(p.ResolvedLocalPath, filepath.FromSlash(relPath))

	rel, err := filepath.Rel(p.ResolvedLocalPath, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q resolves outside the local mirror of package %q", relPath, p.Id)
	}
	return resolved, nil
}
