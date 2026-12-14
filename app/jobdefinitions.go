package app

import (
	"fmt"
	"time"

	"github.com/ldproxy/xtralink/lib/workflows"
	"github.com/ldproxy/xtralink/model"
)

// JobDefinition is a Processor definition for one PartialJob kind, wrapping
// a single Workflow run - a flat, reusable registry entry, not a
// pre-declared multi-part pipeline. Configured under the .xtralink.yml
// "jobs:" key.
//
// A Job's actual pipeline shape (which PartialJobs it has, in what order
// or parallelism) is decided by the Job itself when it is pushed
// (s. model.JobConfiguration.Sequential and model.PartialJob.Sequence),
// either as a single-PartialJob Job (`job push <kind>`, the Kind used
// directly for both the Job and its one PartialJob) or as an ad-hoc
// multi-part Job composed from several JobDefinitions (the job:push
// workflow action's `partials:` list).
type JobDefinition struct {
	// Kind is the PartialJob kind this definition handles - what `job push`,
	// `job process` and `partials[].kind` reference, and what the Runner
	// matches a queued PartialJob against (s. lib/jobs.Runner.processor).
	// Unique across every entry under jobs:, a flat namespace like
	// PartialJob.Kind has always been.
	//
	// It is a kind rather than an id on purpose: an id would suggest the
	// uuid `job get`/`job status` take, and this is a dispatch key.
	Kind string `yaml:"kind"`
	// Workflow is the id of a Workflow declared under workflows:.
	Workflow string `yaml:"workflow"`
	// Parameters, if present, is an explicit input mapping (template
	// expressions): every one of the Workflow's required params without a
	// default must appear here, checked at config load. If absent, the
	// Job's Inputs are mapped automatically by field name onto the
	// Workflow's declared params instead, which only the pushed Job can
	// satisfy.
	Parameters map[string]any `yaml:"parameters,omitempty"`
	// Outputs is an explicit output mapping: keys become entries in the
	// shared Job's Outputs, values are template expressions resolved
	// against the finished Workflow run's own vars tree.
	Outputs map[string]any `yaml:"outputs,omitempty"`
	// OrphanTimeout is how long a taken PartialJob of this kind may go
	// without an update before another Runner reclaims it, as a duration
	// string ("10m"). The Runner running it refreshes it every
	// lib/jobs.Runner.HeartbeatInterval, so only a dead executor's work is
	// reclaimed. Unset means lib/jobs.DefaultOrphanTimeout, a negative
	// duration ("-1s") never reclaims.
	OrphanTimeout time.Duration `yaml:"orphanTimeout,omitempty"`
	// Exclusive, OnConflict, CarryOutputs and ExclusiveKey are applied to a
	// Job of this kind whose push leaves them unset (s.
	// model.JobConfiguration), so every Job of the kind agrees on them.
	Exclusive    *bool             `yaml:"exclusive,omitempty"`
	OnConflict   *model.OnConflict `yaml:"onConflict,omitempty"`
	CarryOutputs []string          `yaml:"carryOutputs,omitempty"`
	ExclusiveKey string            `yaml:"exclusiveKey,omitempty"`
}

// GetJobDefinition finds the JobDefinition for kind - the PartialJob.Kind a
// WorkflowJobProcessor is asked to process, or the Kind of a
// single-PartialJob Job pushed directly via `job push <kind>`.
func (s *Settings) GetJobDefinition(kind string) (*JobDefinition, error) {
	for i := range s.JobDefinitions {
		if s.JobDefinitions[i].Kind == kind {
			return &s.JobDefinitions[i], nil
		}
	}
	return nil, fmt.Errorf("job definition for kind %q not found", kind)
}

// validateJobDefinitions checks only what Settings itself can verify
// (kind uniqueness, a referenced workflow actually exists, an explicit
// parameters mapping covers the workflow's required params) - same split
// as validateWorkflows: anything needing the Action registry is deferred
// to app/workflows, just like Validate() already does for plain workflows.
func validateJobDefinitions(settings *Settings) error {
	seenKinds := map[string]bool{}

	for i, def := range settings.JobDefinitions {
		if def.Kind == "" {
			return fmt.Errorf("jobs[%d].kind is required", i)
		}
		if seenKinds[def.Kind] {
			return fmt.Errorf("jobs[%d]: duplicate kind %q", i, def.Kind)
		}
		seenKinds[def.Kind] = true

		if def.Workflow == "" {
			return fmt.Errorf("jobs[%d] (%s): workflow is required", i, def.Kind)
		}
		if !settings.HasWorkflow(def.Workflow) {
			return fmt.Errorf("jobs[%d] (%s): references unknown workflow %q", i, def.Kind, def.Workflow)
		}
		if err := workflows.CheckTemplates(map[string]any(def.Parameters)); err != nil {
			return fmt.Errorf("jobs[%d] (%s): parameters: %w", i, def.Kind, err)
		}
		if err := checkRequiredParamsMapped(settings, def); err != nil {
			return fmt.Errorf("jobs[%d] (%s): %w", i, def.Kind, err)
		}
		if err := workflows.CheckTemplates(map[string]any(def.Outputs)); err != nil {
			return fmt.Errorf("jobs[%d] (%s): outputs: %w", i, def.Kind, err)
		}
		if err := validateExclusiveFields(def); err != nil {
			return fmt.Errorf("jobs[%d] (%s): %w", i, def.Kind, err)
		}
	}

	return nil
}

// checkRequiredParamsMapped applies only to an explicit parameters mapping:
// without one the Job's Inputs fill the params by name, and those are not
// known until the Job is pushed.
func checkRequiredParamsMapped(settings *Settings, def JobDefinition) error {
	if len(def.Parameters) == 0 {
		return nil
	}
	wf, err := settings.GetWorkflow(def.Workflow)
	if err != nil {
		return err
	}
	for _, param := range wf.Parameters {
		if _, mapped := def.Parameters[param.Name]; mapped || !param.Required || param.Default != nil {
			continue
		}
		return fmt.Errorf("parameters: workflow %q requires parameter %q, which is not mapped", wf.Id, param.Name)
	}
	return nil
}

// validateExclusiveFields applies lib/jobs.ValidateJob's rules for the
// exclusive fields at config load, where a mistake is still the author's
// to fix.
func validateExclusiveFields(def JobDefinition) error {
	exclusive := def.Exclusive != nil && *def.Exclusive
	if len(def.CarryOutputs) > 0 && !exclusive {
		return fmt.Errorf("carryOutputs requires exclusive")
	}
	onConflict := model.OnConflictqueue
	if def.OnConflict != nil {
		onConflict = *def.OnConflict
	}
	switch onConflict {
	case model.OnConflictqueue, model.OnConflictskipNew, model.OnConflictskipWaiting:
	case model.OnConflictfail:
		if !exclusive {
			return fmt.Errorf("onConflict fail requires exclusive")
		}
	default:
		return fmt.Errorf("unknown onConflict %q", onConflict)
	}

	if def.ExclusiveKey == "" {
		return nil
	}
	if !exclusive {
		return fmt.Errorf("exclusiveKey requires exclusive")
	}
	if len(def.CarryOutputs) > 0 {
		return fmt.Errorf("exclusiveKey and carryOutputs exclude each other")
	}
	if onConflict != model.OnConflictqueue && onConflict != model.OnConflictfail {
		return fmt.Errorf("exclusiveKey requires onConflict queue or fail, not %s", onConflict)
	}
	if err := workflows.CheckTemplates(def.ExclusiveKey); err != nil {
		return fmt.Errorf("exclusiveKey: %w", err)
	}
	return nil
}
