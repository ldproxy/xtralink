// Package workflows wires the generic lib/workflows engine to *app.AppContext:
// it builds the Action registry, resolves a workflow from Settings, runs the
// action-aware validation that app/settings.go could not (would require an
// import cycle, s. Validate's doc comment below), and executes it.
package workflows

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/app/pkg"
	"github.com/ldproxy/xtralink/app/workflows/actions"
	"github.com/ldproxy/xtralink/lib/workflows"
)

// NewRegistry builds the Action registry for all supported Actions, wired
// to appCtx.
func NewRegistry(appCtx *app.AppContext) *workflows.Registry {
	registry := workflows.NewRegistry()
	registry.Register(&actions.FindAnyAction{AppCtx: appCtx})
	registry.Register(&actions.FindEachAction{AppCtx: appCtx})
	registry.Register(&actions.MvFileAction{AppCtx: appCtx})
	registry.Register(&actions.CpFileAction{AppCtx: appCtx})
	registry.Register(&actions.JobPushAction{AppCtx: appCtx})
	registry.Register(&actions.PullAction{AppCtx: appCtx})
	registry.Register(&actions.PushAction{AppCtx: appCtx})
	registry.Register(&actions.WriteFileAction{AppCtx: appCtx})
	registry.Register(&actions.ReadJSONAction{AppCtx: appCtx})
	registry.Register(&actions.ReadFileAction{AppCtx: appCtx})
	registry.Register(&actions.CmdExecAction{})
	registry.Register(&actions.UUIDGenAction{})
	registry.Register(&actions.SemverCompareAction{})
	registry.Register(&actions.OutputsSetAction{})
	registry.Register(&actions.FlowFailAction{})
	return registry
}

// Run resolves workflowId from appCtx.Settings, resolves params (overrides
// merged with declared defaults - a missing required param aborts here,
// before anything else happens, not after the lock is already claimed),
// validates the workflow, claims the per-workflow-ID lock (two different
// workflow IDs may run at the same time, the same one may not run twice
// concurrently), and executes it - the single entry point cli/flow.go
// calls.
func Run(appCtx *app.AppContext, workflowId string, overrides map[string]string) error {
	wf, err := appCtx.Settings.GetWorkflow(workflowId)
	if err != nil {
		return err
	}

	params, err := workflows.ResolveParameters(*wf, overrides)
	if err != nil {
		return fmt.Errorf("workflow %q: %w", workflowId, err)
	}

	registry := NewRegistry(appCtx)
	if err := Validate(appCtx, *wf, registry); err != nil {
		return fmt.Errorf("workflow %q is invalid: %w", workflowId, err)
	}

	release, ok, err := appCtx.Locks.Acquire(context.Background(), workflowId)
	if err != nil {
		return fmt.Errorf("could not acquire lock for workflow %q: %w", workflowId, err)
	}
	if !ok {
		return fmt.Errorf("workflow %q is already running", workflowId)
	}
	defer release()

	vars := map[string]any{
		"packages":   packageVars(appCtx.Settings.Packages),
		"parameters": params,
	}

	logger := appCtx.Logger.With().Str("workflow", workflowId).Logger()
	started := time.Now()
	if err := workflows.Run(*wf, registry, vars, logger); err != nil {
		return err
	}
	logger.Info().Int("steps", len(wf.Steps)).Dur("duration", time.Since(started)).Msg("workflow completed")

	return nil
}

// ParseOverrides turns "name=value" strings, as collected from repeated
// --input flags (s. cli/flow.go), into a map for ResolveParameters.
func ParseOverrides(raw []string) (map[string]string, error) {
	overrides := make(map[string]string, len(raw))
	for _, entry := range raw {
		name, value, ok := strings.Cut(entry, "=")
		if !ok {
			return nil, fmt.Errorf("invalid --input %q, expected name=value", entry)
		}
		overrides[name] = value
	}
	return overrides, nil
}

