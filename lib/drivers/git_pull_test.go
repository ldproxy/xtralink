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
	"github.com/go-git/go-git/v5/plumbing/object"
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

func TestGitSync_FollowsAChangedBranch(t *testing.T) {
	repo := gittest.NewRepo(t)
	repo.Commit(map[string]string{"a.yml": "main"})
	repo.CommitOn("feature", map[string]string{"a.yml": "feature 1"})
	repo.CommitOn("feature", map[string]string{"a.yml": "feature 2"})
	remote := clonedRemote(t, repo)

	remote.Tag = "feature"
	pullGit(t, remote)

	if got := readFile(t, filepath.Join(remote.ResolvedLocalPath, "a.yml")); got != "feature 2" {
		t.Errorf("a.yml = %q, want the tip of feature", got)
	}
	clone, _ := git.PlainOpen(remote.ResolvedLocalPath)
	if head, _ := clone.Reference(plumbing.HEAD, false); head.Target() != plumbing.NewBranchReferenceName("feature") {
		t.Errorf("HEAD = %v, want the branch feature", head)
	}

	repo.CommitOn("feature", map[string]string{"a.yml": "feature 3"})
	pullGit(t, remote)
	if got := readFile(t, filepath.Join(remote.ResolvedLocalPath, "a.yml")); got != "feature 3" {
		t.Errorf("a.yml = %q after the next pull, want feature 3", got)
	}

	remote.Tag = "main"
	pullGit(t, remote)
	if got := readFile(t, filepath.Join(remote.ResolvedLocalPath, "a.yml")); got != "main" {
		t.Errorf("a.yml = %q after switching back, want main", got)
	}
}

func TestGitSync_PullsSeveralNewCommitsIntoAShallowClone(t *testing.T) {
	repo := gittest.NewRepo(t)
	repo.Commit(map[string]string{"a.yml": "1"})
	remote := clonedRemote(t, repo)

	repo.Commit(map[string]string{"a.yml": "2"})
	repo.Commit(map[string]string{"a.yml": "3"})
	pullGit(t, remote)
	repo.Commit(map[string]string{"a.yml": "4"})
	repo.Commit(map[string]string{"a.yml": "5"})
	pullGit(t, remote)

	if got := readFile(t, filepath.Join(remote.ResolvedLocalPath, "a.yml")); got != "5" {
		t.Errorf("a.yml = %q, want 5", got)
	}
}

func TestGitSync_LocalCommitIsNotOverwritten(t *testing.T) {
	repo := gittest.NewRepo(t)
	repo.Commit(map[string]string{"a.yml": "1"})
	remote := clonedRemote(t, repo)
	clone, err := git.PlainOpen(remote.ResolvedLocalPath)
	if err != nil {
		t.Fatal(err)
	}
	resolveInPlace(t, filepath.Join(remote.ResolvedLocalPath, "b.yml"), "local")
	wt, _ := clone.Worktree()
	if _, err := wt.Add("b.yml"); err != nil {
		t.Fatal(err)
	}
	local, err := wt.Commit("local", &git.CommitOptions{Author: &object.Signature{Name: "t", Email: "t@example.com"}})
	if err != nil {
		t.Fatal(err)
	}

	repo.Commit(map[string]string{"a.yml": "2"})
	err = NewGitDriver(zerolog.Nop()).Sync(remote)

	if err == nil || !strings.Contains(err.Error(), "not on origin") {
		t.Fatalf("err = %v, want local commits reported", err)
	}
	if head, _ := clone.Head(); head.Hash() != local {
		t.Errorf("HEAD = %s, want the local commit %s", head.Hash(), local)
	}
}

func TestGitSync_FollowsAChangeFromBranchToTag(t *testing.T) {
	repo := gittest.NewRepo(t)
	tagged := repo.Commit(map[string]string{"a.yml": "tagged"})
	repo.Tag("v1")
	repo.Commit(map[string]string{"a.yml": "later"})
	remote := clonedRemote(t, repo)

	remote.Tag = "v1"
	pullGit(t, remote)

	clone, _ := git.PlainOpen(remote.ResolvedLocalPath)
	if head, _ := clone.Head(); head.Hash() != tagged {
		t.Errorf("HEAD = %s, want the tagged commit %s", head.Hash(), tagged)
	}
	if got := readFile(t, filepath.Join(remote.ResolvedLocalPath, "a.yml")); got != "tagged" {
		t.Errorf("a.yml = %q, want tagged", got)
	}
}
