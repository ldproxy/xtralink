package actions

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/ldproxy/xtralink/lib/workflows"
)

// CmdExecAction implements "cmd:exec": runs an arbitrary command. The
// resolved "cmd" string (template placeholders like ${parameters...}/
// ${outputs...} are already substituted by the engine before Run is called)
// is tokenized by tokenizeCmd and executed directly via exec.Command -
// deliberately NOT via a shell (e.g. "sh -c"). A workflow author's cmd:
// template is trusted, but an interpolated value coming from a caller (a
// --input param) is not: passing the resolved string to a real shell would
// let shell metacharacters in that value (e.g. ";", "|") break out of their
// intended argument position and inject additional commands. Executing the
// tokenized argv directly closes that off entirely.
//
// The command's output is logged line by line at debug level as it arrives
// (s. logWriter) and is deliberately not exposed as a step output - a
// command that wants to report something writes name=value lines to the
// file named by $XTRALINK_OUTPUTS instead (s. readOutputsFile), so what it
// prints for people can change without breaking a workflow. On failure the
// tail of that output goes into the error.
type CmdExecAction struct{}

func (a *CmdExecAction) Type() string { return "cmd:exec" }

func (a *CmdExecAction) Run(ctx *workflows.StepContext) (workflows.StepResult, error) {
	cmdStr, ok := ctx.Params["cmd"].(string)
	if !ok || strings.TrimSpace(cmdStr) == "" {
		return workflows.StepResult{}, fmt.Errorf(`cmd:exec: "cmd" parameter is required`)
	}

	argv, err := tokenizeCmd(cmdStr)
	if err != nil {
		return workflows.StepResult{}, fmt.Errorf("cmd:exec: %w", err)
	}
	if len(argv) == 0 {
		return workflows.StepResult{}, fmt.Errorf("cmd:exec: %q resolved to an empty command", cmdStr)
	}

	outputsFile, err := os.CreateTemp("", "xtralink-outputs-*")
	if err != nil {
		return workflows.StepResult{}, fmt.Errorf("cmd:exec: creating the outputs file: %w", err)
	}
	outputsFile.Close()
	defer os.Remove(outputsFile.Name())

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), "XTRALINK_OUTPUTS="+outputsFile.Name())
	tail := newTailBuffer(maxTailBytes)
	stdout := newLogWriter(ctx.Logger, "stdout", tail)
	stderr := newLogWriter(ctx.Logger, "stderr", tail)
	cmd.Stdout, cmd.Stderr = stdout, stderr

	ctx.Logger.Debug().Strs("argv", argv).Msg("executing command")
	started := time.Now()
	err = cmd.Run()
	elapsed := time.Since(started)
	stdout.Flush()
	stderr.Flush()

	// Outputs are read even when the command failed: under continue_on_error
	// the engine keeps them next to the failure, and what a command managed
	// to report before failing is often what decides what happens next.
	outputs, outputsErr := readOutputsFile(outputsFile.Name())
	if outputsErr != nil {
		outputsErr = fmt.Errorf("cmd:exec: $XTRALINK_OUTPUTS: %w", outputsErr)
	}

	if err != nil {
		commandErr := fmt.Errorf("cmd:exec: command %q failed after %s: %w\nlast output:\n%s",
			cmdStr, elapsed.Round(time.Millisecond), err, tail.String())
		if outputsErr != nil {
			return workflows.StepResult{}, errors.Join(commandErr, outputsErr)
		}
		return workflows.One(outputs), commandErr
	}
	if outputsErr != nil {
		return workflows.StepResult{}, outputsErr
	}

	ctx.Logger.Debug().Dur("duration", elapsed).Msg("command finished")
	return workflows.One(outputs), nil
}

var outputName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)

// readOutputsFile reads the name=value lines a command wrote to
// $XTRALINK_OUTPUTS. A value is everything after the first "=", kept as the
// string it is; a name written twice keeps its last value, so a command can
// overwrite an output by appending. Empty lines are skipped, anything else
// that is not name=value is an error - a command whose report is silently
// half-read is worse than one that fails.
func readOutputsFile(path string) (map[string]any, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	outputs := map[string]any{}
	for i, line := range strings.Split(string(content), "\n") {
		if line == "" {
			continue
		}
		name, value, found := strings.Cut(line, "=")
		switch {
		case !found:
			return nil, fmt.Errorf("line %d: expected name=value, got %q", i+1, line)
		case workflows.IsReservedOutput(name):
			return nil, fmt.Errorf("line %d: output names starting with \"_\" are reserved, got %q", i+1, name)
		case !outputName.MatchString(name):
			return nil, fmt.Errorf("line %d: %q is not a valid output name (letters, digits and \"_\", starting with a letter)", i+1, name)
		}
		outputs[name] = value
	}
	return outputs, nil
}

// tokenizeCmd splits cmd into argv the way a shell's word-splitting would,
// honoring single/double quotes and backslash-escapes so that a quoted
// argument containing spaces stays one token - but WITHOUT interpreting any
// other shell syntax (no $VAR expansion, no ;/|/&, no globbing). That
// restriction is the whole point: it's the safety property "no shell" is
// meant to buy.
func tokenizeCmd(cmd string) ([]string, error) {
	var tokens []string
	var cur strings.Builder
	inToken := false
	var quote rune

	runes := []rune(cmd)
	for i := 0; i < len(runes); i++ {
		c := runes[i]
		switch {
		case quote != 0:
			switch {
			case c == quote:
				quote = 0
			case c == '\\' && quote == '"' && i+1 < len(runes) && (runes[i+1] == '"' || runes[i+1] == '\\'):
				cur.WriteRune(runes[i+1])
				i++
			default:
				cur.WriteRune(c)
			}
			inToken = true
		case c == '\'' || c == '"':
			quote = c
			inToken = true
		case c == '\\' && i+1 < len(runes):
			cur.WriteRune(runes[i+1])
			i++
			inToken = true
		case unicode.IsSpace(c):
			if inToken {
				tokens = append(tokens, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteRune(c)
			inToken = true
		}
	}

	if quote != 0 {
		return nil, fmt.Errorf("unterminated quote in command %q", cmd)
	}
	if inToken {
		tokens = append(tokens, cur.String())
	}
	return tokens, nil
}