// Validate runs the action-aware checks app/settings.go's load-time
// validation could not perform (it would need the Action registry, which
// in turn needs *app.AppContext - an import cycle from app/settings.go):
// every Step's action must be registered, and pkg/from/to must reference an
// existing package - pkg:mv_file's from/to, pkg:cp_file's to and
// pkg:push's pkg additionally must be FS/S3, and pkg:write_file's format and
// pkg:read_file's maxSize must be usable. Template-valued params (containing "${") are skipped -
// their actual value is only known once earlier Steps have run.
func Validate(appCtx *app.AppContext, wf workflows.Workflow, registry *workflows.Registry) error {
	if err := validateSteps(appCtx, wf.Steps, registry, "step"); err != nil {
		return err
	}
	if wf.Handlers == nil {
		return nil
	}

	// Handler steps are checked the same way and by name, so a typo in one
	// is caught before the run rather than only when something fails and
	// the handler is finally reached (s. workflows.Handlers).
	for _, handler := range []struct {
		label string
		steps []workflows.Step
	}{
		{"handlers.failure", wf.Handlers.Failure},
		{"handlers.success", wf.Handlers.Success},
		{"handlers.always", wf.Handlers.Always},
	} {
		if err := validateSteps(appCtx, handler.steps, registry, handler.label); err != nil {
			return err
		}
	}
	return nil
}

func validateSteps(appCtx *app.AppContext, steps []workflows.Step, registry *workflows.Registry, label string) error {
	for i, step := range steps {
		where := fmt.Sprintf("%s %d (%s)", label, i, step.EffectiveId(i))

		if _, err := registry.Lookup(step.Action); err != nil {
			return fmt.Errorf("%s: %w", where, err)
		}

		switch step.Action {
		case "pkg:find_any", "pkg:find_each", "pkg:pull", "pkg:read_json":
			if err := validatePackageRef(appCtx, step.Params, "pkg"); err != nil {
				return fmt.Errorf("%s: %w", where, err)
			}
		case "pkg:mv_file":
			if err := validateSyncBackPackageRef(appCtx, step.Params, "from"); err != nil {
				return fmt.Errorf("%s: %w", where, err)
			}
			if err := validateSyncBackPackageRef(appCtx, step.Params, "to"); err != nil {
				return fmt.Errorf("%s: %w", where, err)
			}
		case "pkg:cp_file":
			if err := validatePackageRef(appCtx, step.Params, "from"); err != nil {
				return fmt.Errorf("%s: %w", where, err)
			}
			if err := validateSyncBackPackageRef(appCtx, step.Params, "to"); err != nil {
				return fmt.Errorf("%s: %w", where, err)
			}
		case "pkg:read_file":
			if err := validatePackageRef(appCtx, step.Params, "pkg"); err != nil {
				return fmt.Errorf("%s: %w", where, err)
			}
			if err := validateMaxReadSize(step.Params); err != nil {
				return fmt.Errorf("%s: %w", where, err)
			}
		case "pkg:push":
			if err := validateSyncBackPackageRef(appCtx, step.Params, "pkg"); err != nil {
				return fmt.Errorf("%s: %w", where, err)
			}
		case "pkg:write_file":
			if err := validateSyncBackPackageRef(appCtx, step.Params, "pkg"); err != nil {
				return fmt.Errorf("%s: %w", where, err)
			}
			if err := validateFileFormat(step.Params); err != nil {
				return fmt.Errorf("%s: %w", where, err)
			}
		case "job:push":
			if err := validateJobPush(step.Params); err != nil {
				return fmt.Errorf("%s: %w", where, err)
			}
		case "outputs:set":
			if err := validateOutputsSet(step.Params); err != nil {
				return fmt.Errorf("%s: %w", where, err)
			}
		case "flow:fail":
			if err := validateFlowFail(step); err != nil {
				return fmt.Errorf("%s: %w", where, err)
			}
		}
	}
	return nil
}

// validateJobPush checks a job:push Step ahead of the run: every parameter
// must be of the type the Job model expects, and `partials:` entries must
// each name a kind.
//
// No kind here - a partial's, a follow-up's, or the Job's own - is checked
// against this configuration's job definitions. A definition binds a kind
// to a workflow xtralink runs itself, but a Job may be composed partly of
// parts another service processes, and a follow-up is pushed with exactly
// the partials it lists, never one implied by its kind. Requiring a
// definition would make both impossible to express
// (s. actions.resolvePartials).
func validateJobPush(params map[string]any) error {
	if err := validateJobPushPartials(params); err != nil {
		return err
	}
	return validateJobPushShapes(params)
}

