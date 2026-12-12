package actions

import (
	"fmt"
	"strings"

	"golang.org/x/mod/semver"

	"github.com/ldproxy/xtralink/lib/workflows"
)

// SemverCompareAction implements "semver:compare": compares "version"
// against "than" by semver precedence and exposes the outcome as
// ${outputs.<step>.order}: "older", "equal" or "newer", and as the booleans
// older, olderOrEqual, equal, newerOrEqual and newer, which a later step's
// if can use as they are.
//
// An empty "than" means there is nothing to compare against yet, such as a
// carried version on the first run, and counts as "newer": anything is an
// upgrade over nothing. Both values take an optional leading "v", must have
// all three of major, minor and patch, and are compared ignoring build
// metadata, as semver prescribes.
type SemverCompareAction struct{}

func (a *SemverCompareAction) Type() string { return "semver:compare" }

func (a *SemverCompareAction) Run(ctx *workflows.StepContext) (workflows.StepResult, error) {
	version, err := semverParam(ctx.Params, "version")
	if err != nil {
		return workflows.StepResult{}, err
	}
	if version == "" {
		return workflows.StepResult{}, fmt.Errorf(`semver:compare: "version" parameter is required`)
	}
	than, err := semverParam(ctx.Params, "than")
	if err != nil {
		return workflows.StepResult{}, err
	}

	order := "newer"
	switch {
	case than == "":
	case semver.Compare(version, than) < 0:
		order = "older"
	case semver.Compare(version, than) == 0:
		order = "equal"
	}

	ctx.Logger.Debug().Str("version", version).Str("than", than).Str("order", order).Msg("compared versions")

	return workflows.One(map[string]any{
		"order":        order,
		"older":        order == "older",
		"olderOrEqual": order != "newer",
		"equal":        order == "equal",
		"newerOrEqual": order != "older",
		"newer":        order == "newer",
	}), nil
}

// semverParam returns the named parameter in the "v"-prefixed form
// x/mod/semver works with, or "" if it is absent or empty.
func semverParam(params map[string]any, name string) (string, error) {
	raw, _ := params[name].(string)
	if raw == "" {
		return "", nil
	}

	prefixed := "v" + strings.TrimPrefix(raw, "v")
	// x/mod/semver also accepts the shorthands v1 and v1.2, which are not
	// semver and would compare as if padded with zeros.
	core, _, _ := strings.Cut(strings.SplitN(prefixed, "+", 2)[0], "-")
	if !semver.IsValid(prefixed) || strings.Count(core, ".") != 2 {
		return "", fmt.Errorf("semver:compare: %s: %q is not a semantic version", name, raw)
	}
	return prefixed, nil
}
