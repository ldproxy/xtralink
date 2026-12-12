package workflows

import (
	"strings"
	"testing"
)

var exprVars = map[string]any{
	"parameters": map[string]any{"version": "1.2.0", "applied": "1.1.0", "empty": "", "count": 0, "none": nil},
	"outputs": map[string]any{
		"yes":     map[string]any{"value": true},
		"no":      map[string]any{"value": false},
		"skipped": map[string]any{"_ok": nil, "_skipped": true},
		"text":    map[string]any{"value": "false"},
	},
}

func resolve(t *testing.T, s string) any {
	t.Helper()
	got, err := ResolveValue(s, exprVars)
	if err != nil {
		t.Fatalf("ResolveValue(%q): %v", s, err)
	}
	return got
}

func resolveErr(t *testing.T, s string) error {
	t.Helper()
	got, err := ResolveValue(s, exprVars)
	if err == nil {
		t.Fatalf("ResolveValue(%q) = %#v, want an error", s, got)
	}
	return err
}

func TestExpr_Literals(t *testing.T) {
	cases := map[string]any{
		"${true}":             true,
		"${false}":            false,
		"${null}":             nil,
		"${'a b'}":            "a b",
		`${"a b"}`:            "a b",
		"${ ( 'x' ) }":        "x",
		"${parameters.count}": 0,
	}
	for in, want := range cases {
		if got := resolve(t, in); got != want {
			t.Errorf("%s = %#v, want %#v", in, got, want)
		}
	}
}

func TestExpr_QuotesWithBraceAndEscapes(t *testing.T) {
	cases := map[string]any{
		"${'}'}":              "}",
		"a${'}'}b":            "a}b",
		`${'it\'s'}`:          "it's",
		`${"say \"hi\""}`:     `say "hi"`,
		`${'back\\slash'}`:    `back\slash`,
		`${'C:\dir'}`:         `C:\dir`,
		`${'"'}`:              `"`,
		"${true ? '}' : 'x'}": "}",
	}
	for in, want := range cases {
		if got := resolve(t, in); got != want {
			t.Errorf("%s = %#v, want %#v", in, got, want)
		}
	}
}

func TestExpr_Precedence(t *testing.T) {
	cases := map[string]any{
		// ! binds tighter than ??: (!null) ?? 'x' is true, not !(null ?? 'x').
		"${!parameters.none ?? 'x'}": true,
		// ?? binds tighter than ?:: (null ?? true) ? 'a' : 'b'.
		"${parameters.none ?? true ? 'a' : 'b'}":             "a",
		"${!!outputs.yes.value}":                             true,
		"${!(outputs.no.value ?? true)}":                     true,
		"${parameters.none ?? parameters.missing ?? 'last'}": "last",
	}
	for in, want := range cases {
		if got := resolve(t, in); got != want {
			t.Errorf("%s = %#v, want %#v", in, got, want)
		}
	}
}

func TestExpr_TernaryIsRightAssociative(t *testing.T) {
	const expression = "${outputs.skipped._skipped ? 'skipped' : outputs.skipped._ok ? 'success' : 'failure'}"
	if got := resolve(t, expression); got != "skipped" {
		t.Errorf("got %#v, want skipped", got)
	}

	vars := map[string]any{"a": false, "b": "B", "c": true, "d": "D", "e": "E"}
	got, err := ResolveValue("${a ? b : c ? d : e}", vars)
	if err != nil || got != "D" {
		t.Errorf("a ? b : c ? d : e = %#v, %v; want D (else branch nests)", got, err)
	}
	got, err = ResolveValue("${c ? a ? b : d : e}", vars)
	if err != nil || got != "D" {
		t.Errorf("c ? a ? b : d : e = %#v, %v; want D", got, err)
	}
}

func TestExpr_CoalesceKeepsFalsyValues(t *testing.T) {
	cases := map[string]any{
		"${outputs.no.value ?? 'x'}":   false,
		"${parameters.empty ?? 'x'}":   "",
		"${parameters.count ?? 'x'}":   0,
		"${parameters.none ?? 'x'}":    "x",
		"${parameters.missing ?? 'x'}": "x",
		"${parameters.version ?? 'x'}": "1.2.0",
	}
	for in, want := range cases {
		if got := resolve(t, in); got != want {
			t.Errorf("%s = %#v, want %#v", in, got, want)
		}
	}
}

