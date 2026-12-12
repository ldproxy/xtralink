package actions

import (
	"strings"
	"testing"

	"github.com/ldproxy/xtralink/lib/workflows"
)

func TestSemverCompareAction_Order(t *testing.T) {
	cases := []struct{ version, than, want string }{
		{"1.0.0", "1.0.1", "older"},
		{"1.9.3", "1.10.0", "older"},
		{"1.0.0-rc.1", "1.0.0", "older"},
		{"1.0.0-alpha", "1.0.0-alpha.1", "older"},
		{"1.2.3", "1.2.3", "equal"},
		{"v1.2.3", "1.2.3", "equal"},
		{"1.2.3+build.5", "1.2.3", "equal"},
		{"2.0.0", "1.99.99", "newer"},
		{"1.0.0", "", "newer"},
	}

	action := &SemverCompareAction{}
	for _, c := range cases {
		result, err := action.Run(&workflows.StepContext{Params: map[string]any{"version": c.version, "than": c.than}})
		if err != nil {
			t.Errorf("%s vs %q: %v", c.version, c.than, err)
			continue
		}
		if got := result.Outputs[0]["order"]; got != c.want {
			t.Errorf("%s vs %q: order = %v, want %s", c.version, c.than, got, c.want)
		}
	}
}

func TestSemverCompareAction_RefusesWhatIsNotSemver(t *testing.T) {
	action := &SemverCompareAction{}
	for _, params := range []map[string]any{
		{"version": "1.2", "than": "1.2.0"},
		{"version": "1", "than": ""},
		{"version": "1.2.0", "than": "latest"},
		{"version": "01.2.0", "than": ""},
	} {
		_, err := action.Run(&workflows.StepContext{Params: params})
		if err == nil || !strings.Contains(err.Error(), "is not a semantic version") {
			t.Errorf("%v: err = %v, want a not-a-semantic-version error", params, err)
		}
	}
}

func TestSemverCompareAction_RequiresAVersion(t *testing.T) {
	_, err := (&SemverCompareAction{}).Run(&workflows.StepContext{Params: map[string]any{"than": "1.0.0"}})
	if err == nil || !strings.Contains(err.Error(), `"version" parameter is required`) {
		t.Errorf("err = %v, want a missing-version error", err)
	}
}

func TestSemverCompareAction_Booleans(t *testing.T) {
	cases := []struct {
		version, than string
		want          map[string]bool
	}{
		{"1.0.0", "1.0.1", map[string]bool{"older": true, "olderOrEqual": true, "equal": false, "newerOrEqual": false, "newer": false}},
		{"1.2.3", "1.2.3", map[string]bool{"older": false, "olderOrEqual": true, "equal": true, "newerOrEqual": true, "newer": false}},
		{"2.0.0", "1.0.0", map[string]bool{"older": false, "olderOrEqual": false, "equal": false, "newerOrEqual": true, "newer": true}},
		{"1.0.0", "", map[string]bool{"older": false, "olderOrEqual": false, "equal": false, "newerOrEqual": true, "newer": true}},
	}

	action := &SemverCompareAction{}
	for _, c := range cases {
		result, err := action.Run(&workflows.StepContext{Params: map[string]any{"version": c.version, "than": c.than}})
		if err != nil {
			t.Errorf("%s vs %q: %v", c.version, c.than, err)
			continue
		}
		for name, want := range c.want {
			if got := result.Outputs[0][name]; got != want {
				t.Errorf("%s vs %q: %s = %v, want %v", c.version, c.than, name, got, want)
			}
		}
	}
}
