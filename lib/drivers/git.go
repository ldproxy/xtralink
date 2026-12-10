package drivers

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/go-git/go-git/v5/storage/memory"
	"github.com/rs/zerolog"
)

type gitDriver struct {
	mu           sync.Mutex
	updatedRepos map[string]bool
	logger       zerolog.Logger
}

func NewGitDriver(logger zerolog.Logger) SyncDriver {
	return &gitDriver{updatedRepos: map[string]bool{}, logger: logger}
}

func (d *gitDriver) Sync(remote Remote) error {
	if strings.TrimSpace(remote.URL) == "" {
		return fmt.Errorf("git url is empty")
	}
	if strings.TrimSpace(remote.ResolvedLocalPath) == "" {
		return fmt.Errorf("destination is empty")
	}

	user := strings.TrimSpace(remote.User)
	password := strings.TrimSpace(remote.Password)

	auth := gitAuth(user, password)
	ref := gitRef(remote)
	var err error

	if clonesIntoMirror(remote) {
		err = d.syncFullRepo(remote, ref, auth)
	} else {
		err = d.syncSubpathViaCache(remote, ref, auth)
	}
	if err != nil {
		return err
	}
	return recordPulledCommit(remote)
}

// clonesIntoMirror reports whether remote's local mirror is the clone
// itself. A filtered package's must not be: pruning tracked files from a
// clone leaves unstaged changes that make the next pull fail, so it is
// cloned into the cache and mirrored from there, like a subpath.
func clonesIntoMirror(remote Remote) bool {
	return strings.TrimSpace(remote.Path) == "" && remote.Filter.IsEmpty()
}

// cloneDir is where Sync keeps the clone of remote.
func cloneDir(remote Remote) (string, error) {
	if clonesIntoMirror(remote) {
		return remote.ResolvedLocalPath, nil
	}
	return cacheRepoPath(remote.URL, gitRef(remote))
}

func gitRef(remote Remote) string {
	if ref := strings.TrimSpace(remote.Tag); ref != "" {
		return ref
	}
	return "main"
}

func (d *gitDriver) syncFullRepo(remote Remote, ref string, auth *githttp.BasicAuth) error {
	if err := clearCopiedMirror(remote); err != nil {
		return err
	}
	changed, err := d.syncOrCloneRepo(remote.ResolvedLocalPath, remote.URL, ref, auth)
	if err != nil {
		return err
	}

	if changed {
		if err := resolveLFS(d.logger, remote.URL, auth, remote.ResolvedLocalPath); err != nil {
			return fmt.Errorf("LFS resolution failed for %s: %w", remote.ResolvedLocalPath, err)
		}
	}

	d.logger.Info().
		Str("url", remote.URL).
		Str("ref", ref).
		Str("target", remote.ResolvedLocalPath).
		Msg("synced full repository")
	return nil
}

// clearCopiedMirror empties a mirror that an earlier pull built as a copy -
// back when the package had a path or a filter - so the clone can take its
// place. Only the files that pull recorded are removed: anything else in
// the directory still makes the clone refuse it.
func clearCopiedMirror(remote Remote) error {
	mirror := remote.ResolvedLocalPath
	if _, err := os.Stat(mirror); os.IsNotExist(err) {
		return nil
	}
	if _, err := os.Stat(filepath.Join(mirror, ".git")); !os.IsNotExist(err) {
		return nil
	}
	if remote.ManifestPath == "" {
		return nil
	}

	recorded, err := ReadManifest(remote.ManifestPath)
	if err != nil {
		return err
	}
	for rel := range recorded {
		if err := os.Remove(filepath.Join(mirror, filepath.FromSlash(rel))); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("could not clear the mirror %s for a clone: %w", mirror, err)
		}
	}
	return removeEmptyDirs(mirror)
}

