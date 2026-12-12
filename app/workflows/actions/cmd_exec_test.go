package actions

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"github.com/ldproxy/xtralink/lib/workflows"
)

func TestTokenizeCmd(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  []string
	}{
		{"simple", "cp a b", []string{"cp", "a", "b"}},
		{"double-quoted spaces", `cp "a b" c`, []string{"cp", "a b", "c"}},
		{"single-quoted spaces", `cp 'a b' c`, []string{"cp", "a b", "c"}},
		{"backslash-escaped space", `cp a\ b c`, []string{"cp", "a b", "c"}},
		{"escaped quote inside double quotes", `echo "say \"hi\""`, []string{"echo", `say "hi"`}},
		{"empty", "", nil},
		{"whitespace only", "   ", nil},
		{"shell metacharacters stay literal (no space)", "echo a;b|c", []string{"echo", "a;b|c"}},
		{"shell metacharacters as separate literal token", "echo a ; b", []string{"echo", "a", ";", "b"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := tokenizeCmd(c.input)
			if err != nil {
				t.Fatalf("tokenizeCmd(%q): %v", c.input, err)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("tokenizeCmd(%q) = %#v, want %#v", c.input, got, c.want)
			}
		})
	}
}

func TestTokenizeCmd_UnterminatedQuoteIsError(t *testing.T) {
	if _, err := tokenizeCmd(`echo "unterminated`); err == nil {
		t.Fatal("expected an error for an unterminated quote")
	}
}

func TestCmdExecAction_RunsCommand(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.txt")
	dst := filepath.Join(dir, "dst.txt")
	writeFile(t, src, "hello")

	action := &CmdExecAction{}
	result, err := action.Run(&workflows.StepContext{Params: map[string]any{"cmd": "cp " + src + " " + dst}})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(result.Outputs) != 1 {
		t.Fatalf("expected exactly 1 output set, got %+v", result.Outputs)
	}
	assertFileContent(t, dst, "hello")
}

