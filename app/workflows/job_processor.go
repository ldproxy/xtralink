package workflows

import (
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/rs/zerolog"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/lib/jobs"
	"github.com/ldproxy/xtralink/lib/workflows"
	"github.com/ldproxy/xtralink/model"
)

// WorkflowJobProcessor makes a Job a thin wrapper around a single Workflow
// run: one instance handles exactly one JobDefinition, and so exactly one
// PartialJob kind - resolving its input-parameter mapping, running the
// referenced Workflow, and writing its output mapping into the shared
// Job's Outputs. A multi-part Job (several JobDefinitions composed ad-hoc,
// s. the job:push workflow action's `partials:`) registers one
// WorkflowJobProcessor per JobDefinition - not one processor handling all
// of them - so `job process <kind>` can scale one kind's workers
// independently of the rest.
func WorkflowJobProcessor(appCtx *app.AppContext, kind string) (*jobs.JobProcessor, error) {
	def, err := appCtx.Settings.GetJobDefinition(kind)
	if err != nil {
		return nil, err
	}
	return &jobs.JobProcessor{Kind: kind, Priority: 1000, OrphanTimeout: def.OrphanTimeout, Process: func(partialJob *model.PartialJob, job *model.Job, backend jobs.Backend) model.JobResult {
		if job == nil {
			// Can legitimately happen if the Job was deleted/expired while an
			// orphaned PartialJob for it still lingered in the queue (s. the
			// same guard in tileSeedingSetupProcessor) - fail this PartialJob
			// instead of panicking on a nil dereference below.
			return model.Error(fmt.Sprintf("partial job %s has no job (partOf=%q)", partialJob.Id, partialJob.PartOf))
		}

		wf, err := appCtx.Settings.GetWorkflow(def.Workflow)
		if err != nil {
			return model.Error(err.Error())
		}

		params, err := resolveParams(appCtx, def, wf, job)
		if err != nil {
			return model.Error(fmt.Sprintf("resolving parameters: %v", err))
		}

		registry := NewRegistry(appCtx)
		if err := Validate(appCtx, *wf, registry); err != nil {
			return model.Error(fmt.Sprintf("workflow %q is invalid: %v", wf.Id, err))
		}

		vars := map[string]any{
			"packages":   packageVars(appCtx.Settings.Packages),
			"parameters": params,
		}
		logger := appCtx.Logger.With().Str("workflow", wf.Id).Str("job", job.Id).Logger()
		leaves, halted, err := workflows.RunWithHalts(*wf, registry, vars, logger)
		if err != nil {
			return failedResult(backend, job, wf.Id, err, logger)
		}
		// The outputs mapping below needs exactly one finished run to
		// resolve against: a halt leaves none, and a fork (pkg:find_each and
		// the like) leaves several with no defined way to pick "the" one.
		switch {
		case len(leaves) == 0:
			return model.Error(fmt.Sprintf("workflow %q halted without a result at step %q", wf.Id, halted[0]))
		case len(leaves) > 1:
			return model.Error(fmt.Sprintf(
				"workflow %q produced %d parallel results, expected exactly 1 - job-wrapped workflows must not fork", wf.Id, len(leaves)))
		}

		if err := writeOutputs(backend, job, leaves[0], def); err != nil {
			return model.Error(fmt.Sprintf("writing outputs: %v", err))
		}

		// This PartialJob has no progressDetails fan-out (no intermediate
		// progress, s. concept) - it's atomic, either fully done or not, so
		// it reports a single +1 once. UpdatePartialJob carries that through
		// to the Job's own current as well, so there is nothing to report
		// separately.
		if err := backend.UpdatePartialJob(partialJob.Id, 1); err != nil {
			return model.Error(fmt.Sprintf("updating partial job progress: %v", err))
		}

		return model.Success()
	}}, nil
}

