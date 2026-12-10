package drivers

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"syscall"
	"time"

	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/go-git/go-git/v5/storage/filesystem/dotgit"
	"github.com/rs/zerolog"
)

// gitRetryDelays are the waits before the second and third attempt of a git
// operation that failed on the network.
var gitRetryDelays = []time.Duration{2 * time.Second, 5 * time.Second}

func withGitRetries(logger zerolog.Logger, what string, operation func() error) error {
	err := operation()
	for attempt, delay := range gitRetryDelays {
		if err == nil || !isTransientGitError(err) {
			return err
		}
		logger.Warn().Err(err).Int("attempt", attempt+2).Dur("delay", delay).Msg(what + " was interrupted, retrying")
		time.Sleep(delay)
		err = operation()
	}
	if err != nil && isTransientGitError(err) {
		return fmt.Errorf("%s was interrupted %d times, the server or the network may be unstable: %w", what, len(gitRetryDelays)+1, err)
	}
	return err
}

// isTransientGitError reports whether err looks like a cut-off transfer
// rather than a problem a retry cannot fix. go-git reports a response that
// ends before its packfile as dotgit.ErrPackfileNotFound.
func isTransientGitError(err error) bool {
	var netErr net.Error
	var httpErr *githttp.Err
	return errors.Is(err, dotgit.ErrPackfileNotFound) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.As(err, &netErr) ||
		(errors.As(err, &httpErr) && httpErr.Response != nil && httpErr.Response.StatusCode >= http.StatusInternalServerError)
}