func (d *gitDriver) syncSubpathViaCache(remote Remote, ref string, auth *githttp.BasicAuth) error {
	cacheRepoDir, err := cacheRepoPath(remote.URL, ref)
	if err != nil {
		return err
	}

	changed, err := d.syncOrCloneRepo(cacheRepoDir, remote.URL, ref, auth)
	if err != nil {
		return err
	}

	sourcePath, err := resolveRepoSubpath(cacheRepoDir, remote.Path)
	if err != nil {
		return err
	}

	if info, err := os.Stat(sourcePath); err != nil {
		return fmt.Errorf("source path not found (%s): %w", sourcePath, err)
	} else if !info.IsDir() {
		return fmt.Errorf("remote.path must point to a directory, but got file: %s", remote.Path)
	}

	// Resolve LFS pointers within the requested subpath only, so we do not
	// download blobs from parts of the repository we are about to discard.
	if changed {
		if err := resolveLFS(d.logger, remote.URL, auth, sourcePath); err != nil {
			return fmt.Errorf("LFS resolution failed for %s: %w", sourcePath, err)
		}
	}

	if err := syncPathMirror(sourcePath, remote.ResolvedLocalPath); err != nil {
		return fmt.Errorf("mirror sync to %s failed: %w", remote.ResolvedLocalPath, err)
	}

	d.logger.Info().
		Str("url", remote.URL).
		Str("ref", ref).
		Str("source_path", sourcePath).
		Str("cache_dir", cacheRepoDir).
		Str("target", remote.ResolvedLocalPath).
		Msg("synced cached subpath")
	return nil
}

func cacheRepoPath(url, ref string) (string, error) {
	base := filepath.Join(os.TempDir(), "xtralink-cache", "git")
	if err := os.MkdirAll(base, 0o755); err != nil {
		return "", fmt.Errorf("could not create cache base directory: %w", err)
	}

	h := sha1.Sum([]byte(strings.TrimSpace(url) + "|" + strings.TrimSpace(ref)))
	key := hex.EncodeToString(h[:])

	return filepath.Join(base, key), nil
}

func resolveRepoSubpath(repoDir, remotePath string) (string, error) {
	cleanPath := filepath.Clean(strings.TrimSpace(remotePath))
	if cleanPath == "." || cleanPath == "" {
		return repoDir, nil
	}
	if filepath.IsAbs(cleanPath) {
		return "", fmt.Errorf("remote path must be relative: %s", remotePath)
	}

	joined := filepath.Join(repoDir, cleanPath)
	rel, err := filepath.Rel(repoDir, joined)
	if err != nil {
		return "", err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("remote path escapes repository root: %s", remotePath)
	}

	return joined, nil
}

// syncOrCloneRepo ensures repoDir holds an up-to-date checkout of ref. It
// reports whether the working tree was changed (freshly cloned or pulled), so
// callers can skip follow-up work such as LFS resolution when nothing moved.
func (d *gitDriver) syncOrCloneRepo(repoDir, url, ref string, auth *githttp.BasicAuth) (bool, error) {
	if _, err := os.Stat(filepath.Join(repoDir, ".git")); err != nil {
		if !os.IsNotExist(err) {
			return false, fmt.Errorf("cannot inspect %s: %w", repoDir, err)
		}
		d.logger.Debug().Str("repo_dir", repoDir).Str("url", url).Str("ref", ref).Msg("cloning repository")
		if err := os.MkdirAll(filepath.Dir(repoDir), 0o755); err != nil {
			return false, fmt.Errorf("could not create parent directory for %s: %w", repoDir, err)
		}
		if err := cloneWithRefFallback(url, repoDir, ref, auth); err != nil {
			return false, err
		}
		d.markRepoUpdated(repoDir)
		return true, nil
	}

	if d.wasRepoUpdated(repoDir) {
		return false, nil
	}

	repo, err := git.PlainOpen(repoDir)
	if err != nil {
		return false, fmt.Errorf("could not open local repository (%s): %w", repoDir, err)
	}

	if err := ensureOriginURL(repo, url); err != nil {
		return false, err
	}

	remoteHash, refName, err := resolveRemoteRefHash(url, ref, auth)
	if err != nil {
		return false, fmt.Errorf("could not resolve remote ref hash: %w", err)
	}

	localHash, err := resolveLocalRefHash(repo, refName)
	if err == nil && localHash == remoteHash {
		d.markRepoUpdated(repoDir)
		d.logger.Debug().Str("repo_dir", repoDir).Str("remote_hash", remoteHash.String()).Msg("pull skipped (unchanged)")
		return false, nil
	}

	if err := pullWithRefFallback(repo, ref, auth); err != nil {
		return false, fmt.Errorf("git pull failed in %s: %w", repoDir, err)
	}

	d.markRepoUpdated(repoDir)
	d.logger.Debug().Str("repo_dir", repoDir).Str("remote_hash", remoteHash.String()).Msg("pull successful")
	return true, nil
}

