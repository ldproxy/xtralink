package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

// reportStatus prints statuses, as JSON or as printLines writes them, and
// returns the outcome of a status command: a plain error (exit code 1) when
// something could not be checked, exit code 2 when acting would change
// something, nil when everything is up to date.
func reportStatus(out io.Writer, asJSON bool, statuses any, printLines func(io.Writer), failed []string, actionNeeded bool) error {
	if out == nil {
		out = os.Stdout
	}
	if asJSON {
		raw, err := json.MarshalIndent(statuses, "", "  ")
		if err != nil {
			return fmt.Errorf("could not encode status as json: %w", err)
		}
		fmt.Fprintln(out, string(raw))
	} else {
		printLines(out)
	}

	if len(failed) > 0 {
		return fmt.Errorf("could not check %s", strings.Join(failed, "; "))
	}
	if actionNeeded {
		return ExitStatus(2)
	}
	return nil
}

// ExitStatus ends the command with that exit code and prints nothing: the
// outcome is the result, not an error.
type ExitStatus int

func (e ExitStatus) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

func (e ExitStatus) ExitCode() int { return int(e) }
