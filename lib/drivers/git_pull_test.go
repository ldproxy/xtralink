package drivers

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/rs/zerolog"

	"github.com/ldproxy/xtralink/lib/drivers/gittest"
)

func lfsPointerFor(content string) string {
	return fmt.Sprintf("version https://git-lfs.github.com/spec/v1\noid sha256:%x\nsize %d\n", sha256.Sum256([]byte(content)), len(content))
}

func clonedRemote(t *testing.T, repo *gittest.Repo) Remote {
	t.Helper()
	remote := Remote{ID: "src", Type: "GIT", URL: repo.URL, Tag: "main", ResolvedLocalPath: filepath.Join(t.TempDir(), "src"), ManifestPath: filepath.Join(t.TempDir(), "src.json")}
	// Cloned directly: a pull would resolve the pointers, and the test
	// repositories have no LFS server.
	if err := cloneRepo(repo.URL, remote.ResolvedLocalPath, plumbing.NewBranchReferenceName("main"), nil); err != nil {
		t.Fatal(err)
	}
	return remote
}

// resolveLFS puts the content where go-git expects the pointer.
func resolveInPlace(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestGitSync_PullsOverResolvedLFSFiles(t *testing.T) {
	repo := gittest.NewRepo(t)
	repo.Commit(map[string]string{"a.yml": "a", "dump.gz": lfsPointerFor("dump")})
	remote := clonedRemote(t, repo)
	dump := filepath.Join(remote.ResolvedLocalPath, "dump.gz")
	resolveInPlace(t, dump, "dump")

	repo.Commit(map[string]string{"a.yml": "b"})
	pullGit(t, remote)

	if got := readFile(t, filepath.Join(remote.ResolvedLocalPath, "a.yml")); got != "b" {
		t.Errorf("a.yml = %q, want the pulled b", got)
	}
	if got := readFile(t, dump); got != "dump" {
		t.Errorf("the unchanged LFS file = %q, want its resolved content", got)
	}
	if _, err := os.Stat(filepath.Join(remote.ResolvedLocalPath, ".git", "xtralink-lfs")); !os.IsNotExist(err) {
		t.Errorf("the set-aside directory should be gone: %v", err)
	}
}

// A changed LFS file comes back as its new pointer, for resolveLFS to fill in.
func TestGitPull_ChangedLFSFileGetsItsNewPointer(t *testing.T) {
	repo := gittest.NewRepo(t)
	repo.Commit(map[string]string{"dump.gz": lfsPointerFor("dump")})
	remote := clonedRemote(t, repo)
	dump := filepath.Join(remote.ResolvedLocalPath, "dump.gz")
	resolveInPlace(t, dump, "dump")

	repo.Commit(map[string]string{"dump.gz": lfsPointerFor("new dump")})
	clone, err := git.PlainOpen(remote.ResolvedLocalPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := pullKeepingLFSContent(clone, plumbing.NewBranchReferenceName("main"), nil); err != nil {
		t.Fatalf("pull: %v", err)
	}

	if got := readFile(t, dump); got != lfsPointerFor("new dump") {
		t.Errorf("dump.gz = %q, want the new pointer", got)
	}
}

func TestGitSync_LocalChangeFailsWithoutMovingTheBranch(t *testing.T) {
	repo := gittest.NewRepo(t)
	first := repo.Commit(map[string]string{"a.yml": "a", "b.yml": "b", "dump.gz": lfsPointerFor("dump")})
	remote := clonedRemote(t, repo)
	resolveInPlace(t, filepath.Join(remote.ResolvedLocalPath, "dump.gz"), "dump")
	resolveInPlace(t, filepath.Join(remote.ResolvedLocalPath, "b.yml"), "edited")

	repo.Commit(map[string]string{"a.yml": "changed"})
	err := NewGitDriver(zerolog.Nop()).Sync(remote)

	if err == nil || !strings.Contains(err.Error(), "b.yml") || strings.Contains(err.Error(), "dump.gz") {
		t.Fatalf("err = %v, want a local change in b.yml only", err)
	}
	clone, _ := git.PlainOpen(remote.ResolvedLocalPath)
	if head, _ := clone.Head(); head.Hash() != first {
		t.Errorf("HEAD = %s, want it left at %s", head.Hash(), first)
	}
	if got := readFile(t, filepath.Join(remote.ResolvedLocalPath, "b.yml")); got != "edited" {
		t.Errorf("the local change was lost: b.yml = %q", got)
	}
	if got := readFile(t, filepath.Join(remote.ResolvedLocalPath, "dump.gz")); got != "dump" {
		t.Errorf("dump.gz = %q, want its resolved content", got)
	}
}
