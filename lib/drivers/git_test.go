package drivers

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"

	"github.com/ldproxy/xtralink/lib/drivers/gittest"
)

// A filtered pull leaves a plain copy as the mirror. Once the filter is
// dropped, the mirror becomes the clone again - the copy must not block it.
func TestGitSync_FilterRemovedAfterFilteredPull(t *testing.T) {
	repo := gittest.NewRepo(t)
	repo.Commit(map[string]string{"a.yml": "a", "docs/b.md": "b"})
	filtered := Remote{
		ID: "src", Type: "GIT", URL: repo.URL, Tag: "main",
		ResolvedLocalPath: filepath.Join(t.TempDir(), "src"),
		ManifestPath:      filepath.Join(t.TempDir(), "src.json"),
		Filter:            Filter{Exclude: []string{"**/*.md"}},
	}
	pullGit(t, filtered)
	if err := PruneMirror(filtered.ResolvedLocalPath, filtered.Filter); err != nil {
		t.Fatal(err)
	}
	if err := RecordManifest(filtered); err != nil {
		t.Fatal(err)
	}

	unfiltered := filtered
	unfiltered.Filter = Filter{}
	pullGit(t, unfiltered)

	if _, err := os.Stat(filepath.Join(unfiltered.ResolvedLocalPath, ".git")); err != nil {
		t.Errorf("the mirror should now be the clone: %v", err)
	}
	if _, err := os.Stat(filepath.Join(unfiltered.ResolvedLocalPath, "docs", "b.md")); err != nil {
		t.Errorf("the formerly excluded file should be back: %v", err)
	}
}

// Only what the earlier pull put there is cleared; a file someone added to
// the mirror since is not deleted to make room for the clone.
func TestGitSync_KeepsUnrecordedFilesInACopiedMirror(t *testing.T) {
	repo := gittest.NewRepo(t)
	repo.Commit(map[string]string{"a.yml": "a"})
	remote := Remote{
		ID: "src", Type: "GIT", URL: repo.URL, Tag: "main",
		ResolvedLocalPath: filepath.Join(t.TempDir(), "src"),
		ManifestPath:      filepath.Join(t.TempDir(), "src.json"),
	}
	writeTree(t, remote.ResolvedLocalPath, map[string]string{"mine.txt": "mine"})

	if err := NewGitDriver(zerolog.Nop()).Sync(remote); err == nil {
		t.Error("expected the clone to refuse a directory holding unrecorded files")
	}
	if _, err := os.Stat(filepath.Join(remote.ResolvedLocalPath, "mine.txt")); err != nil {
		t.Errorf("mine.txt must survive: %v", err)
	}
}
