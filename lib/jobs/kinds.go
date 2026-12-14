package jobs

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/ldproxy/xtralink/model"
	"github.com/rs/zerolog"
)

// KindDefaults is what a processor registers for a kind it processes (s.
// Backend.RegisterKind), so that every Job of that kind gets them on push,
// whichever process pushed it and whether or not that process knows the
// kind's job definition.
type KindDefaults struct {
	Partials     []string          `json:"partials"`
	Exclusive    *bool             `json:"exclusive"`
	OnConflict   *model.OnConflict `json:"onConflict"`
	CarryOutputs *[]string         `json:"carryOutputs"`
	ExclusiveKey *string           `json:"exclusiveKey"`
}

type kindGetter func(kind string) (*KindDefaults, error)

// ApplyKindDefaults fills what job leaves unset from the defaults getKind
// returns for its kind: the exclusive fields, and its Partials if it has
// none. Follow-ups get the exclusive fields of their own kind, but never
// implied partials: a follow-up is pushed with exactly the partials it
// lists. A kind getKind returns nil for leaves its Job as it is.
func ApplyKindDefaults(job *model.Job, getKind func(kind string) (*KindDefaults, error)) error {
	return applyKindDefaults(job, getKind, true)
}

func applyFollowUpDefaults(job *model.Job, getKind kindGetter) error {
	return applyKindDefaults(job, getKind, false)
}

func applyKindDefaults(job *model.Job, getKind kindGetter, withPartials bool) error {
	defaults, err := getKind(job.Kind)
	if err != nil {
		return fmt.Errorf("reading registered defaults of %s: %w", job.Kind, err)
	}
	if defaults != nil {
		if job.Exclusive == nil && defaults.Exclusive != nil {
			exclusive := *defaults.Exclusive
			job.Exclusive = &exclusive
		}
		if job.OnConflict == nil && defaults.OnConflict != nil {
			onConflict := *defaults.OnConflict
			job.OnConflict = &onConflict
		}
		if job.CarryOutputs == nil && defaults.CarryOutputs != nil {
			carryOutputs := slices.Clone(*defaults.CarryOutputs)
			job.CarryOutputs = &carryOutputs
		}
		if job.ExclusiveKey == nil && defaults.ExclusiveKey != nil {
			exclusiveKey := *defaults.ExclusiveKey
			job.ExclusiveKey = &exclusiveKey
		}
		if withPartials && len(job.Partials) == 0 {
			job.Partials = slices.Clone(defaults.Partials)
		}
	}
	for i := range job.FollowUps {
		if err := applyFollowUpDefaults(&job.FollowUps[i], getKind); err != nil {
			return err
		}
	}
	return nil
}

// prepareJob is the part of PushJob both backends share: the registry fills
// the Job, then the result is validated, so a registered exclusive kind can
// carry outputs the pusher never mentioned, and its exclusive key is
// resolved, so every pusher arrives at the same slot.
func prepareJob(logger zerolog.Logger, job *model.Job, getKind kindGetter, asFollowUp bool) error {
	if err := applyKindDefaults(job, getKind, !asFollowUp); err != nil {
		return err
	}
	if err := ValidateJob(job); err != nil {
		return err
	}
	if err := resolveExclusiveKey(job); err != nil {
		return err
	}
	warnIfNothingRuns(logger, job)
	return nil
}

// warnIfNothingRuns flags a Job no processor can ever take: it is accepted
// and then just waits until its TTL, which looks exactly like a queue
// nobody is working.
func warnIfNothingRuns(logger zerolog.Logger, job *model.Job) {
	if len(job.Partials) > 0 || job.Setup != nil || job.Cleanup != nil {
		return
	}
	logger.Warn().Str("job", job.Id).Str("kind", job.Kind).
		Msg("job has nothing to run: no partials, setup or cleanup, and no processor has registered its kind")
}

// warnIfKindRedefined reports two processors registering different
// defaults for one kind. The last one wins; which one that is depends on
// start order, so it is a configuration error worth seeing.
func warnIfKindRedefined(logger zerolog.Logger, kind string, previous, next *KindDefaults) {
	if previous == nil {
		return
	}
	previousJSON, _ := json.Marshal(previous)
	nextJSON, _ := json.Marshal(next)
	if string(previousJSON) == string(nextJSON) {
		return
	}
	logger.Warn().Str("kind", kind).RawJSON("previous", previousJSON).RawJSON("registered", nextJSON).
		Msg("kind registered with different defaults than before, replacing them")
}
