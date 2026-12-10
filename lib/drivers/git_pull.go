package drivers

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
)

func pullKeepingLFSContent(repo *git.Repository, ref plumbing.ReferenceName, auth *githttp.BasicAuth) error {
	resolved, err := setAsideResolvedLFS(repo)
	if err != nil {
		return err
	}
	return errors.Join(updateClone(repo, ref, auth), resolved.restore())
}

// updateClone fetches ref and moves the worktree to it, switching to it when
// the package's branch or tag changed since the clone. It does not use
// go-git's pull: on a shallow clone that fails with "object not found" once
// more than one commit arrived, and it moves the branch before it finds out
// the worktree cannot follow.
func updateClone(repo *git.Repository, ref plumbing.ReferenceName, auth *githttp.BasicAuth) error {
	tracking := ref
	if ref.IsBranch() {
		tracking = plumbing.NewRemoteReferenceName("origin", ref.Short())
	}
	lastFetched, _ := repo.Reference(tracking, true)

	err := repo.Fetch(&git.FetchOptions{
		RemoteName: "origin",
		RefSpecs:   []config.RefSpec{config.RefSpec("+" + ref.String() + ":" + tracking.String())},
		Depth:      1,
		Auth:       auth,
		Tags:       git.NoTags,
	})
	if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
		return fmt.Errorf("fetch %s: %w", ref, err)
	}
	fetched, err := repo.Reference(tracking, true)
	if err != nil {
		return err
	}
	commit := fetched.Hash()
	if annotated, err := repo.TagObject(commit); err == nil {
		commit = annotated.Target
	}

	wt, err := repo.Worktree()
	if err != nil {
		return err
	}
	if !ref.IsBranch() {
		return wt.Checkout(&git.CheckoutOptions{Hash: commit})
	}
	if _, err := repo.Reference(ref, false); err != nil {
		return wt.Checkout(&git.CheckoutOptions{Branch: ref, Hash: commit, Create: true})
	}
	if !isCheckedOut(repo, ref) {
		if err := wt.Checkout(&git.CheckoutOptions{Branch: ref}); err != nil {
			return err
		}
	}

	local, err := repo.Reference(ref, true)
	if err != nil {
		return err
	}
	if local.Hash() == commit {
		return nil
	}
	wasFetched := lastFetched != nil && lastFetched.Hash() == local.Hash()
	if !wasFetched && !reaches(repo, commit, local.Hash()) {
		return fmt.Errorf("branch %s has commits that are not on origin (%s), push or drop them", ref.Short(), local.Hash())
	}
	return wt.Reset(&git.ResetOptions{Commit: commit, Mode: git.MergeReset})
}

// reaches reports whether target is an ancestor of from, as far as the
// clone has the history: a shallow clone ends early.
func reaches(repo *git.Repository, from, target plumbing.Hash) bool {
	seen := map[plumbing.Hash]bool{}
	pending := []plumbing.Hash{from}
	for len(pending) > 0 {
		hash := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if hash == target {
			return true
		}
		if seen[hash] {
			continue
		}
		seen[hash] = true
		if commit, err := repo.CommitObject(hash); err == nil {
			pending = append(pending, commit.ParentHashes...)
		}
	}
	return false
}

// isCheckedOut reports whether the worktree is on ref: on the branch, or at
// the commit of the tag.
func isCheckedOut(repo *git.Repository, ref plumbing.ReferenceName) bool {
	head, err := repo.Reference(plumbing.HEAD, false)
	if err != nil {
		return false
	}
	if ref.IsBranch() {
		return head.Type() == plumbing.SymbolicReference && head.Target() == ref
	}
	tag, err := repo.Reference(ref, true)
	if err != nil {
		return false
	}
	commit := tag.Hash()
	if annotated, err := repo.TagObject(tag.Hash()); err == nil {
		commit = annotated.Target
	}
	resolvedHead, err := repo.Head()
	return err == nil && resolvedHead.Hash() == commit
}

// setAsideFile is an LFS file whose content resolveLFS put in place of its
// pointer, moved out of the worktree for a pull.
type setAsideFile struct {
	path    string
	stashed string
	pointer []byte
}

