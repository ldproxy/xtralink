package actions

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/app/pkg"
	"github.com/ldproxy/xtralink/lib/workflows"
)

// ReadJSONAction implements "pkg:read_json": reads a JSON object from a
// path in a package's local mirror and returns its fields as the step's
// outputs. It is how a workflow gets at what a cmd:exec step computed,
// since cmd:exec deliberately exposes no stdout: the command writes a file,
// this step reads it back.
//
// Only an object is accepted, because outputs are named; a top-level array
// or scalar would leave nothing to address with ${outputs.<step>.<name>}.
type ReadJSONAction struct {
	AppCtx *app.AppContext
}

func (a *ReadJSONAction) Type() string { return "pkg:read_json" }

func (a *ReadJSONAction) Run(ctx *workflows.StepContext) (workflows.StepResult, error) {
	pkgId, ok := ctx.Params["pkg"].(string)
	if !ok || pkgId == "" {
		return workflows.StepResult{}, fmt.Errorf(`pkg:read_json: "pkg" parameter is required`)
	}
	relPath, ok := ctx.Params["path"].(string)
	if !ok || relPath == "" {
		return workflows.StepResult{}, fmt.Errorf(`pkg:read_json: "path" parameter is required`)
	}

	p, err := a.AppCtx.Settings.GetPackage(pkgId)
	if err != nil {
		return workflows.StepResult{}, err
	}
	if err := pkg.RequireLocalMirror(p); err != nil {
		return workflows.StepResult{}, fmt.Errorf("pkg:read_json: %w", err)
	}

	path, err := mirrorPath(p, relPath)
	if err != nil {
		return workflows.StepResult{}, fmt.Errorf("pkg:read_json: path: %w", err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return workflows.StepResult{}, fmt.Errorf("pkg:read_json: could not read %q: %w", relPath, err)
	}

	var fields map[string]any
	if err := json.Unmarshal(content, &fields); err != nil || fields == nil {
		return workflows.StepResult{}, fmt.Errorf("pkg:read_json: %q is not a JSON object", relPath)
	}

	ctx.Logger.Debug().Str("pkg", pkgId).Str("path", relPath).Int("fields", len(fields)).Msg("read json")

	return workflows.One(fields), nil
}
