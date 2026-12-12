package workflows

import "fmt"

// ValidateSteps checks what can be known about a list of steps before it
// runs, without knowing their actions: if and continue_on_error are of a
// usable type, every template parses, and every outputs.<id> names a step
// earlier in the same list. The last one matters more than it looks: in a
// condition a missing key reads as null, so a misspelled step id would
// otherwise quietly skip a step instead of failing.
//
// label names the list in errors ("step", "handlers.failure").
func ValidateSteps(label string, steps []Step) error {
	earlier := map[string]bool{}
	for i, step := range steps {
		id := step.EffectiveId(i)
		if err := validateStep(step, earlier); err != nil {
			return fmt.Errorf("%s %d (%s): %w", label, i, id, err)
		}
		earlier[id] = true
	}
	return nil
}

func validateStep(step Step, earlier map[string]bool) error {
	var paths []path
	for _, field := range []struct {
		name  string
		value any
	}{{"if", step.If}, {"continue_on_error", step.ContinueOnError}} {
		e, err := conditionExpression(field.value)
		if err != nil {
			return fmt.Errorf("%s: %w", field.name, err)
		}
		if e != nil {
			visitPaths(e, func(p path) { paths = append(paths, p) })
		}
	}

	paramPaths, err := templatePaths(step.Params)
	if err != nil {
		return err
	}

	for _, p := range append(paths, paramPaths...) {
		if len(p.segments) >= 2 && p.segments[0] == "outputs" && !earlier[p.segments[1]] {
			return fmt.Errorf("%q: %q is not the id of an earlier step", p, p.segments[1])
		}
	}
	return nil
}