type setAsideFiles struct {
	dir   string
	files []setAsideFile
}

// setAsideResolvedLFS puts the pointers back in place of the LFS files
// resolveLFS filled in. go-git does not run the LFS filters, so it takes
// those files for local changes and refuses to pull. Any other local change
// is an error, before anything is touched.
func setAsideResolvedLFS(repo *git.Repository) (*setAsideFiles, error) {
	wt, err := repo.Worktree()
	if err != nil {
		return nil, err
	}
	status, err := wt.Status()
	if err != nil {
		return nil, fmt.Errorf("could not read the status of %s: %w", wt.Filesystem.Root(), err)
	}
	staged, err := repo.Storer.Index()
	if err != nil {
		return nil, err
	}

	root := wt.Filesystem.Root()
	set := &setAsideFiles{dir: filepath.Join(root, ".git", "xtralink-lfs")}
	var changed []string
	for path, fileStatus := range status {
		if fileStatus.Worktree == git.Unmodified || fileStatus.Worktree == git.Untracked {
			continue
		}
		pointer, isResolved, err := resolvedLFSPointer(repo, staged.Entries, root, path)
		if err != nil {
			return nil, err
		}
		if !isResolved {
			changed = append(changed, path)
			continue
		}
		set.files = append(set.files, setAsideFile{path: filepath.Join(root, filepath.FromSlash(path)), pointer: pointer})
	}
	if len(changed) > 0 {
		slices.Sort(changed)
		return nil, fmt.Errorf("%s has local changes, commit or discard them: %s", root, strings.Join(changed, ", "))
	}

	for i := range set.files {
		if err := set.stash(i); err != nil {
			return nil, errors.Join(err, set.restore())
		}
	}
	return set, nil
}

func (s *setAsideFiles) stash(i int) error {
	file := &s.files[i]
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	info, err := os.Stat(file.path)
	if err != nil {
		return err
	}
	stashed := filepath.Join(s.dir, strconv.Itoa(i))
	if err := os.Rename(file.path, stashed); err != nil {
		return err
	}
	file.stashed = stashed
	return os.WriteFile(file.path, file.pointer, info.Mode().Perm())
}

// restore brings back the content of every file the pull left at its
// pointer. A file the pull changed keeps what the pull wrote; resolveLFS
// fills it in if it is a new pointer.
func (s *setAsideFiles) restore() error {
	var errs []error
	for _, file := range s.files {
		if file.stashed == "" {
			continue
		}
		current, err := os.ReadFile(file.path)
		if err == nil && bytes.Equal(current, file.pointer) {
			errs = append(errs, os.Rename(file.stashed, file.path))
		} else {
			errs = append(errs, os.Remove(file.stashed))
		}
	}
	if len(s.files) > 0 {
		errs = append(errs, os.Remove(s.dir))
	}
	return errors.Join(errs...)
}

// resolvedLFSPointer reports whether the file at path is the resolved
// content of the LFS pointer the index holds for it, and returns the pointer.
func resolvedLFSPointer(repo *git.Repository, entries []*index.Entry, root, path string) ([]byte, bool, error) {
	i := slices.IndexFunc(entries, func(e *index.Entry) bool { return e.Name == path })
	if i < 0 {
		return nil, false, nil
	}
	blob, err := repo.BlobObject(entries[i].Hash)
	if err != nil || blob.Size > lfsPointerMaxSize {
		return nil, false, nil
	}
	reader, err := blob.Reader()
	if err != nil {
		return nil, false, err
	}
	pointer, err := io.ReadAll(reader)
	reader.Close()
	if err != nil {
		return nil, false, err
	}
	oid, size, isPointer := parseLFSPointer(pointer)
	if !isPointer {
		return nil, false, nil
	}

	file, err := os.Open(filepath.Join(root, filepath.FromSlash(path)))
	if err != nil {
		return nil, false, nil
	}
	defer file.Close()
	hash := sha256.New()
	written, err := io.Copy(hash, file)
	if err != nil {
		return nil, false, err
	}
	return pointer, written == size && hex.EncodeToString(hash.Sum(nil)) == oid, nil
}
