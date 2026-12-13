package workflows

import (
	"testing"

	"github.com/rs/zerolog"
)

func TestRun_EnvResolvesTheProcessEnvironment(t *testing.T) {
	t.Setenv("XTRALINK_TEST_TARGET", "/srv/app")
	var seen []any

	registry := NewRegistry()
	registry.Register(&funcAction{actionType: "use", run: func(ctx *StepContext) (StepResult, error) {
		seen = append(seen, ctx.Params["value"])
		return one(map[string]any{}), nil
	}})

	wf := Workflow{
		Id: "wf",
		Steps: []Step{
			{Action: "use", Params: map[string]any{"value": "${env.XTRALINK_TEST_TARGET}/bin"}},
			{Action: "use", Params: map[string]any{"value": "${env.XTRALINK_TEST_UNSET ?? 'fallback'}"}},
			{Action: "use", If: "${env.XTRALINK_TEST_UNSET}", Params: map[string]any{"value": "skipped"}},
		},
		Handlers: &Handlers{Always: []Step{
			{Action: "use", Params: map[string]any{"value": "${env.XTRALINK_TEST_TARGET}"}},
		}},
	}

	if err := Run(wf, registry, map[string]any{}, zerolog.Nop()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := []any{"/srv/app/bin", "fallback", "/srv/app"}
	if len(seen) != len(want) {
		t.Fatalf("seen %v, want %v", seen, want)
	}
	for i := range want {
		if seen[i] != want[i] {
			t.Errorf("seen[%d] = %v, want %v", i, seen[i], want[i])
		}
	}
}

func TestRun_BareMissingEnvIsAnError(t *testing.T) {
	registry := NewRegistry()
	registry.Register(&funcAction{actionType: "use", run: func(ctx *StepContext) (StepResult, error) {
		return one(map[string]any{}), nil
	}})

	wf := Workflow{Id: "wf", Steps: []Step{
		{Action: "use", Params: map[string]any{"value": "${env.XTRALINK_TEST_UNSET}"}},
	}}

	if err := Run(wf, registry, map[string]any{}, zerolog.Nop()); err == nil {
		t.Fatal("Run succeeded, want an error for the unset variable")
	}
}
