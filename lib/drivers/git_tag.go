package drivers

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/go-git/go-git/v5/storage/memory"
)

// GitTag is an annotated tag on the commit a GIT package was last pulled at.
type GitTag struct {
	Remote  Remote
	Name    string
	Message string
}

// PulledCommit returns the commit the tag is set on: the one the package
// was last pulled at.
func (t GitTag) PulledCommit() (string, error) {
	return PulledCommit(t.Remote)
}

// PulledCommit is the commit the GIT package at remote was last pulled at.
func PulledCommit(remote Remote) (string, error) {
	commit, err := readPulledCommit(remote)
	return commit.String(), err
}

// Check fails if the tag already exists at the remote on a commit other
// than the pulled one - the conflict Push would run into, found before
// anything else was published.
func (t GitTag) Check() error {
	_, _, _, err := t.resolve()
	return err
}

// Push creates the tag and pushes it to the remote. A tag that already
// exists there on the pulled commit counts as success; one on another
// commit is an error. Nothing is ever force-pushed.
func (t GitTag) Push() error {
	repo, commit, alreadyTagged, err := t.resolve()
	if err != nil || alreadyTagged {
		return err
	}

	// A tag left behind in the clone by an earlier, failed push would
	// block CreateTag; the remote, checked above, is what counts.
	if err := repo.DeleteTag(t.Name); err != nil && !errors.Is(err, git.ErrTagNotFound) {
		return fmt.Errorf("could not replace local git tag %q: %w", t.Name, err)
	}
	_, err = repo.CreateTag(t.Name, commit, &git.CreateTagOptions{
		Tagger:  &object.Signature{Name: "xtralink", When: time.Now()},
		Message: t.Message,
	})
	if err != nil {
		return fmt.Errorf("could not create git tag %q: %w", t.Name, err)
	}

	tagRef := plumbing.NewTagReferenceName(t.Name)
	err = repo.Push(&git.PushOptions{
		RemoteName: "origin",
		RefSpecs:   []config.RefSpec{config.RefSpec(tagRef + ":" + tagRef)},
		Auth:       gitAuth(t.Remote.User, t.Remote.Password),
	})
	if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
		return fmt.Errorf("could not push git tag %q to %s: %w", t.Name, t.Remote.URL, err)
	}
	return nil
}

// resolve opens the clone, finds the pulled commit and checks it against the
// tag at the remote.
func (t GitTag) resolve() (repo *git.Repository, pulled plumbing.Hash, alreadyTagged bool, err error) {
	dir, err := cloneDir(t.Remote)
	if err != nil {
		return nil, pulled, false, err
	}
	repo, err = git.PlainOpen(dir)
	if err != nil {
		return nil, pulled, false, fmt.Errorf("package %q has no clone at %s to tag - pull it first: %w", t.Remote.ID, dir, err)
	}
	pulled, err = readPulledCommit(t.Remote)
	if err != nil {
		return nil, pulled, false, err
	}

	existing, found, err := remoteTagCommit(t.Remote.URL, t.Name, gitAuth(t.Remote.User, t.Remote.Password))
	if err != nil {
		return nil, pulled, false, err
	}
	if found && existing != pulled {
		return nil, pulled, false, fmt.Errorf("git tag %q already exists at %s on commit %s, not on the published commit %s",
			t.Name, t.Remote.URL, existing, pulled)
	}
	return repo, pulled, found, nil
}

// pulledCommitPath is where Sync records the commit a GIT package's mirror
// was built from. The clone's HEAD is no record of that: a cache clone is
// shared by every package with the same URL and ref, and moves with each of
// their pulls.
func pulledCommitPath(remote Remote) string {
	return filepath.Join(filepath.Dir(remote.ManifestPath), remote.ID+".commit")
}

// recordPulledCommit stores the commit remote's clone is at right after a
// pull. It does nothing for a remote without a ManifestPath.
func recordPulledCommit(remote Remote) error {
	if remote.ManifestPath == "" {
		return nil
	}
	dir, err := cloneDir(remote)
	if err != nil {
		return err
	}
	repo, err := git.PlainOpen(dir)
	if err != nil {
		return fmt.Errorf("could not open the clone of package %q: %w", remote.ID, err)
	}
	head, err := repo.Head()
	if err != nil {
		return fmt.Errorf("could not read the pulled commit of package %q: %w", remote.ID, err)
	}
	path := pulledCommitPath(remote)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(head.Hash().String()), 0o644)
}

func readPulledCommit(remote Remote) (plumbing.Hash, error) {
	if remote.ManifestPath == "" {
		return plumbing.ZeroHash, fmt.Errorf("package %q has no manifest path, so its pulled commit is unknown", remote.ID)
	}
	raw, err := os.ReadFile(pulledCommitPath(remote))
	if err != nil {
		return plumbing.ZeroHash, fmt.Errorf("pulled commit of package %q is unknown - pull it first: %w", remote.ID, err)
	}
	return plumbing.NewHash(strings.TrimSpace(string(raw))), nil
}

// remoteTagCommit looks up the commit tag name points at in the remote
// repository at url.
func remoteTagCommit(url, name string, auth *githttp.BasicAuth) (plumbing.Hash, bool, error) {
	remote := git.NewRemote(memory.NewStorage(), &config.RemoteConfig{Name: "origin", URLs: []string{url}})
	refs, err := remote.List(&git.ListOptions{Auth: auth, PeelingOption: git.AppendPeeled})
	if err != nil {
		return plumbing.ZeroHash, false, fmt.Errorf("could not list the tags of %s: %w", url, err)
	}

	tagRef := plumbing.NewTagReferenceName(name).String()
	var tagged, peeled *plumbing.Reference
	for _, ref := range refs {
		switch ref.Name().String() {
		case tagRef:
			tagged = ref
		case tagRef + "^{}":
			peeled = ref
		}
	}

	// An annotated tag's ref points at the tag object; the peeled entry is
	// the commit behind it.
	switch {
	case peeled != nil:
		return peeled.Hash(), true, nil
	case tagged != nil:
		return tagged.Hash(), true, nil
	default:
		return plumbing.ZeroHash, false, nil
	}
}
