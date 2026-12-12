// Package workflows implements the generic Workflow/Step execution engine:
// a workflow is a named sequence of Steps, each running a registered
// Action. The engine knows nothing about packages or jobs - concrete
// Actions live in app/workflows/actions.
package workflows

import (
	"encoding/json"
	"fmt"

	"gopkg.in/yaml.v3"
)

// Workflow is a named sequence of Steps, as configured under the
// .xtralink.yml "workflows:" key.
//
// The json tags here and on the types below exist for `flow get`, which
// prints a configured Workflow back out; they deliberately repeat the yaml
// names, so what it prints reads like the file it came from.
type Workflow struct {
	Id string `yaml:"id" json:"id"`
	// Description says what the workflow is for, in one line, for `flow
	// list` and `flow get`. Nothing reads it at runtime.
	Description string      `yaml:"description,omitempty" json:"description,omitempty"`
	Parameters  []Parameter `yaml:"parameters,omitempty" json:"parameters,omitempty"`
	Defaults    *Defaults   `yaml:"defaults,omitempty" json:"defaults,omitempty"`
	Steps       []Step      `yaml:"steps" json:"steps"`
	Handlers    *Handlers   `yaml:"handlers,omitempty" json:"handlers,omitempty"`
}

// Handlers are steps run once the Workflow's own Steps are done, chosen by
// how that went: Failure if any step failed, Success if none did, and
// Always either way, after whichever of the two applied.
//
// They are ordinary Steps - same actions, same retry_policy, the same
// workflow Defaults - resolved against params and packages plus an ${error}
// namespace (s. ErrorVars). What they deliberately do not see is
// ${outputs}: after a forking step there is no single outputs tree to show
// them, and inventing one would be worse than not offering it.
type Handlers struct {
	Failure []Step `yaml:"failure,omitempty" json:"failure,omitempty"`
	Success []Step `yaml:"success,omitempty" json:"success,omitempty"`
	Always  []Step `yaml:"always,omitempty" json:"always,omitempty"`
}

// Param declares one runtime input a Workflow expects, read from Steps via
// ${parameters.<name>} (s. ResolveParameters in params.go). Deliberately just these
// four fields - no enum/minimum-style value validation.
type Parameter struct {
	Name string `yaml:"name" json:"name"`
	// Type is "string" (the default if omitted) or "int"/"bool" for basic
	// coercion of CLI-provided overrides (s. ResolveParameters).
	Type     string `yaml:"type,omitempty" json:"type,omitempty"`
	Default  any    `yaml:"default,omitempty" json:"default,omitempty"`
	Required bool   `yaml:"required,omitempty" json:"required,omitempty"`
}

// Defaults holds workflow-wide fallbacks applied to every Step that doesn't
// declare its own value (currently only RetryPolicy).
type Defaults struct {
	RetryPolicy *RetryPolicy `yaml:"retry_policy,omitempty" json:"retry_policy,omitempty"`
}

// Step is a single entry in Workflow.Steps: an Action type plus its
// parameters. Action-specific parameters are deliberately not modeled as
// fixed struct fields (Params would have to grow for every new Action type)
// - they land in Params instead, and each Action interprets its own keys.
type Step struct {
	Id     string `yaml:"id,omitempty" json:"id,omitempty"`
	Action string `yaml:"action" json:"action"`
	// If decides whether the step runs at all: true, false, or a single
	// ${...} placeholder resolving to either or to null, which skips it
	// like false (s. ResolveCondition). A skipped step still continues its
	// branch, with only the reserved outputs (s. ReservedOutputs).
	If any `yaml:"if,omitempty" json:"if,omitempty"`
	// ContinueOnError, if it resolves to true like If does, turns the
	// action failing - after every retry - into reserved outputs
	// describing the failure, and the branch continues.
	ContinueOnError any            `yaml:"continue_on_error,omitempty" json:"continue_on_error,omitempty"`
	RetryPolicy     *RetryPolicy   `yaml:"retry_policy,omitempty" json:"retry_policy,omitempty"`
	Params          map[string]any `yaml:",inline" json:"-"`
}