func TestCmdExecAction_QuotedArgumentWithSpaceStaysOneArg(t *testing.T) {
	dir := t.TempDir()
	srcDir := filepath.Join(dir, "src dir")
	writeFile(t, filepath.Join(srcDir, "a.txt"), "a")
	dst := filepath.Join(dir, "dst.txt")

	action := &CmdExecAction{}
	if _, err := action.Run(&workflows.StepContext{Params: map[string]any{
		"cmd": `cp "` + filepath.Join(srcDir, "a.txt") + `" ` + dst,
	}}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	assertFileContent(t, dst, "a")
}

func TestCmdExecAction_MissingCmdParamIsError(t *testing.T) {
	action := &CmdExecAction{}
	if _, err := action.Run(&workflows.StepContext{Params: map[string]any{}}); err == nil {
		t.Fatal("expected an error for a missing cmd parameter")
	}
}

func TestCmdExecAction_CommandFailureReturnsError(t *testing.T) {
	action := &CmdExecAction{}
	_, err := action.Run(&workflows.StepContext{Params: map[string]any{"cmd": "false"}})
	if err == nil {
		t.Fatal("expected an error for a failing command")
	}
	if !strings.Contains(err.Error(), "cmd:exec") {
		t.Errorf("error %q should mention cmd:exec", err.Error())
	}
}

func TestCmdExecAction_UnknownBinaryIsError(t *testing.T) {
	action := &CmdExecAction{}
	if _, err := action.Run(&workflows.StepContext{Params: map[string]any{"cmd": "definitely-not-a-real-binary-xyz"}}); err == nil {
		t.Fatal("expected an error for an unresolvable binary")
	}
}

func TestCmdExecAction_LogsCommandOutputAtDebug(t *testing.T) {
	var buf bytes.Buffer
	action := &CmdExecAction{}

	if _, err := action.Run(&workflows.StepContext{
		Params: map[string]any{"cmd": `sh -c "echo to-stdout; echo to-stderr 1>&2"`},
		Logger: captureLogger(&buf),
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	logged := buf.String()
	if !strings.Contains(logged, `"stream":"stdout","message":"to-stdout"`) {
		t.Errorf("stdout line missing from log:\n%s", logged)
	}
	if !strings.Contains(logged, `"stream":"stderr","message":"to-stderr"`) {
		t.Errorf("stderr line missing from log:\n%s", logged)
	}
	if !strings.Contains(logged, "command finished") {
		t.Errorf("completion line missing from log:\n%s", logged)
	}
}

func TestCmdExecAction_LogsNothingBelowDebug(t *testing.T) {
	var buf bytes.Buffer
	action := &CmdExecAction{}

	if _, err := action.Run(&workflows.StepContext{
		Params: map[string]any{"cmd": `sh -c "echo chatty"`},
		Logger: zerolog.New(&buf).Level(zerolog.InfoLevel),
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if buf.Len() != 0 {
		t.Errorf("expected no output at info level, got:\n%s", buf.String())
	}
}

func TestCmdExecAction_FailureErrorCarriesABoundedOutputTail(t *testing.T) {
	action := &CmdExecAction{}

	// Far more output than maxTailBytes, ending in a marker the tail must keep.
	_, err := action.Run(&workflows.StepContext{Params: map[string]any{
		"cmd": `sh -c "for i in $(seq 2000); do echo chatty-failure-output; done; echo LAST-LINE; exit 3"`,
	}})
	if err == nil {
		t.Fatal("expected an error for a failing command")
	}

	message := err.Error()
	if !strings.Contains(message, "LAST-LINE") {
		t.Errorf("error should keep the end of the output, got:\n%s", message)
	}
	if len(message) > 2*maxTailBytes {
		t.Errorf("error is %d bytes, expected it bounded near maxTailBytes (%d)", len(message), maxTailBytes)
	}
}

// runWritingOutputs runs a shell script through cmd:exec. The script is
// passed as one argument; cmd:exec itself never runs a shell.
func runWritingOutputs(t *testing.T, script string) (workflows.StepResult, error) {
	t.Helper()
	quoted := strings.ReplaceAll(script, `'`, `'\''`)
	return (&CmdExecAction{}).Run(&workflows.StepContext{Params: map[string]any{"cmd": `sh -c '` + quoted + `'`}})
}

func TestCmdExecAction_ReadsOutputsFile(t *testing.T) {
	t.Setenv("XL_TEST_INHERITED", "from-parent")

	result, err := runWritingOutputs(t, `
		echo "version=1.2.0" >> "$XTRALINK_OUTPUTS"
		echo "" >> "$XTRALINK_OUTPUTS"
		echo "url=https://example.com/?a=b c " >> "$XTRALINK_OUTPUTS"
		echo "inherited=$XL_TEST_INHERITED" >> "$XTRALINK_OUTPUTS"
		echo "file=$XTRALINK_OUTPUTS" >> "$XTRALINK_OUTPUTS"
		echo "version=1.3.0" >> "$XTRALINK_OUTPUTS"
		printf "last=no newline" >> "$XTRALINK_OUTPUTS"`)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	outputs := result.Outputs[0]
	for name, want := range map[string]string{
		"version":   "1.3.0",
		"url":       "https://example.com/?a=b c ",
		"inherited": "from-parent",
		"last":      "no newline",
	} {
		if outputs[name] != want {
			t.Errorf("%s = %#v, want %#v", name, outputs[name], want)
		}
	}
	file, _ := outputs["file"].(string)
	if file == "" {
		t.Fatal("XTRALINK_OUTPUTS was not set")
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Errorf("outputs file %s still exists after the run (err = %v)", file, err)
	}
}

func TestCmdExecAction_EachAttemptGetsAnEmptyOutputsFile(t *testing.T) {
	for range 2 {
		result, err := runWritingOutputs(t, `test -s "$XTRALINK_OUTPUTS" && exit 1; echo "n=1" >> "$XTRALINK_OUTPUTS"`)
		if err != nil {
			t.Fatalf("Run: %v (the outputs file was not empty)", err)
		}
		if result.Outputs[0]["n"] != "1" {
			t.Errorf("outputs = %#v", result.Outputs[0])
		}
	}
}

func TestCmdExecAction_RejectsMalformedOutputLines(t *testing.T) {
	cases := map[string]string{
		"no equals":   "line 2: expected name=value",
		"_ok=true":    `line 2: output names starting with "_" are reserved`,
		"1st=x":       `line 2: "1st" is not a valid output name`,
		"has-dash=x":  `line 2: "has-dash" is not a valid output name`,
		"=empty name": `line 2: "" is not a valid output name`,
		" padded=x":   `line 2: " padded" is not a valid output name`,
	}
	for line, want := range cases {
		_, err := runWritingOutputs(t, `printf "fine=1\n%s\n" "`+line+`" >> "$XTRALINK_OUTPUTS"`)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want it to contain %q", line, err, want)
		}
	}
}

func TestCmdExecAction_ReturnsOutputsAlongsideFailure(t *testing.T) {
	result, err := runWritingOutputs(t, `echo "reached=step 2" >> "$XTRALINK_OUTPUTS"; exit 3`)
	if err == nil {
		t.Fatal("expected the command to fail")
	}
	if len(result.Outputs) != 1 || result.Outputs[0]["reached"] != "step 2" {
		t.Errorf("outputs = %#v, want reached=step 2 alongside the error", result.Outputs)
	}
}

func TestCmdExecAction_OutputsOnFailureReachTheBranchUnderContinueOnError(t *testing.T) {
	registry := workflows.NewRegistry()
	registry.Register(&CmdExecAction{})
	registry.Register(&OutputsSetAction{})
	wf := workflows.Workflow{Steps: []workflows.Step{
		{Id: "try", Action: "cmd:exec", ContinueOnError: true, Params: map[string]any{
			"cmd": `sh -c 'echo "reached=2" >> "$XTRALINK_OUTPUTS"; exit 3'`,
		}},
		{Id: "result", Action: "outputs:set", Params: map[string]any{
			"reached": "${outputs.try.reached}",
			"ok":      "${outputs.try._ok}",
		}},
	}}

	leaves, err := workflows.RunWithResults(wf, registry, map[string]any{}, zerolog.Nop())
	if err != nil {
		t.Fatalf("RunWithResults: %v", err)
	}
	result := leaves[0]["outputs"].(map[string]any)["result"].(map[string]any)
	if result["reached"] != "2" || result["ok"] != false {
		t.Errorf("result = %#v, want reached=2 ok=false", result)
	}
}
