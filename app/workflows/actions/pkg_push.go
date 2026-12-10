package actions

import (
	"fmt"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/app/pkg"
	"github.com/ldproxy/xtralink/lib/workflows"
)

// PushAction implements "pkg:push": carries a package's local changes back
// to its own remote in place - the same as the CLI's "xtralink pkg push"
// (s. pkg.Push).
type PushAction struct {
	AppCtx *app.AppContext
}

func (a *PushAction) Type() string { return "pkg:push" }

func (a *PushAction) Run(ctx *workflows.StepContext) (workflows.StepResult, error) {
	pkgId, ok := ctx.Params["pkg"].(string)
	if !ok || pkgId == "" {
		return workflows.StepResult{}, fmt.Errorf(`pkg:push: "pkg" parameter is required`)
	}

	if err := pkg.Push(a.AppCtx, pkgId); err != nil {
		return workflows.StepResult{}, fmt.Errorf("pkg:push: %w", err)
	}
	return workflows.Success(), nil
}
