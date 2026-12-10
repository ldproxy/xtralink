package drivers

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"github.com/ldproxy/xtralink/lib/drivers/gittest"
)

func pullGit(t *testing.T, remote Remote) {
	t.Helper()
	// A fresh driver each time: one driver pulls a repository at most once.
	if err := NewGitDriver(zerolog.Nop()).Sync(remote); err != nil {
		t.Fatalf("git sync: %v", err)
	}
}

func TestGitTag_TagsThePulledCommitOfAShallowClone(t *testing.T) {
	repo := gittest.NewRepo(t)
	first := repo.Commit(map[string]string{"a.yml": "a"})
	remote := Remote{ID: "src", Type: "GIT", URL: repo.URL, Tag: "main", ResolvedLocalPath: filepath.Join(t.TempDir(), "src"), ManifestPath: filepath.Join(t.TempDir(), "src.json")}
	pullGit(t, remote)
	if _, err := os.Stat(filepath.Join(remote.ResolvedLocalPath, ".git", "shallow")); err != nil {
		t.Fatalf("expected a shallow clone: %v", err)
	}

	tag := GitTag{Remote: remote, Name: "bplan/1.0.0", Message: "sha256:abc"}
	if err := tag.Push(); err != nil {
		t.Fatalf("Push: %v", err)
	}

	commit, message, found := repo.TagCommit("bplan/1.0.0")
	if !found || commit != first {
		t.Fatalf("tag points at %s (found %v), want %s", commit, found, first)
	}
	if !strings.Contains(message, "sha256:abc") {
		t.Errorf("tag message %q should carry the given message", message)
	}

	if err := tag.Push(); err != nil {
		t.Errorf("tagging the same commit again should succeed, got %v", err)
	}
}

// The remote branch has moved on since the pull: the shallow clone lacks
// the remote's new commits, and the tag must still go to the pulled one.
func TestGitTag_RemoteMovedOnSincePull(t *testing.T) {
	repo := gittest.NewRepo(t)
	repo.Commit(map[string]string{"a.yml": "a"})
	remote := Remote{ID: "src", Type: "GIT", URL: repo.URL, Tag: "main", ResolvedLocalPath: filepath.Join(t.TempDir(), "src"), ManifestPath: filepath.Join(t.TempDir(), "src.json")}
	pullGit(t, remote)
	pulled := repo.Commit(map[string]string{"a.yml": "b"})
	pullGit(t, remote)
	repo.Commit(map[string]string{"a.yml": "c"})

	if err := (GitTag{Remote: remote, Name: "v2", Message: "m"}).Push(); err != nil {
		t.Fatalf("Push: %v", err)
	}
	if commit, _, _ := repo.TagCommit("v2"); commit != pulled {
		t.Errorf("tag points at %s, want the pulled commit %s", commit, pulled)
	}
}

func TestGitTag_SameNameOnAnotherCommitIsError(t *testing.T) {
	repo := gittest.NewRepo(t)
	first := repo.Commit(map[string]string{"a.yml": "a"})
	remote := Remote{ID: "src", Type: "GIT", URL: repo.URL, Tag: "main", ResolvedLocalPath: filepath.Join(t.TempDir(), "src"), ManifestPath: filepath.Join(t.TempDir(), "src.json")}
	pullGit(t, remote)
	tag := GitTag{Remote: remote, Name: "v1", Message: "m"}
	if err := tag.Push(); err != nil {
		t.Fatalf("Push: %v", err)
	}

	repo.Commit(map[string]string{"a.yml": "b"})
	pullGit(t, remote)

	if err := tag.Check(); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("Check: expected an already-exists error, got %v", err)
	}
	if err := tag.Push(); err == nil {
		t.Error("Push: expected an error for a tag on another commit")
	}
	if commit, _, _ := repo.TagCommit("v1"); commit != first {
		t.Errorf("tag was moved to %s, want it left on %s", commit, first)
	}
}

func TestGitTag_FilteredPackageTagsTheCachedClone(t *testing.T) {
	repo := gittest.NewRepo(t)
	pulled := repo.Commit(map[string]string{"a.yml": "a", "b.md": "b"})
	remote := Remote{
		ID: "src", Type: "GIT", URL: repo.URL, Tag: "main",
		ResolvedLocalPath: filepath.Join(t.TempDir(), "src"),
		ManifestPath:      filepath.Join(t.TempDir(), "src.json"),
		Filter:            Filter{Include: []string{"*.yml"}},
	}
	pullGit(t, remote)

	if err := (GitTag{Remote: remote, Name: "v1", Message: "m"}).Push(); err != nil {
		t.Fatalf("Push: %v", err)
	}
	if commit, _, _ := repo.TagCommit("v1"); commit != pulled {
		t.Errorf("tag points at %s, want %s", commit, pulled)
	}
}

// Packages with the same URL and ref share one cache clone. Another
// package's later pull moves that clone, but must not move the commit this
// package's tag lands on.
func TestGitTag_SharedCacheCloneMovedByAnotherPackage(t *testing.T) {
	repo := gittest.NewRepo(t)
	pulled := repo.Commit(map[string]string{"a.yml": "a", "b.md": "b"})
	manifests := t.TempDir()
	filtered := func(id, include string) Remote {
		return Remote{
			ID: id, Type: "GIT", URL: repo.URL, Tag: "main",
			ResolvedLocalPath: filepath.Join(t.TempDir(), id),
			ManifestPath:      filepath.Join(manifests, id+".json"),
			Filter:            Filter{Include: []string{include}},
		}
	}
	tagged, other := filtered("tagged", "*.yml"), filtered("other", "*.md")
	pullGit(t, tagged)
	repo.Commit(map[string]string{"b.md": "c"})
	pullGit(t, other)

	if err := (GitTag{Remote: tagged, Name: "v1", Message: "m"}).Push(); err != nil {
		t.Fatalf("Push: %v", err)
	}
	if commit, _, _ := repo.TagCommit("v1"); commit != pulled {
		t.Errorf("tag points at %s, want the commit package tagged was pulled at, %s", commit, pulled)
	}
}

func TestGitTag_UnpulledPackageIsError(t *testing.T) {
	repo := gittest.NewRepo(t)
	repo.Commit(map[string]string{"a.yml": "a"})
	remote := Remote{ID: "src", Type: "GIT", URL: repo.URL, Tag: "main",
		ResolvedLocalPath: filepath.Join(t.TempDir(), "src"), ManifestPath: filepath.Join(t.TempDir(), "src.json")}

	if err := (GitTag{Remote: remote, Name: "v1", Message: "m"}).Check(); err == nil {
		t.Fatal("tagging a package that was never pulled should fail")
	}
}
