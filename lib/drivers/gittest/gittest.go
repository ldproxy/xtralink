// Package gittest provides a local bare git repository for tests that pull
// from and push to git without a network.
package gittest

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// Repo is a bare repository (URL) with a branch main, fed through a
// separate working clone.
type Repo struct {
	t    *testing.T
	URL  string
	work *git.Repository
	dir  string
}

func NewRepo(t *testing.T) *Repo {
	t.Helper()
	main := git.InitOptions{DefaultBranch: plumbing.Main}

	bareDir := filepath.Join(t.TempDir(), "remote.git")
	if _, err := git.PlainInitWithOptions(bareDir, &git.PlainInitOptions{Bare: true, InitOptions: main}); err != nil {
		t.Fatalf("init bare repo: %v", err)
	}

	workDir := t.TempDir()
	work, err := git.PlainInitWithOptions(workDir, &git.PlainInitOptions{InitOptions: main})
	if err != nil {
		t.Fatalf("init work repo: %v", err)
	}
	if _, err := work.CreateRemote(&config.RemoteConfig{Name: "origin", URLs: []string{bareDir}}); err != nil {
		t.Fatalf("add origin: %v", err)
	}

	return &Repo{t: t, URL: bareDir, work: work, dir: workDir}
}

// Commit writes files (slash-separated path -> content) and pushes them to
// main as one commit.
func (r *Repo) Commit(files map[string]string) plumbing.Hash {
	r.t.Helper()
	wt, err := r.work.Worktree()
	if err != nil {
		r.t.Fatalf("worktree: %v", err)
	}
	for rel, content := range files {
		path := filepath.Join(r.dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			r.t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			r.t.Fatalf("WriteFile: %v", err)
		}
		if _, err := wt.Add(rel); err != nil {
			r.t.Fatalf("add %s: %v", rel, err)
		}
	}
	hash, err := wt.Commit("test commit", &git.CommitOptions{
		Author: &object.Signature{Name: "test", Email: "test@example.com", When: time.Now()},
	})
	if err != nil {
		r.t.Fatalf("commit: %v", err)
	}
	err = r.work.Push(&git.PushOptions{RefSpecs: []config.RefSpec{"refs/heads/main:refs/heads/main"}})
	if err != nil {
		r.t.Fatalf("push: %v", err)
	}
	return hash
}

// TagCommit returns the commit tag name points at in the bare repository,
// and the tag's message when it is annotated.
func (r *Repo) TagCommit(name string) (commit plumbing.Hash, message string, found bool) {
	r.t.Helper()
	bare, err := git.PlainOpen(r.URL)
	if err != nil {
		r.t.Fatalf("open bare repo: %v", err)
	}
	ref, err := bare.Tag(name)
	if err == git.ErrTagNotFound {
		return plumbing.ZeroHash, "", false
	}
	if err != nil {
		r.t.Fatalf("read tag %s: %v", name, err)
	}
	tag, err := bare.TagObject(ref.Hash())
	if err == plumbing.ErrObjectNotFound {
		return ref.Hash(), "", true
	}
	if err != nil {
		r.t.Fatalf("read tag object %s: %v", name, err)
	}
	return tag.Target, tag.Message, true
}
