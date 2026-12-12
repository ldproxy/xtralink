package workflows

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/rs/zerolog"
)

// branchingRegistry registers "emit", returning its params as outputs,
// "fork", returning one output set per entry of its "values" list, and
// "fail", failing with its "message" after returning its "partial" params
// as outputs. Each records the steps that ran by id.
func branchingRegistry(ran *[]string) *Registry {
	registry := NewRegistry()
	registry.Register(&funcAction{actionType: "emit", run: func(ctx *StepContext) (StepResult, error) {
		*ran = append(*ran, ctx.Params["name"].(string))
		return One(ctx.Params), nil
	}})
	registry.Register(&funcAction{actionType: "fork", run: func(ctx *StepContext) (StepResult, error) {
		var sets []map[string]any
		for _, value := range ctx.Params["values"].([]any) {
			sets = append(sets, map[string]any{"value": value})
		}
		return Many(sets), nil
	}})
	registry.Register(&funcAction{actionType: "fail", run: func(ctx *StepContext) (StepResult, error) {
		*ran = append(*ran, "fail")
		partial, _ := ctx.Params["partial"].(map[string]any)
		return One(partial), errors.New(ctx.Params["message"].(string))
	}})
	return registry
}

func emit(name string, params map[string]any) Step {
	merged := map[string]any{"name": name}
	for key, value := range params {
		merged[key] = value
	}
	return Step{Id: name, Action: "emit", Params: merged}
}

func runLeaf(t *testing.T, wf Workflow, registry *Registry) map[string]any {
	t.Helper()
	leaves, err := RunWithResults(wf, registry, map[string]any{"parameters": map[string]any{"go": false}}, zerolog.Nop())
	if err != nil {
		t.Fatalf("RunWithResults: %v", err)
	}
	if len(leaves) != 1 {
		t.Fatalf("got %d leaves, want 1", len(leaves))
	}
	return leaves[0]["outputs"].(map[string]any)
}

func TestBranching_SkippedStepContinuesWithReservedOutputsOnly(t *testing.T) {
	var ran []string
	skipped := emit("skipped", map[string]any{"bad": "${outputs.nowhere.value}"})
	skipped.If = "${parameters.go}"
	wf := Workflow{Steps: []Step{
		skipped,
		emit("after", map[string]any{"result": "${outputs.skipped._skipped ? 'skipped' : 'ran'}"}),
	}}

	outputs := runLeaf(t, wf, branchingRegistry(&ran))

	if got := strings.Join(ran, ","); got != "after" {
		t.Errorf("ran %q, want only \"after\" (a skipped step resolves nothing and runs nothing)", got)
	}
	want := map[string]any{"_ok": nil, "_skipped": true, "_error": nil}
	if !reflect.DeepEqual(outputs["skipped"], want) {
		t.Errorf("skipped outputs = %#v, want %#v", outputs["skipped"], want)
	}
	if got := outputs["after"].(map[string]any)["result"]; got != "skipped" {
		t.Errorf("after.result = %v, want skipped", got)
	}
}

func TestBranching_IfTrueAndNullAndLiteral(t *testing.T) {
	cases := []struct {
		condition any
		runs      bool
	}{
		{true, true},
		{false, false},
		{"${!parameters.go}", true},
		{"${outputs.missing.value}", false},
	}
	for _, c := range cases {
		var ran []string
		step := emit("step", nil)
		step.If = c.condition
		runLeaf(t, Workflow{Steps: []Step{step}}, branchingRegistry(&ran))
		if (len(ran) == 1) != c.runs {
			t.Errorf("if %#v: ran = %v, want runs=%v", c.condition, ran, c.runs)
		}
	}
}

func TestBranching_IfOfWrongTypeFailsNamingTheStep(t *testing.T) {
	var ran []string
	step := emit("picky", nil)
	step.If = "${parameters.text}"
	wf := Workflow{Steps: []Step{step}}

	err := Run(wf, branchingRegistry(&ran), map[string]any{"parameters": map[string]any{"text": "false"}}, zerolog.Nop())
	if err == nil || !strings.Contains(err.Error(), "id=picky") || !strings.Contains(err.Error(), "a condition must be") {
		t.Errorf("err = %v, want a condition error naming step picky", err)
	}
}

func TestBranching_SucceededStepGetsReservedOutputsOnEveryForkedSet(t *testing.T) {
	var ran []string
	wf := Workflow{Steps: []Step{
		{Id: "split", Action: "fork", Params: map[string]any{"values": []any{"a", "b"}}},
		emit("each", map[string]any{"ok": "${outputs.split._ok}", "value": "${outputs.split.value}"}),
	}}

	leaves, err := RunWithResults(wf, branchingRegistry(&ran), map[string]any{}, zerolog.Nop())
	if err != nil {
		t.Fatalf("RunWithResults: %v", err)
	}
	if len(leaves) != 2 {
		t.Fatalf("got %d leaves, want 2", len(leaves))
	}
	for _, leaf := range leaves {
		split := leaf["outputs"].(map[string]any)["split"].(map[string]any)
		if split["_ok"] != true || split["_skipped"] != false || split["_error"] != nil {
			t.Errorf("split outputs = %#v, want _ok/_skipped/_error = true/false/nil", split)
		}
		if leaf["outputs"].(map[string]any)["each"].(map[string]any)["ok"] != true {
			t.Errorf("each saw split._ok = %v, want true", leaf["outputs"].(map[string]any)["each"])
		}
	}
}