// failedResult is the JobResult for a workflow that failed. A structured
// flow:fail (s. workflows.Failure) is written as the Job output "failure"
// and its detail alone becomes the Job's error, since that is what the
// caller is shown; the full error, with the step that failed, goes to the
// log instead.
func failedResult(backend jobs.Backend, job *model.Job, workflowId string, err error, logger zerolog.Logger) model.JobResult {
	var failure workflows.Failure
	if !errors.As(err, &failure) || failure.Status == 0 {
		return model.Error(fmt.Sprintf("workflow %q failed: %v", workflowId, err))
	}

	output := jobs.FailureOutput(failure.Status, failure.Type, failure.Detail)
	if setErr := backend.SetOutput(job.Id, "failure", output); setErr != nil {
		return model.Error(fmt.Sprintf("workflow %q failed: %v (writing the failure output: %v)", workflowId, err, setErr))
	}
	logger.Info().Err(err).Int("status", failure.Status).Msg("workflow failed with a structured failure")
	return model.Error(failure.Detail)
}

// resolveParams implements the two input-mapping modes from the concept:
// implicit (Def.Parameters absent - Job.Inputs mapped onto the Workflow's
// declared params by field name) or explicit (Def.Parameters present -
// every param comes from there, templated, nothing auto-filled from
// Inputs).
func resolveParams(appCtx *app.AppContext, def *app.JobDefinition, wf *workflows.Workflow, job *model.Job) (map[string]any, error) {
	if len(def.Parameters) == 0 {
		return resolveImplicitParams(wf, job)
	}
	return resolveExplicitParams(appCtx, def, wf, job)
}

func resolveImplicitParams(wf *workflows.Workflow, job *model.Job) (map[string]any, error) {
	return applyParamDefaults(wf, job.Inputs)
}

// resolveExplicitParams resolves Def.Parameters as workflow-style
// ${...} template expressions against packages/parent/env (s. parentVars).
func resolveExplicitParams(appCtx *app.AppContext, def *app.JobDefinition, wf *workflows.Workflow, job *model.Job) (map[string]any, error) {
	resolveVars := map[string]any{
		"packages": packageVars(appCtx.Settings.Packages),
		"parent":   parentVars(job),
		"env":      workflows.EnvVars(),
	}
	resolved, err := workflows.ResolveValue(map[string]any(def.Parameters), resolveVars)
	if err != nil {
		return nil, err
	}
	provided, _ := resolved.(map[string]any)
	// A mapping that resolves to null, such as a carried output no run has
	// produced yet, leaves the param to its default.
	maps.DeleteFunc(provided, func(_ string, value any) bool { return value == nil })
	return applyParamDefaults(wf, provided)
}

// applyParamDefaults fills in each declared param from provided if present,
// else its Default, erroring if a Required param ends up with neither -
// the same default/required rule as lib/workflows.ResolveParameters, but
// without the string-to-int/bool coercion that only makes sense for
// CLI-provided string overrides: provided here is already properly typed
// (straight from JSON Inputs, or from template resolution).
func applyParamDefaults(wf *workflows.Workflow, provided map[string]any) (map[string]any, error) {
	result := make(map[string]any, len(wf.Parameters))
	for _, param := range wf.Parameters {
		if v, ok := provided[param.Name]; ok {
			result[param.Name] = v
			continue
		}
		if param.Default != nil {
			result[param.Name] = param.Default
			continue
		}
		if param.Required {
			return nil, fmt.Errorf("missing required parameter %q", param.Name)
		}
	}
	return result, nil
}

// parentVars exposes the Job a PartialJob belongs to (s.
// PartialJob.PartOf) to both of a JobDefinition's template mappings. There
// is no separate "parent job" to look up: every part of a Job is a
// PartialJob of the very same Job, so parent is that Job.
//
//   - parent.id is the Job's id, the one thing a workflow cannot work out
//     for itself and what it needs to name the Job it runs as.
//   - parent.inputs are the Job's Inputs. An explicit mapping stops them
//     being auto-filled by name (s. resolveParams), and this is how it
//     picks out the ones it does want. A Job that carries outputs finds
//     its predecessor's under parent.inputs._previous (s. inputValues).
//   - parent.outputs is the Job's Outputs, i.e. whatever an earlier
//     PartialJob of it already wrote. Distinct from a workflow's own
//     ${outputs.<step>}, which are the current run's step outputs.
//   - parent.status is the Job's status as it stands, derived rather than
//     stored (s. BaseJob.GetStatus), and parent.errors is what its parts
//     have failed with so far. A cleanup PartialJob is where these earn
//     their keep: it runs whether the Job succeeded or failed
//     (s. lib/jobs.forceFail), and this is how it can tell which.
//
// errors is a list, and lookupPath only descends into objects, so it is
// reachable as a whole ${parent.errors} - handing a job:push input the
// real list - but an individual entry is not. Embedded in a longer string
// it stringifies as "[first second]", which is why errorsString exists
// alongside it: the same errors as one piece of text, empty when there are
// none.
//
// errorsSeparator is deliberately not a comma or a newline. A single error
// already contains both - a failing cmd:exec carries the tail of its own
// output (s. actions.CmdExecAction) - so a separator has to be something
// that does not otherwise occur if the joined text is to be split back
// apart by whatever reads it.
func parentVars(job *model.Job) map[string]any {
	return map[string]any{
		"id":           job.Id,
		"inputs":       inputValues(job),
		"outputs":      outputValues(job.Outputs),
		"status":       string(job.GetStatus()),
		"errors":       job.Errors,
		"errorsString": strings.Join(job.Errors, errorsSeparator),
	}
}

