package actions

import (
	"reflect"
	"testing"

	"github.com/ldproxy/xtralink/lib/workflows"
)

func TestOutputsSetAction_ReturnsItsParamsAsOutputs(t *testing.T) {
	params := map[string]any{"result": "success", "count": 3, "ok": false, "none": nil}

	result, err := (&OutputsSetAction{}).Run(&workflows.StepContext{Params: params})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(result.Outputs) != 1 || !reflect.DeepEqual(result.Outputs[0], params) {
		t.Errorf("outputs = %#v, want one set equal to %#v", result.Outputs, params)
	}
}
