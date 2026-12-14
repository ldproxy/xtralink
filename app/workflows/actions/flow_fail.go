package actions

import (
	"fmt"
	"regexp"
	"strconv"

	"github.com/ldproxy/xtralink/lib/workflows"
)

// FlowFailAction implements "flow:fail": it always fails its step with a
// workflows.Failure built from "status", "type" and "detail". A status in
// 400-499 together with a detail makes it a structured failure, which a
// job reports as such (s. WorkflowJobProcessor); anything else is a
// technical failure.
type FlowFailAction struct{}

func (a *FlowFailAction) Type() string { return "flow:fail" }

func (a *FlowFailAction) Run(ctx *workflows.StepContext) (workflows.StepResult, error) {
	failure := workflows.Failure{
		Type:   optionalString(ctx.Params["type"]),
		Detail: optionalString(ctx.Params["detail"]),
	}

	rawStatus := ctx.Params["status"]
	if rawStatus == nil {
		return workflows.StepResult{}, failure
	}

	status, ok := parseStatus(rawStatus)
	if !ok || status < 400 || status > 499 || failure.Detail == "" {
		ctx.Logger.Warn().Interface("status", rawStatus).Str("detail", failure.Detail).
			Msg("flow:fail: status needs to be 400-499 with a detail, failing without it")
		return workflows.StepResult{}, failure
	}

	failure.Status = status
	return workflows.StepResult{}, failure
}

var decimalDigits = regexp.MustCompile(`^[0-9]+$`)

// parseStatus takes a status as written in the file or as a string from
// $XTRALINK_OUTPUTS. A float64 is how a number arrives from JSON, such as
// a Job's inputs, so a whole one counts too.
func parseStatus(value any) (int, bool) {
	switch status := value.(type) {
	case int:
		return status, true
	case int64:
		return int(status), true
	case float64:
		return int(status), status == float64(int(status))
	case string:
		if !decimalDigits.MatchString(status) {
			return 0, false
		}
		parsed, err := strconv.Atoi(status)
		return parsed, err == nil
	}
	return 0, false
}

func optionalString(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	}
	return fmt.Sprint(value)
}