const errorsSeparator = ";;;"

// writeOutputs resolves the JobDefinition's output mapping and writes the
// result into the shared Job's Outputs.
//
// The mapping sees the finished run's own vars (packages, params, and the
// step outputs under ${outputs.<step>}) plus the same ${parent...} the
// input mapping had, so both mappings of one definition are written against
// the same vocabulary. parent is layered on a copy: leafVars belongs to the
// run that produced it, and this is not the place to alter it.
func writeOutputs(backend jobs.Backend, job *model.Job, leafVars map[string]any, def *app.JobDefinition) error {
	if len(def.Outputs) == 0 {
		return nil
	}

	resolveVars := make(map[string]any, len(leafVars)+1)
	for key, value := range leafVars {
		resolveVars[key] = value
	}
	resolveVars["parent"] = parentVars(job)

	resolved, err := workflows.ResolveValue(map[string]any(def.Outputs), resolveVars)
	if err != nil {
		return err
	}
	outputs, _ := resolved.(map[string]any)
	for key, value := range outputs {
		if err := backend.SetOutput(job.Id, key, model.OutputValue{Value: value}); err != nil {
			return err
		}
	}
	return nil
}

// inputValues is the Job's Inputs as templates see them. A Job that
// carries outputs always finds the whole of inputs._previous there, with a
// null for whatever no earlier run carried: the first run of a kind has no
// predecessor (s. lib/jobs.Backend.GetRunState), and a mapping written for
// the ones after it must not fail it. The carried outputs are the
// predecessor's Job.Outputs as stored, unwrapped like parent.outputs.
func inputValues(job *model.Job) map[string]any {
	if job.CarryOutputs == nil || len(*job.CarryOutputs) == 0 {
		return job.Inputs
	}

	stored, _ := job.Inputs["_previous"].(map[string]any)
	storedOutputs, _ := stored["outputs"].(map[string]any)
	outputs := outputValues(storedOutputs)
	for _, key := range *job.CarryOutputs {
		if _, ok := outputs[key]; !ok {
			outputs[key] = nil
		}
	}

	inputs := make(map[string]any, len(job.Inputs)+1)
	maps.Copy(inputs, job.Inputs)
	inputs["_previous"] = map[string]any{
		"jobId":      stored["jobId"],
		"finishedAt": stored["finishedAt"],
		"outputs":    outputs,
	}
	return inputs
}

// outputValues strips OutputValue down to its .Value for ${parent...}
// template resolution - the wrapper type is an implementation detail of
// how Job.Outputs is stored, not something a template author should need
// to know about.
//
// Job.Outputs is an opaque map the backend round-trips through JSON, so an
// entry written as a model.OutputValue arrives as a generic map with a
// "value" key rather than as the struct - anything that doesn't carry the
// wrapper is passed through as-is.
func outputValues(outputs map[string]any) map[string]any {
	result := make(map[string]any, len(outputs))
	for k, v := range outputs {
		switch value := v.(type) {
		case model.OutputValue:
			result[k] = value.Value
		case map[string]any:
			if inner, ok := value["value"]; ok {
				result[k] = inner
				continue
			}
			result[k] = v
		default:
			result[k] = v
		}
	}
	return result
}
