package drivers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/storage/memory"
	"github.com/rhnvrm/simples3"
	"oras.land/oras-go/v2/errdef"
	"oras.land/oras-go/v2/registry/remote/auth"
	"oras.land/oras-go/v2/registry/remote/errcode"
)

// Check tells whether remote can be read with its credentials, without
// syncing anything.
func (f *Factory) Check(ctx context.Context, remote Remote) error {
	switch strings.ToUpper(strings.TrimSpace(remote.Type)) {
	case "GIT":
		return checkGit(ctx, remote)
	case "OCI":
		return checkOCI(ctx, remote)
	case "S3":
		return checkS3(remote)
	case "FS":
		return checkFS(remote)
	default:
		return fmt.Errorf("unsupported remote type: %s", remote.Type)
	}
}

// CheckPushTarget tells whether the OCI repository target can be reached
// and authenticated against for pushing. It asks for a token with push
// scope and looks up a tag; a repository that does not exist yet passes,
// since the first push creates it. It cannot prove that a push will be
// accepted: a token server may hand out a token with less than the scope
// asked for, and the registry only enforces that on the push itself.
func (f *Factory) CheckPushTarget(ctx context.Context, target Remote) error {
	repo, err := pushTargetRepository(target)
	if err != nil {
		return err
	}
	ctx = auth.WithScopes(ctx, auth.ScopeRepository(repo.Reference.Repository, auth.ActionPull, auth.ActionPush))

	_, err = repo.Resolve(ctx, "latest")
	if err == nil || errors.Is(err, errdef.ErrNotFound) || ociStatus(err) == http.StatusNotFound {
		return nil
	}
	return describeOCIError(err, target.URL)
}

// checkGit lists the remote's refs, like resolveRemoteRefHash, but bound to
// ctx so that an unreachable host gives up with the caller.
func checkGit(ctx context.Context, remote Remote) error {
	if strings.TrimSpace(remote.URL) == "" {
		return errors.New("git url is empty")
	}
	lister := git.NewRemote(memory.NewStorage(), &config.RemoteConfig{Name: "origin", URLs: []string{remote.URL}})
	refs, err := lister.ListContext(ctx, &git.ListOptions{Auth: gitAuth(remote.User, remote.Password)})
	switch {
	case errors.Is(err, transport.ErrAuthenticationRequired):
		return fmt.Errorf("authentication required for %s", remote.URL)
	case errors.Is(err, transport.ErrAuthorizationFailed):
		return fmt.Errorf("access denied to %s", remote.URL)
	case errors.Is(err, transport.ErrRepositoryNotFound):
		return fmt.Errorf("repository %s not found", remote.URL)
	case errors.Is(err, transport.ErrEmptyRemoteRepository):
		return fmt.Errorf("repository %s is empty", remote.URL)
	case err != nil:
		return fmt.Errorf("could not reach %s: %w", remote.URL, err)
	}

	ref := gitRef(remote)
	for _, r := range refs {
		if r.Name() == plumbing.NewBranchReferenceName(ref) || r.Name() == plumbing.NewTagReferenceName(ref) {
			return nil
		}
	}
	return fmt.Errorf("ref %q not found as branch or tag in %s", ref, remote.URL)
}

func checkOCI(ctx context.Context, remote Remote) error {
	repoRef, reference, err := parseOCIRepositoryAndReference(remote.URL, remote.Tag)
	if err != nil {
		return err
	}
	repo, err := remoteRepository(repoRef, remote.User, remote.Password)
	if err != nil {
		return err
	}
	_, err = repo.Resolve(ctx, reference)
	if errors.Is(err, errdef.ErrNotFound) || ociStatus(err) == http.StatusNotFound {
		return fmt.Errorf("tag %q not found in %s", reference, repoRef)
	}
	if err != nil {
		return describeOCIError(err, repoRef)
	}
	return nil
}

func ociStatus(err error) int {
	var response *errcode.ErrorResponse
	if errors.As(err, &response) {
		return response.StatusCode
	}
	return 0
}

func describeOCIError(err error, repository string) error {
	switch ociStatus(err) {
	case http.StatusUnauthorized:
		return fmt.Errorf("authentication failed for %s: %w", repository, err)
	case http.StatusForbidden:
		return fmt.Errorf("access denied to %s: %w", repository, err)
	case 0:
		return fmt.Errorf("could not reach %s: %w", repository, err)
	default:
		return fmt.Errorf("%s: %w", repository, err)
	}
}

// checkS3 lists at most one object: an empty prefix passes, since this
// checks access, not content.
func checkS3(remote Remote) error {
	client, bucket, key, err := (&s3Driver{}).resolveClient(remote)
	if err != nil {
		return err
	}
	if _, err := client.List(simples3.ListInput{Bucket: bucket, Prefix: key, MaxKeys: 1}); err != nil {
		return fmt.Errorf("s3 list failed for s3://%s/%s: %w", bucket, key, err)
	}
	return nil
}

func checkFS(remote Remote) error {
	entries, err := os.Open(remote.URL)
	if err != nil {
		return err
	}
	defer entries.Close()
	info, err := entries.Stat()
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", remote.URL)
	}
	if _, err := entries.Readdirnames(1); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("could not read %s: %w", remote.URL, err)
	}
	return nil
}
