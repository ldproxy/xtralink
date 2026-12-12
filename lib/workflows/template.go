package workflows

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// template is a string split into its literal text and the ${...}
// placeholders in between, each parsed into an expression (s. expr.go).
type template struct {
	parts []templatePart
}

// templatePart is either literal text or, if expression is set, one
// placeholder.
type templatePart struct {
	text       string
	expression expr
}

func parseTemplate(s string) (template, error) {
	var t template
	rest := 0
	for {
		open := strings.Index(s[rest:], "${")
		if open < 0 {
			break
		}
		open += rest
		tokens, end, err := tokenize(s, open+2)
		if err != nil {
			return template{}, err
		}
		expression, err := parseExpression(tokens)
		if err != nil {
			return template{}, fmt.Errorf("%s: %w", s[open:end], err)
		}
		if open > rest {
			t.parts = append(t.parts, templatePart{text: s[rest:open]})
		}
		t.parts = append(t.parts, templatePart{expression: expression})
		rest = end
	}
	if rest < len(s) {
		t.parts = append(t.parts, templatePart{text: s[rest:]})
	}
	return t, nil
}

// whole returns the expression of a template that is exactly one
// placeholder and nothing else.
func (t template) whole() (expr, bool) {
	if len(t.parts) == 1 && t.parts[0].expression != nil {
		return t.parts[0].expression, true
	}
	return nil, false
}

// resolve evaluates the template. A template that is exactly one
// placeholder resolves to its value as-is (so a job:push input can carry a
// number, list, etc., not just strings); placeholders embedded in a larger
// string are stringified, null as "".
func (t template) resolve(vars map[string]any) (any, error) {
	if e, ok := t.whole(); ok {
		return e.eval(vars, false)
	}

	var out strings.Builder
	for _, part := range t.parts {
		if part.expression == nil {
			out.WriteString(part.text)
			continue
		}
		value, err := part.expression.eval(vars, false)
		if err != nil {
			return nil, err
		}
		if value != nil {
			fmt.Fprintf(&out, "%v", value)
		}
	}
	return out.String(), nil
}

// ResolveValue recursively resolves ${...} placeholders in v against vars
// (s. template.resolve for how their values are typed). Unknown paths are an
// error, not an empty string, so config typos surface immediately instead
// of silently writing "" into a Job input - except where an expression
// asks for null on purpose, as a condition or the left of ?? does.
func ResolveValue(v any, vars map[string]any) (any, error) {
	switch val := v.(type) {
	case string:
		t, err := parseTemplate(val)
		if err != nil {
			return nil, err
		}
		return t.resolve(vars)
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			resolved, err := ResolveValue(item, vars)
			if err != nil {
				return nil, err
			}
			out[k] = resolved
		}
		return out, nil
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			resolved, err := ResolveValue(item, vars)
			if err != nil {
				return nil, err
			}
			out[i] = resolved
		}
		return out, nil
	default:
		return val, nil
	}
}

// ResolveCondition resolves a step field that switches something on or off,
// such as if or continue_on_error: absent (nil) is false, a bool is itself,
// and a string must be exactly one placeholder that evaluates to true,
// false or null.
func ResolveCondition(v any, vars map[string]any) (bool, error) {
	e, err := conditionExpression(v)
	if err != nil || e == nil {
		return v == true, err
	}
	return evalCondition(e, vars)
}

// conditionExpression returns the expression of a condition field, or nil
// if it is absent or a plain bool. Any other type, and a string that is not
// exactly one placeholder, can never yield a bool and is refused.
func conditionExpression(v any) (expr, error) {
	switch val := v.(type) {
	case nil, bool:
		return nil, nil
	case string:
		t, err := parseTemplate(val)
		if err != nil {
			return nil, err
		}
		e, ok := t.whole()
		if !ok {
			return nil, fmt.Errorf("must be true, false or a single ${...} placeholder, got %q", val)
		}
		return e, nil
	default:
		return nil, fmt.Errorf("must be true, false or a single ${...} placeholder, got %T", v)
	}
}

// templatePaths parses every string in v and returns the paths its
// placeholders reference - a syntax error is reported here, before the run,
// rather than when the step is reached.
func templatePaths(v any) ([]path, error) {
	var paths []path
	collect := func(e expr) { visitPaths(e, func(p path) { paths = append(paths, p) }) }

	switch val := v.(type) {
	case string:
		t, err := parseTemplate(val)
		if err != nil {
			return nil, err
		}
		for _, part := range t.parts {
			if part.expression != nil {
				collect(part.expression)
			}
		}
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(val)) {
			itemPaths, err := templatePaths(val[key])
			if err != nil {
				return nil, fmt.Errorf("%s: %w", key, err)
			}
			paths = append(paths, itemPaths...)
		}
	case []any:
		for i, item := range val {
			itemPaths, err := templatePaths(item)
			if err != nil {
				return nil, fmt.Errorf("[%d]: %w", i, err)
			}
			paths = append(paths, itemPaths...)
		}
	}
	return paths, nil
}

// CheckTemplates reports the first syntax error among the templates in v,
// for config outside a workflow's steps, such as a job definition's
// mappings.
func CheckTemplates(v any) error {
	_, err := templatePaths(v)
	return err
}