func (d *gitDriver) wasRepoUpdated(repoDir string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.updatedRepos[repoDir]
}

func (d *gitDriver) markRepoUpdated(repoDir string) {
	d.mu.Lock()
	d.updatedRepos[repoDir] = true
	d.mu.Unlock()
}

func resolveRemoteRefHash(url, ref string, auth *githttp.BasicAuth) (plumbing.Hash, plumbing.ReferenceName, error) {
	remote := git.NewRemote(memory.NewStorage(), &config.RemoteConfig{
		Name: "origin",
		URLs: []string{url},
	})

	refs, err := remote.List(&git.ListOptions{Auth: auth})
	if err != nil {
		return plumbing.ZeroHash, "", err
	}

	for _, candidate := range []plumbing.ReferenceName{
		plumbing.NewBranchReferenceName(ref),
		plumbing.NewTagReferenceName(ref),
	} {
		for _, r := range refs {
			if r.Name() == candidate {
				return r.Hash(), candidate, nil
			}
		}
	}

	return plumbing.ZeroHash, "", fmt.Errorf("ref %q not found as branch or tag", ref)
}

func resolveLocalRefHash(repo *git.Repository, refName plumbing.ReferenceName) (plumbing.Hash, error) {
	ref, err := repo.Reference(refName, true)
	if err != nil {
		return plumbing.ZeroHash, err
	}
	return ref.Hash(), nil
}

func ensureOriginURL(repo *git.Repository, url string) error {
	remote, err := repo.Remote("origin")
	if err != nil {
		return fmt.Errorf("origin remote missing: %w", err)
	}

	if len(remote.Config().URLs) == 0 {
		return fmt.Errorf("origin remote has no URLs")
	}

	current := strings.TrimSpace(remote.Config().URLs[0])
	expected := strings.TrimSpace(url)
	if current == expected {
		return nil
	}

	return fmt.Errorf("origin URL mismatch: expected %q, got %q", expected, current)
}

func pullWithRefFallback(repo *git.Repository, ref string, auth *githttp.BasicAuth) error {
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

func pullWithReference(repo *git.Repository, ref plumbing.ReferenceName, auth *githttp.BasicAuth) error {
	wt, err := repo.Worktree()
	if err != nil {
		return err
	}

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
	return err
}

func gitAuth(user, password string) *githttp.BasicAuth {
	if strings.TrimSpace(user) == "" && strings.TrimSpace(password) == "" {
		return nil
	}

	u := strings.TrimSpace(user)
	if u == "" {
		u = "git"
	}

	return &githttp.BasicAuth{
		Username: u,
		Password: strings.TrimSpace(password),
	}
}

func cloneWithRefFallback(url, repoDir, ref string, auth *githttp.BasicAuth) error {
	if err := os.MkdirAll(filepath.Dir(repoDir), 0o755); err != nil {
		return fmt.Errorf("could not create parent directory for clone target: %w", err)
	}

	if _, err := os.Stat(repoDir); err == nil {
		entries, readErr := os.ReadDir(repoDir)
		if readErr != nil {
			return fmt.Errorf("could not inspect clone target directory: %w", readErr)
		}
		if len(entries) > 0 {
			return fmt.Errorf("clone target directory is not empty: %s", repoDir)
		}
	}

	err := cloneWithReference(url, repoDir, plumbing.NewBranchReferenceName(ref), auth)
	if err == nil {
		return nil
	}

	errTag := cloneWithReference(url, repoDir, plumbing.NewTagReferenceName(ref), auth)
	if errTag == nil {
		return nil
	}

	return fmt.Errorf("git clone failed for ref %q as branch (%v) and tag (%v)", ref, err, errTag)
}

func cloneWithReference(url, repoDir string, ref plumbing.ReferenceName, auth *githttp.BasicAuth) error {
	_, err := git.PlainClone(repoDir, false, &git.CloneOptions{
		URL:           url,
		Depth:         1,
		SingleBranch:  true,
		ReferenceName: ref,
		Auth:          auth,
		Progress:      nil,
	})
	return err
}
