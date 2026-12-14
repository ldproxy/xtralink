package jobs

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/lib/jobs"
	"github.com/ldproxy/xtralink/model"
)

// PushRequest is everything a caller can decide about a Job it pushes,
// which is exactly what the generated model.JobConfiguration describes.
// Only Kind is required; every other field has a working zero value.
//
// A kind in Partials does not have to be one of this configuration's own
// job definitions: a Job can be composed partly of parts some other service
// processes, and only whoever runs a processor for a kind needs to know
// what it means. Nothing here can tell that apart from a typo, though, and
// a kind no processor ever registers leaves the Job waiting until its TTL.
type PushRequest struct {
	model.JobConfiguration
}

// Push builds a Job from req and pushes it onto the queue - fire and
// forget, it never waits for the Job to finish. The backend queues the
// Job's partials (s. lib/jobs.Backend.PushJob).
//
// The Job gets the defaults of its kind's JobDefinition, if this
// configuration has one (s. ApplyDefinitions). Whatever is still unset the
// queue fills from what the kind's processors registered, so a pusher
// without definitions works as well, once a processor has started.
func Push(appCtx *app.AppContext, req PushRequest) (*model.Job, error) {
	if req.Kind == "" {
		return nil, fmt.Errorf(`"kind" is required`)
	}

	job := jobs.NewJobFromConfiguration(req.JobConfiguration)
	if appCtx.Settings != nil {
		ApplyDefinitions(appCtx.Settings, &job)
	}
	if err := appCtx.Jobs.PushJob(&job); err != nil {
		return nil, fmt.Errorf("could not push job: %w", err)
	}

	return &job, nil
}

// ApplyDefinitions fills what job leaves unset from the JobDefinition of
// its kind, by the same rules the queue applies its registry with (s.
// lib/jobs.ApplyKindDefaults).
func ApplyDefinitions(settings *app.Settings, job *model.Job) {
	// Reading settings cannot fail, so neither can this.
	_ = jobs.ApplyKindDefaults(job, func(kind string) (*jobs.KindDefaults, error) {
		return KindDefaults(settings, kind), nil
	})
}

// KindDefaults is what the JobDefinition of kind gives every Job of that
// kind: exactly one PartialJob of the kind itself, and its exclusive
// fields. It is nil if settings has no definition for kind.
func KindDefaults(settings *app.Settings, kind string) *jobs.KindDefaults {
	def, _ := settings.GetJobDefinition(kind)
	if def == nil {
		return nil
	}
	defaults := &jobs.KindDefaults{
		Partials:   []string{def.Kind},
		Exclusive:  def.Exclusive,
		OnConflict: def.OnConflict,
	}
	if def.CarryOutputs != nil {
		carryOutputs := slices.Clone(def.CarryOutputs)
		defaults.CarryOutputs = &carryOutputs
	}
	if def.ExclusiveKey != "" {
		exclusiveKey := def.ExclusiveKey
		defaults.ExclusiveKey = &exclusiveKey
	}
	return defaults
}

// ParseInputs decodes a raw inputs JSON object, as typed on the command
// line, into the opaque map the model carries. An empty string stays nil
// (no inputs at all), rather than an empty map.
func ParseInputs(inputsRaw string) (map[string]any, error) {
	if inputsRaw == "" {
		return nil, nil
	}
	var inputs map[string]any
	if err := json.Unmarshal([]byte(inputsRaw), &inputs); err != nil {
		return nil, fmt.Errorf("inputs is not a valid json object: %s", inputsRaw)
	}
	return inputs, nil
}