// validateJobPushShapes rejects a parameter of the wrong kind here rather
// than at the step itself, so a job:push at the end of a long workflow
// fails before any of it runs. A whole-value template is skipped: its type
// is only known once earlier steps have.
func validateJobPushShapes(params map[string]any) error {
	for _, key := range []string{"inputs", "context"} {
		value, ok := params[key]
		if !ok || isTemplate(value) {
			continue
		}
		if _, ok := value.(map[string]any); !ok {
			return fmt.Errorf("%s: must be a map of names to values, got %T", key, value)
		}
	}

	if value, ok := params["ttlSeconds"]; ok && !isTemplate(value) {
		switch value.(type) {
		case int, int64, float64:
		default:
			return fmt.Errorf("ttlSeconds: must be a number, got %T", value)
		}
	}

	for _, key := range []string{"sequential", "setup", "cleanup"} {
		value, ok := params[key]
		if !ok || isTemplate(value) {
			continue
		}
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("%s: must be true or false, got %T", key, value)
		}
	}

	return nil
}

func isTemplate(value any) bool {
	s, ok := value.(string)
	return ok && strings.Contains(s, "${")
}

func validateJobPushPartials(params map[string]any) error {
	raw, ok := params["partials"]
	if !ok {
		return nil
	}
	entries, _ := raw.([]any)
	if len(entries) == 0 {
		return fmt.Errorf("partials: at least one entry is required")
	}
	for i, item := range entries {
		entry, ok := item.(map[string]any)
		if !ok {
			return fmt.Errorf("partials[%d]: invalid entry", i)
		}
		if kind, _ := entry["kind"].(string); kind == "" {
			return fmt.Errorf("partials[%d]: \"kind\" is required", i)
		}
	}
	return nil
}

// validateOutputsSet refuses a reserved name here rather than when the step
// returns it, which the engine would refuse too - only later, at the end
// of whatever ran before.
func validateOutputsSet(params map[string]any) error {
	for _, name := range slices.Sorted(maps.Keys(params)) {
		if workflows.IsReservedOutput(name) {
			return fmt.Errorf("%q: output names starting with \"_\" are reserved", name)
		}
	}
	return nil
}

// validateFlowFail refuses what would keep a flow:fail step from ending
// the run: it exists to do exactly that, and a retry only delays it.
func validateFlowFail(step workflows.Step) error {
	if step.ContinueOnError != nil {
		return fmt.Errorf("continue_on_error is not allowed on flow:fail, it always ends the run")
	}
	if step.RetryPolicy != nil {
		return fmt.Errorf("retry_policy is not allowed on flow:fail, it always ends the run")
	}
	return nil
}

func validateFileFormat(params map[string]any) error {
	format, ok := params["format"]
	if !ok || isTemplate(format) {
		return nil
	}
	return actions.CheckFileFormat(format)
}

func validateMaxReadSize(params map[string]any) error {
	if isTemplate(params["maxSize"]) {
		return nil
	}
	_, err := actions.MaxReadSize(params)
	return err
}

func validatePackageRef(appCtx *app.AppContext, params map[string]any, key string) error {
	v, ok := params[key].(string)
	if !ok || v == "" {
		return fmt.Errorf("%q parameter is required", key)
	}
	if strings.Contains(v, "${") {
		return nil // only known once earlier steps have run
	}
	if !appCtx.Settings.HasPackage(v) {
		return fmt.Errorf("%q references unknown package %q", key, v)
	}
	return nil
}

func validateSyncBackPackageRef(appCtx *app.AppContext, params map[string]any, key string) error {
	if err := validatePackageRef(appCtx, params, key); err != nil {
		return err
	}
	v, _ := params[key].(string)
	if v == "" || strings.Contains(v, "${") {
		return nil
	}
	p, err := appCtx.Settings.GetPackage(v)
	if err != nil {
		return err
	}
	if !pkg.SupportsSyncBack(p.Type) {
		return fmt.Errorf("%q references package %q of type %q - only FS/S3 packages support sync-back", key, v, p.Type)
	}
	return nil
}

func packageVars(pkgs []app.Package) map[string]any {
	out := make(map[string]any, len(pkgs))
	for _, p := range pkgs {
		out[p.Id] = map[string]any{
			"id":        p.Id,
			"type":      p.Type,
			"url":       p.URL,
			"tag":       p.Tag,
			"path":      p.Path,
			"localPath": p.LocalPath,
		}
	}
	return out
}