// MarshalJSON writes a Step with its action parameters inline, the way they
// are written in the configuration file - the alternative, a nested
// "Params" object, would print a shape no one could paste back into
// .xtralink.yml.
func (s Step) MarshalJSON() ([]byte, error) {
	out := make(map[string]any, len(s.Params)+5)
	for key, value := range s.Params {
		out[key] = value
	}
	if s.Id != "" {
		out["id"] = s.Id
	}
	out["action"] = s.Action
	if s.If != nil {
		out["if"] = s.If
	}
	if s.ContinueOnError != nil {
		out["continue_on_error"] = s.ContinueOnError
	}
	if s.RetryPolicy != nil {
		out["retry_policy"] = s.RetryPolicy
	}
	return json.Marshal(out)
}

// EffectiveId returns Step.Id, or the given zero-based index as a string if
// Id was left empty.
func (s Step) EffectiveId(index int) string {
	if s.Id != "" {
		return s.Id
	}
	return fmt.Sprintf("%d", index)
}

// RetryPolicy configures how many times, and with what delay, a failing Step
// is retried before its branch is given up on. Modeled after Dagu's
// step-level retry_policy (https://docs.dagu.sh/writing-workflows/durable-execution#step-retry-policy),
// minus the exit_code filter: Actions are native Go functions that return
// error, not shell commands with an OS exit code to filter on.
type RetryPolicy struct {
	// Limit is the maximum number of retries after the first failure (not
	// the total number of attempts).
	Limit int `yaml:"limit" json:"limit"`
	// IntervalSec is the base delay between attempts, in seconds.
	IntervalSec float64 `yaml:"interval_sec" json:"interval_sec"`
	// Backoff multiplies IntervalSec by Backoff^attempt for each subsequent
	// retry; 0 (the default) means a fixed interval.
	Backoff Backoff `yaml:"backoff,omitempty" json:"backoff,omitempty"`
	// MaxIntervalSec caps the computed delay, if > 0.
	MaxIntervalSec float64 `yaml:"max_interval_sec,omitempty" json:"max_interval_sec,omitempty"`
}

// Backoff is a float64 that also accepts YAML bool literals (true == 2.0,
// false == 0), matching Dagu's retry_policy.backoff convenience syntax.
type Backoff float64

func (b *Backoff) UnmarshalYAML(node *yaml.Node) error {
	var raw any
	if err := node.Decode(&raw); err != nil {
		return err
	}
	switch v := raw.(type) {
	case bool:
		if v {
			*b = 2.0
		} else {
			*b = 0
		}
	case int:
		*b = Backoff(v)
	case float64:
		*b = Backoff(v)
	default:
		return fmt.Errorf("backoff: expected a bool or a number, got %T", v)
	}
	return nil
}

// StepResult is what an Action.Run call returns: 0, 1 or N output sets.
// The engine runs every Step following this one once per output set (Fork) -
// 0 means the branch ends here successfully (no error, nothing further
// runs), 1 is the ordinary linear case, N fans out into N independent
// continuations.
type StepResult struct {
	Outputs []map[string]any
}

// Success is the common case for an Action that succeeded but has nothing
// meaningful to report (e.g. job:push, pkg:mv_file): a single, empty output
// set, so the branch continues exactly once. Analogous to Success() in
// lib/jobs/processor.go.
func Success() StepResult {
	return StepResult{Outputs: []map[string]any{{}}}
}

// Halt is a successful result that ends this branch here - the remaining
// Steps do not run, and this is not an error (e.g. pkg:find_any/find_each
// matching nothing).
func Halt() StepResult {
	return StepResult{}
}

// One returns a StepResult carrying a single output set.
func One(output map[string]any) StepResult {
	return StepResult{Outputs: []map[string]any{output}}
}

// Many returns a StepResult carrying N output sets - the remaining Steps
// fork, running once per entry (s. Halt/Success doc comments above for the
// full 0/1/N rationale).
func Many(outputs []map[string]any) StepResult {
	return StepResult{Outputs: outputs}
}
