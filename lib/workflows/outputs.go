package workflows

import (
	"fmt"
	"strings"
)

// IsReservedOutput reports whether name belongs to the engine rather than
// to an action: every name starting with "_", like the _previous input key.
// Every step that is reached reports how it went as _ok, _skipped and
// _error on each of its output sets, and an action must not be able to
// claim otherwise.
func IsReservedOutput(name string) bool {
	return strings.HasPrefix(name, "_")
}

func succeededOutputs(outputs map[string]any) map[string]any {
	return withReserved(outputs, true, false, nil)
}

func failedOutputs(outputs map[string]any, err error) map[string]any {
	return withReserved(outputs, false, false, err.Error())
}

func skippedOutputs() map[string]any {
	return withReserved(nil, nil, true, nil)
}

// withReserved copies outputs rather than adding to them: the map is the
// action's, and it may hand the same one out more than once.
func withReserved(outputs map[string]any, ok any, skipped bool, message any) map[string]any {
	out := make(map[string]any, len(outputs)+3)
	for name, value := range outputs {
		out[name] = value
	}
	out["_ok"] = ok
	out["_skipped"] = skipped
	out["_error"] = message
	return out
}

func checkReservedNames(result StepResult) error {
	for _, outputSet := range result.Outputs {
		for name := range outputSet {
			if IsReservedOutput(name) {
				return fmt.Errorf("action returned output %q, but names starting with \"_\" are reserved", name)
			}
		}
	}
	return nil
}
