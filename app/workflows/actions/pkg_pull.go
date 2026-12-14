package actions

import (
	"fmt"
	"path/filepath"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/app/pkg"
	"github.com/ldproxy/xtralink/lib/workflows"
)

// PullAction implements "pkg:pull": pulls a package's remote into its local
// mirror and exposes the resulting local path as an output. Nothing else
// pulls: pkg:find_any, pkg:find_each and the other pkg:* steps require an
// existing mirror, so a workflow puts a pkg:pull step before them.
type PullAction struct {
	AppCtx *app.AppContext
}

func (a *PullAction) Type() string { return "pkg:pull" }

func (a *PullAction) Run(ctx *workflows.StepContext) (workflows.StepResult, error) {
	pkgId, ok := ctx.Params["pkg"].(string)
	if !ok || pkgId == "" {
		return workflows.StepResult{}, fmt.Errorf(`pkg:pull: "pkg" parameter is required`)
	}

	if err := pkg.Pull(a.AppCtx, pkgId); err != nil {
		return workflows.StepResult{}, fmt.Errorf("pkg:pull: %w", err)
	}

	p, err := a.AppCtx.Settings.GetPackage(pkgId)
	if err != nil {
		return workflows.StepResult{}, err
	}

	absLocalPath, err := filepath.Abs(p.ResolvedLocalPath)
	if err != nil {
		return workflows.StepResult{}, err
	}

	// "path" predates "absLocalPath" and is kept for existing workflows.
	return workflows.One(map[string]any{"path": p.ResolvedLocalPath, "absLocalPath": absLocalPath}), nil
}
