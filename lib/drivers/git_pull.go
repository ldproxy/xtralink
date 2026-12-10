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
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
)

func pullWithRefFallback(repo *git.Repository, ref string, auth *githttp.BasicAuth) error {
	resolved, err := setAsideResolvedLFS(repo)
	if err != nil {
		return err
	}

	pullErr := pullBranchOrTag(repo, ref, auth)
	return errors.Join(pullErr, resolved.restore())
}

func pullBranchOrTag(repo *git.Repository, ref string, auth *githttp.BasicAuth) error {
	branchErr := pullWithReference(repo, plumbing.NewBranchReferenceName(ref), auth)
	if branchErr == nil {
		return nil
	}

	tagErr := pullWithReference(repo, plumbing.NewTagReferenceName(ref), auth)
	if tagErr == nil {
		return nil
	}

	return fmt.Errorf("pull failed for ref %q as branch (%v) and tag (%v)", ref, branchErr, tagErr)
}

// pullWithReference moves the branch back when the pull fails: go-git moves
// it before it updates the worktree, so a refused worktree update would
// otherwise leave HEAD ahead of the files.
func pullWithReference(repo *git.Repository, ref plumbing.ReferenceName, auth *githttp.BasicAuth) error {
	wt, err := repo.Worktree()
	if err != nil {
		return err
	}
	head, headErr := repo.Head()

	err = wt.Pull(&git.PullOptions{
		RemoteName:    "origin",
		Depth:         1,
		SingleBranch:  true,
		ReferenceName: ref,
		Auth:          auth,
	})
	if err == nil || errors.Is(err, git.NoErrAlreadyUpToDate) {
		return nil
	}
	if headErr == nil {
		if resetErr := repo.Storer.SetReference(plumbing.NewHashReference(head.Name(), head.Hash())); resetErr != nil {
			return errors.Join(err, fmt.Errorf("could not move %s back to %s: %w", head.Name(), head.Hash(), resetErr))
		}
	}
	return err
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
