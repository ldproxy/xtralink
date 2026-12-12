package jobs

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/lib/jobs"
	"github.com/ldproxy/xtralink/model"
	"github.com/rs/zerolog"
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
// configuration has one (s. ApplyDefinitions). In rpc client mode the
// server applies its own definitions as well (s. WithDefinitions), since
// the queue's owner is where the definitions live.
func Push(appCtx *app.AppContext, req PushRequest) (*model.Job, error) {
	if req.Kind == "" {
		return nil, fmt.Errorf(`"kind" is required`)
	}

	job := jobs.NewJobFromConfiguration(req.JobConfiguration)
	if appCtx.Settings != nil {
		ApplyDefinitions(appCtx.Settings, &job)
	}
	if !isRPCClient(appCtx.Settings) {
		warnIfNothingRuns(appCtx.Logger, &job)
	}
	if err := appCtx.Jobs.PushJob(&job); err != nil {
		return nil, fmt.Errorf("could not push job: %w", err)
	}

	return &job, nil
}

// ApplyDefinitions fills what job leaves unset from the JobDefinition of
// its kind: the exclusive fields, and - with no Partials - exactly one
// PartialJob of that same kind. Follow-ups get the exclusive fields of
// their own kind's definition, but never implied partials: a follow-up is
// pushed with exactly the partials it lists.
func ApplyDefinitions(settings *app.Settings, job *model.Job) {
	applyExclusiveDefaults(settings, job)
	if def, _ := settings.GetJobDefinition(job.Kind); def != nil && len(job.Partials) == 0 {
		job.Partials = []string{def.Kind}
	}
}

func applyExclusiveDefaults(settings *app.Settings, job *model.Job) {
	if def, _ := settings.GetJobDefinition(job.Kind); def != nil {
		if job.Exclusive == nil {
			job.Exclusive = def.Exclusive
		}
		if job.OnConflict == nil {
			job.OnConflict = def.OnConflict
		}
		if job.CarryOutputs == nil && def.CarryOutputs != nil {
			carryOutputs := slices.Clone(def.CarryOutputs)
			job.CarryOutputs = &carryOutputs
		}
	}
	for i := range job.FollowUps {
		applyExclusiveDefaults(settings, &job.FollowUps[i])
	}
}

// WithDefinitions returns backend with ApplyDefinitions run on every Job
// pushed through it - for a queue served over rpc, whose clients may not
// know the definitions of the kinds they push.
func WithDefinitions(backend jobs.Backend, settings *app.Settings, logger zerolog.Logger) jobs.Backend {
	return &definitionsBackend{Backend: backend, settings: settings, logger: logger}
}

type definitionsBackend struct {
	jobs.Backend
	settings *app.Settings
	logger   zerolog.Logger
}

func (b *definitionsBackend) PushJob(job *model.Job) error {
	ApplyDefinitions(b.settings, job)
	warnIfNothingRuns(b.logger, job)
	return b.Backend.PushJob(job)
}

// warnIfNothingRuns flags a Job no processor can ever take: it is accepted
// and then just waits until its TTL, which looks exactly like a queue
// nobody is working.
func warnIfNothingRuns(logger zerolog.Logger, job *model.Job) {
	if len(job.Partials) > 0 || job.Setup != nil || job.Cleanup != nil {
		return
	}
	logger.Warn().Str("job", job.Id).Str("kind", job.Kind).
		Msg("job has nothing to run: no partials, setup or cleanup, and no job definition for its kind")
}

func isRPCClient(settings *app.Settings) bool {
	return settings != nil && settings.General.Queue == "rpc" && settings.General.RPC.IsClient()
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