func TestExpr_ConditionsAreStrictlyTyped(t *testing.T) {
	for _, in := range []string{
		"${outputs.text.value ? 'a' : 'b'}",
		"${!parameters.version}",
		"${parameters.count ? 'a' : 'b'}",
		"${parameters.empty ? 'a' : 'b'}",
	} {
		err := resolveErr(t, in)
		if !strings.Contains(err.Error(), "a condition must be true, false or null") {
			t.Errorf("%s: err = %v, want a condition type error", in, err)
		}
	}

	if got := resolve(t, "${parameters.none ? 'a' : 'b'}"); got != "b" {
		t.Errorf("null condition = %#v, want b (null counts as false)", got)
	}
}

func TestExpr_MissingKeysPerPosition(t *testing.T) {
	// A bare path stays strict, in a whole value and embedded.
	for _, in := range []string{
		"${outputs.typo.value}",
		"v${outputs.typo.value}",
		"${true ? outputs.typo.value : 'x'}",
		"${parameters.none ?? outputs.typo.value}",
	} {
		if err := resolveErr(t, in); !strings.Contains(err.Error(), "no such key") {
			t.Errorf("%s: err = %v, want a no-such-key error", in, err)
		}
	}

	// As a condition or the left of ?? a missing key is null.
	cases := map[string]any{
		"${outputs.upgrade._ok ? 'ok' : 'not ok'}": "not ok",
		"${!outputs.upgrade._ok}":                  true,
		"${outputs.upgrade._ok ?? 'none'}":         "none",
		"${(outputs.upgrade._ok) ?? 'none'}":       "none",
	}
	for in, want := range cases {
		if got := resolve(t, in); got != want {
			t.Errorf("%s = %#v, want %#v", in, got, want)
		}
	}

	// Walking into a non-object is an error in every position.
	for _, in := range []string{
		"${parameters.version.x}",
		"${parameters.version.x ? 'a' : 'b'}",
		"${parameters.version.x ?? 'a'}",
	} {
		if err := resolveErr(t, in); !strings.Contains(err.Error(), "is not an object") {
			t.Errorf("%s: err = %v, want a not-an-object error", in, err)
		}
	}
}

func TestExpr_TypePreservation(t *testing.T) {
	if got := resolve(t, "${outputs.yes.value ? parameters.count : 'x'}"); got != 0 {
		t.Errorf("whole value = %#v (%T), want int 0", got, got)
	}
	if got := resolve(t, "${parameters.none}"); got != nil {
		t.Errorf("whole null = %#v, want nil", got)
	}
	if got := resolve(t, "[${parameters.none}] ${outputs.no.value} ${parameters.count}"); got != "[] false 0" {
		t.Errorf("embedded = %#v, want \"[] false 0\"", got)
	}
}

func TestExpr_SyntaxErrors(t *testing.T) {
	for _, in := range []string{
		"${}",
		"${ }",
		"${a ?}",
		"${a ? b}",
		"${a ? b :}",
		"${(a}",
		"${a)}",
		"${a b}",
		"${'unterminated}",
		"${a",
		"${a..b}",
		"${.a}",
		"${a == b}",
		"${a + b}",
		"${!}",
	} {
		if err := CheckTemplates(in); err == nil {
			t.Errorf("CheckTemplates(%q) = nil, want a syntax error", in)
		}
	}
}

func TestResolveCondition(t *testing.T) {
	cases := []struct {
		value any
		want  bool
	}{
		{nil, false},
		{true, true},
		{false, false},
		{"${outputs.yes.value}", true},
		{"${outputs.missing.value}", false},
		{"${!outputs.missing.value}", true},
	}
	for _, c := range cases {
		got, err := ResolveCondition(c.value, exprVars)
		if err != nil || got != c.want {
			t.Errorf("ResolveCondition(%#v) = %v, %v; want %v", c.value, got, err, c.want)
		}
	}

	for _, value := range []any{"${outputs.text.value}", "true", "x ${outputs.yes.value}", 1} {
		if _, err := ResolveCondition(value, exprVars); err == nil {
			t.Errorf("ResolveCondition(%#v): want an error", value)
		}
	}
}
