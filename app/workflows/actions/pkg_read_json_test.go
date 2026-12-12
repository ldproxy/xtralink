package actions

import (
	"strings"
	"testing"

	"github.com/ldproxy/xtralink/lib/workflows"
)

func TestReadJSONAction_ReturnsTheObjectsFieldsAsOutputs(t *testing.T) {
	targetDir := t.TempDir()
	foo := fsPackage(t, "foo", targetDir)
	seedMirror(t, foo, map[string]string{"result.json": `{"tried": "1.2.0", "count": 3, "nested": {"ok": true}}`})
	appCtx, _ := newTestAppContext(t, targetDir, foo)

	action := &ReadJSONAction{AppCtx: appCtx}
	result, err := action.Run(&workflows.StepContext{Params: map[string]any{"pkg": "foo", "path": "result.json"}})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if len(result.Outputs) != 1 {
		t.Fatalf("outputs = %+v, want exactly one output set", result.Outputs)
	}
	out := result.Outputs[0]
	if out["tried"] != "1.2.0" || out["count"] != float64(3) {
		t.Errorf("outputs = %+v", out)
	}
	if nested, _ := out["nested"].(map[string]any); nested["ok"] != true {
		t.Errorf("nested = %+v, want ok: true", out["nested"])
	}
}

func TestReadJSONAction_RefusesWhatIsNotAnObject(t *testing.T) {
	targetDir := t.TempDir()
	foo := fsPackage(t, "foo", targetDir)
	seedMirror(t, foo, map[string]string{
		"array.json":  `[1, 2]`,
		"scalar.json": `"text"`,
		"null.json":   `null`,
		"broken.json": `{"tried":`,
	})
	appCtx, _ := newTestAppContext(t, targetDir, foo)
	action := &ReadJSONAction{AppCtx: appCtx}

	for _, path := range []string{"array.json", "scalar.json", "null.json", "broken.json"} {
		_, err := action.Run(&workflows.StepContext{Params: map[string]any{"pkg": "foo", "path": path}})
		if err == nil || !strings.Contains(err.Error(), "is not a JSON object") {
			t.Errorf("%s: err = %v, want a not-a-JSON-object error", path, err)
		}
	}
}

func TestReadJSONAction_MissingFile(t *testing.T) {
	targetDir := t.TempDir()
	foo := fsPackage(t, "foo", targetDir)
	seedMirror(t, foo, nil)
	appCtx, _ := newTestAppContext(t, targetDir, foo)

	action := &ReadJSONAction{AppCtx: appCtx}
	_, err := action.Run(&workflows.StepContext{Params: map[string]any{"pkg": "foo", "path": "missing.json"}})
	if err == nil || !strings.Contains(err.Error(), "could not read") {
		t.Errorf("err = %v, want a could-not-read error", err)
	}
}

func TestReadJSONAction_RefusesAPathOutsideTheMirror(t *testing.T) {
	targetDir := t.TempDir()
	foo := fsPackage(t, "foo", targetDir)
	seedMirror(t, foo, nil)
	appCtx, _ := newTestAppContext(t, targetDir, foo)

	action := &ReadJSONAction{AppCtx: appCtx}
	_, err := action.Run(&workflows.StepContext{Params: map[string]any{"pkg": "foo", "path": "../escape.json"}})
	if err == nil || !strings.Contains(err.Error(), "outside the local mirror") {
		t.Errorf("err = %v, want an outside-the-mirror error", err)
	}
}
