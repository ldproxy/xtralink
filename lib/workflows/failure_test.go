package workflows

import (
	"errors"
	"testing"

	"github.com/rs/zerolog"
)

var refusal = Failure{Status: 409, Detail: "angehalten"}

// failureRegistry registers "refuse", failing with refusal and counting
// its runs, and "fork", forking into two branches.
func failureRegistry(runs *int) *Registry {
	registry := NewRegistry()
	registry.Register(&funcAction{actionType: "refuse", run: func(ctx *StepContext) (StepResult, error) {
		*runs++
		return StepResult{}, refusal
	}})
	registry.Register(&funcAction{actionType: "fork", run: func(ctx *StepContext) (StepResult, error) {
		return one(map[string]any{"i": 1}, map[string]any{"i": 2}), nil
	}})
	registry.Register(&funcAction{actionType: "noop", run: func(ctx *StepContext) (StepResult, error) {
		return Success(), nil
	}})
	return registry
}

func TestFailure_IsFoundThroughTheEnginesWrapping(t *testing.T) {
	cases := map[string]Workflow{
		"step":   {Steps: []Step{{Id: "abbruch", Action: "refuse"}}},
		"branch": {Steps: []Step{{Id: "each", Action: "fork"}, {Id: "abbruch", Action: "refuse"}}},
		"handler": {
			Steps:    []Step{{Id: "main", Action: "noop"}},
			Handlers: &Handlers{Success: []Step{{Id: "abbruch", Action: "refuse"}}},
		},
	}
	for name, wf := range cases {
		var runs int
		err := Run(wf, failureRegistry(&runs), map[string]any{}, zerolog.Nop())

		var failure Failure
		if !errors.As(err, &failure) {
			t.Errorf("%s: err = %v, want a Failure in it", name, err)
			continue
		}
		if failure != refusal {
			t.Errorf("%s: failure = %+v, want %+v", name, failure, refusal)
		}
	}
}

func TestFailure_IsNotRetriedUnderTheWorkflowDefaults(t *testing.T) {
	var runs int
	wf := Workflow{
		Defaults: &Defaults{RetryPolicy: &RetryPolicy{Limit: 3}},
		Steps:    []Step{{Id: "abbruch", Action: "refuse"}},
	}
	if err := Run(wf, failureRegistry(&runs), map[string]any{}, zerolog.Nop()); err == nil {
		t.Fatal("expected the run to fail")
	}
	if runs != 1 {
		t.Errorf("ran %d times, want 1", runs)
	}
}