func TestBranching_ContinueOnErrorTurnsFailureIntoOutputs(t *testing.T) {
	var ran []string
	failing := Step{Id: "try", Action: "fail", ContinueOnError: true, Params: map[string]any{
		"message": "nope",
		"partial": map[string]any{"line": "written before failing"},
	}}
	wf := Workflow{Steps: []Step{failing, emit("after", nil)}}

	outputs := runLeaf(t, wf, branchingRegistry(&ran))

	want := map[string]any{"line": "written before failing", "_ok": false, "_skipped": false, "_error": "nope"}
	if !reflect.DeepEqual(outputs["try"], want) {
		t.Errorf("try outputs = %#v, want %#v", outputs["try"], want)
	}
	if got := strings.Join(ran, ","); got != "fail,after" {
		t.Errorf("ran %q, want \"fail,after\"", got)
	}
}

func TestBranching_ContinueOnErrorAppliesAfterAllRetries(t *testing.T) {
	var ran []string
	failing := Step{Id: "try", Action: "fail", ContinueOnError: "${true}",
		RetryPolicy: &RetryPolicy{Limit: 2},
		Params:      map[string]any{"message": "nope"}}
	wf := Workflow{Steps: []Step{failing, emit("after", nil)}}

	outputs := runLeaf(t, wf, branchingRegistry(&ran))

	if got := strings.Join(ran, ","); got != "fail,fail,fail,after" {
		t.Errorf("ran %q, want three attempts, then after", got)
	}
	if got := outputs["try"].(map[string]any)["_error"]; got != "after 3 attempts: nope" {
		t.Errorf("try._error = %v", got)
	}
}

func TestBranching_WithoutContinueOnErrorFailureFailsTheRun(t *testing.T) {
	var ran []string
	wf := Workflow{Steps: []Step{
		{Id: "try", Action: "fail", Params: map[string]any{"message": "nope", "partial": map[string]any{"x": "y"}}},
		emit("after", nil),
	}}

	err := Run(wf, branchingRegistry(&ran), map[string]any{}, zerolog.Nop())
	if err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("err = %v, want the action's error", err)
	}
	if got := strings.Join(ran, ","); got != "fail" {
		t.Errorf("ran %q, want only \"fail\"", got)
	}
}

func TestBranching_ResolutionErrorIsNotCaughtByContinueOnError(t *testing.T) {
	var ran []string
	step := emit("typo", map[string]any{"value": "${outputs.nowhere.value}"})
	step.ContinueOnError = true
	wf := Workflow{Steps: []Step{step, emit("after", nil)}}

	err := Run(wf, branchingRegistry(&ran), map[string]any{}, zerolog.Nop())
	if err == nil || !strings.Contains(err.Error(), "resolving params") {
		t.Fatalf("err = %v, want a parameter resolution error", err)
	}
	if len(ran) != 0 {
		t.Errorf("ran %v, want nothing", ran)
	}
}

func TestBranching_ActionReturningReservedOutputIsRejected(t *testing.T) {
	var ran []string
	step := emit("spoof", map[string]any{"_ok": true})
	step.ContinueOnError = true
	wf := Workflow{Steps: []Step{step, emit("after", nil)}}

	err := Run(wf, branchingRegistry(&ran), map[string]any{}, zerolog.Nop())
	if err == nil || !strings.Contains(err.Error(), `"_ok"`) {
		t.Fatalf("err = %v, want a reserved-name error", err)
	}
	if strings.Contains(strings.Join(ran, ","), "after") {
		t.Errorf("ran %v, want the run to stop at spoof", ran)
	}
}

func TestBranching_IfAndContinueOnErrorInHandlers(t *testing.T) {
	var ran []string
	skipped := emit("skipped", nil)
	skipped.If = false
	wf := Workflow{
		Steps: []Step{emit("main", nil)},
		Handlers: &Handlers{Always: []Step{
			skipped,
			{Id: "try", Action: "fail", ContinueOnError: true, Params: map[string]any{"message": "nope"}},
			emit("report", map[string]any{
				"skipped": "${outputs.skipped._skipped}",
				"failed":  "${outputs.try._ok ? 'no' : 'yes'}",
			}),
		}},
	}

	var report map[string]any
	registry := branchingRegistry(&ran)
	registry.Register(&funcAction{actionType: "emit", run: func(ctx *StepContext) (StepResult, error) {
		ran = append(ran, ctx.Params["name"].(string))
		if ctx.Params["name"] == "report" {
			report = ctx.Params
		}
		return One(map[string]any{}), nil
	}})

	if err := Run(wf, registry, map[string]any{}, zerolog.Nop()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := strings.Join(ran, ","); got != "main,fail,report" {
		t.Errorf("ran %q, want \"main,fail,report\"", got)
	}
	if report["skipped"] != true || report["failed"] != "yes" {
		t.Errorf("report = %#v, want skipped=true failed=yes", report)
	}
}
