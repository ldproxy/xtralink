package actions

import (
	"github.com/ldproxy/xtralink/lib/workflows"
)

// OutputsSetAction implements "outputs:set": its resolved parameters become
// its outputs, as they are. It does nothing else - it is where a workflow
// names values it computed with expressions, so a job definition's output
// mapping, or a later step, reads them from one place.
type OutputsSetAction struct{}

func (a *OutputsSetAction) Type() string { return "outputs:set" }

func (a *OutputsSetAction) Run(ctx *workflows.StepContext) (workflows.StepResult, error) {
	outputs := make(map[string]any, len(ctx.Params))
	for name, value := range ctx.Params {
		outputs[name] = value
	}
	return workflows.One(outputs), nil
}
