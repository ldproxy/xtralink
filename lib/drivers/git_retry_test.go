package drivers

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5/storage/filesystem/dotgit"
	"github.com/rs/zerolog"
)

func withoutRetryDelays(t *testing.T) {
	saved := gitRetryDelays
	gitRetryDelays = []time.Duration{0, 0}
	t.Cleanup(func() { gitRetryDelays = saved })
}

func TestGitRetries_CutOffTransferIsRetried(t *testing.T) {
	withoutRetryDelays(t)
	attempts := 0
	err := withGitRetries(zerolog.Nop(), "git clone", func() error {
		attempts++
		if attempts < 3 {
			return fmt.Errorf("fetch: %w", dotgit.ErrPackfileNotFound)
		}
		return nil
	})
	if err != nil || attempts != 3 {
		t.Errorf("err = %v after %d attempts, want success on the third", err, attempts)
	}
}

func TestGitRetries_GivesUpAfterThreeAttempts(t *testing.T) {
	withoutRetryDelays(t)
	attempts := 0
	err := withGitRetries(zerolog.Nop(), "git clone", func() error {
		attempts++
		return dotgit.ErrPackfileNotFound
	})
	if attempts != 3 || !errors.Is(err, dotgit.ErrPackfileNotFound) || !strings.Contains(err.Error(), "interrupted 3 times") {
		t.Errorf("err = %v after %d attempts, want the cause after 3", err, attempts)
	}
}

func TestGitRetries_OtherErrorsAreNotRetried(t *testing.T) {
	withoutRetryDelays(t)
	attempts := 0
	err := withGitRetries(zerolog.Nop(), "git clone", func() error {
		attempts++
		return errors.New("authentication required")
	})
	if attempts != 1 || err == nil {
		t.Errorf("err = %v after %d attempts, want one attempt", err, attempts)
	}
}
