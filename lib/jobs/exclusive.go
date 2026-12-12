package jobs

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ldproxy/xtralink/model"
)

// An exclusive Job waits in its kind's waiting list until it holds the
// kind's slot, and gives the slot up once it is settled (s. the backends'
// promote and onSettled). previousInput is the inputs key it finds the last
// successful run's carried outputs under (s. RunState).
const previousInput = "_previous"

func isExclusive(job *model.Job) bool {
	return job.Exclusive != nil && *job.Exclusive
}

func carriedOutputKeys(job *model.Job) []string {
	if job.CarryOutputs == nil {
		return nil
	}
	return *job.CarryOutputs
}

func onConflictOf(job *model.Job) model.OnConflict {
	if job == nil || job.OnConflict == nil {
		return model.OnConflictqueue
	}
	return *job.OnConflict
}

// ValidateJob rejects what a backend must never store: inputs that claim
// the reserved previousInput, carried outputs with no slot to carry them
// from one run to the next, and an onConflict nobody handles. Follow-ups
// are checked with their Job, since by the time one is pushed nobody is
// left to report an error to.
func ValidateJob(job *model.Job) error {
	if _, ok := job.Inputs[previousInput]; ok {
		return fmt.Errorf("job %s: inputs.%s is reserved", job.Kind, previousInput)
	}
	if len(carriedOutputKeys(job)) > 0 && !isExclusive(job) {
		return fmt.Errorf("job %s: carryOutputs requires exclusive", job.Kind)
	}
	switch onConflictOf(job) {
	case model.OnConflictqueue, model.OnConflictskipNew, model.OnConflictskipWaiting:
	default:
		return fmt.Errorf("job %s: unknown onConflict %q", job.Kind, *job.OnConflict)
	}
	for i := range job.FollowUps {
		if err := ValidateJob(&job.FollowUps[i]); err != nil {
			return err
		}
	}
	return nil
}

// chooseWaiting applies policy to a kind's waiting Jobs, oldest first: the
// one to promote, and the ones it supersedes.
func chooseWaiting(policy model.OnConflict, waiting []string) (chosen string, superseded []string) {
	switch policy {
	case model.OnConflictskipNew:
		return waiting[0], slices.Clone(waiting[1:])
	case model.OnConflictskipWaiting:
		last := len(waiting) - 1
		return waiting[last], slices.Clone(waiting[:last])
	default:
		return waiting[0], nil
	}
}

func supersededError(chosenID string) string {
	return "superseded by " + chosenID
}

// newRunState is what a successful job leaves for the next run of its kind:
// the outputs it was configured to carry, as far as it wrote them.
func newRunState(job *model.Job) *model.RunState {
	outputs := map[string]any{}
	for _, key := range carriedOutputKeys(job) {
		if value, ok := job.Outputs[key]; ok {
			outputs[key] = value
		}
	}
	return &model.RunState{JobId: job.Id, FinishedAt: job.FinishedAt, Outputs: outputs}
}

// withPrevious returns inputs plus the run state under previousInput, as a
// copy: inputs may be shared with whoever pushed the Job.
func withPrevious(inputs map[string]any, state *model.RunState) map[string]any {
	result := make(map[string]any, len(inputs)+1)
	for key, value := range inputs {
		result[key] = value
	}
	result[previousInput] = map[string]any{
		"jobId":      state.JobId,
		"finishedAt": state.FinishedAt,
		"outputs":    state.Outputs,
	}
	return result
}

// A promoter holds the slot under a placeholder until it knows which Job
// gets it. The placeholder carries when it was set, so the sweep can tell
// a promoter that is still working from one that crashed.
const placeholderPrefix = "promoting:"

func newPlaceholder() string {
	return placeholderPrefix + strconv.FormatInt(nowMillis(), 10)
}

func placeholderOlderThan(holder string, age time.Duration) bool {
	setAt, err := strconv.ParseInt(strings.TrimPrefix(holder, placeholderPrefix), 10, 64)
	return err == nil && nowMillis()-setAt > age.Milliseconds()
}

// staleHolder reports whether the sweep may release a slot held by holder,
// whose Job (nil if it is gone) reads job. A settled holder normally
// releases the slot itself, in the same call that settled it, so the sweep
// leaves it the interval to do so: freeing it under a release still in
// progress would let that release delete the slot of the next holder.
func staleHolder(holder string, job *model.Job, interval time.Duration) bool {
	if strings.HasPrefix(holder, placeholderPrefix) {
		return placeholderOlderThan(holder, interval)
	}
	if job == nil {
		return true
	}
	return IsSettled(job) && nowMillis()-settledAt(job) > interval.Milliseconds()
}

func settledAt(job *model.Job) int64 {
	if job.Cleanup != nil {
		return max(job.FinishedAt, job.Cleanup.FinishedAt)
	}
	return job.FinishedAt
}
