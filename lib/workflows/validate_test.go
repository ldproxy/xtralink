package workflows

import (
	"strings"
	"testing"
)

func TestValidateSteps_AcceptsReferencesToEarlierSteps(t *testing.T) {
	steps := []Step{
		{Id: "compare", Action: "a"},
		{Action: "b", If: "${outputs.compare.newer}", ContinueOnError: true},
		{Id: "result", Action: "c", Params: map[string]any{
			"result":  "${outputs.1._ok ? 'yes' : 'no'}",
			"version": "${parameters.version}",
		}},
	}
	if err := ValidateSteps("step", steps); err != nil {
		t.Errorf("ValidateSteps: %v", err)
	}
}

func TestValidateSteps_Rejects(t *testing.T) {
	cases := []struct {
		name  string
		steps []Step
		want  string
	}{
		{"unknown step", []Step{{Id: "a", Action: "x", Params: map[string]any{"v": "${outputs.typo.value}"}}},
			`step 0 (a): "outputs.typo.value": "typo" is not the id of an earlier step`},
		{"later step", []Step{{Id: "a", Action: "x", If: "${outputs.b._ok}"}, {Id: "b", Action: "x"}},
			`step 0 (a): "outputs.b._ok": "b" is not the id of an earlier step`},
		{"itself", []Step{{Id: "a", Action: "x", Params: map[string]any{"v": "${outputs.a.v ?? 1}"}}},
			`"a" is not the id of an earlier step`},
		{"nested param", []Step{{Id: "a", Action: "x", Params: map[string]any{"list": []any{map[string]any{"v": "${outputs.z.v}"}}}}},
			`"z" is not the id of an earlier step`},
		{"syntax", []Step{{Id: "a", Action: "x"}, {Id: "b", Action: "x", Params: map[string]any{"v": "${outputs.a.v ?}"}}},
			"step 1 (b): v: ${outputs.a.v ?}: expected a value"},
		{"if syntax", []Step{{Id: "a", Action: "x", If: "${(true}"}},
			"step 0 (a): if: ${(true}: expected \")\""},
		{"if type", []Step{{Id: "a", Action: "x", If: 1}},
			"step 0 (a): if: must be true, false or a single ${...} placeholder, got int"},
		{"if embedded", []Step{{Id: "a", Action: "x", If: "x${true}"}},
			"step 0 (a): if: must be true, false or a single ${...} placeholder"},
		{"continue_on_error type", []Step{{Id: "a", Action: "x", ContinueOnError: "yes"}},
			"step 0 (a): continue_on_error: must be true, false or a single ${...} placeholder"},
	}
	for _, c := range cases {
		err := ValidateSteps("step", c.steps)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want it to contain %q", c.name, err, c.want)
		}
	}
}
