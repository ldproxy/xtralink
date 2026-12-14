package jobs

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ldproxy/xtralink/lib/workflows"
	"github.com/ldproxy/xtralink/model"
)

// An exclusive Job waits in its slot's waiting list until it holds the
// slot, and gives the slot up once it is settled (s. the backends' promote
// and onSettled). previousInput is the inputs key it finds the last
// successful run's carried outputs under (s. RunState).
const previousInput = "_previous"

// The slot of a Job with an exclusive key is named by the key, with a
// prefix no exclusive kind may start with (s. validateExclusiveKey), so a
// key never shares a slot with a kind.
const keySlotPrefix = "key:"

const maxExclusiveKeyBytes = 256

func isExclusive(job *model.Job) bool {
	return job.Exclusive != nil && *job.Exclusive
}

func hasExclusiveKey(job *model.Job) bool {
	return job.ExclusiveKey != nil
}

// slotOf names the slot an exclusive Job holds while it is active: its
// kind's, or its key's, which Jobs of different kinds can share.
func slotOf(job *model.Job) string {
	if hasExclusiveKey(job) {
		return keySlotPrefix + *job.ExclusiveKey
	}
	return job.Kind
}

// resolveExclusiveKey replaces job's exclusiveKey template with the key it
// resolves to against job's inputs. Its follow-ups keep their templates:
// they resolve their own when they are pushed, against their own inputs.
func resolveExclusiveKey(job *model.Job) error {
	if !hasExclusiveKey(job) {
		return nil
	}
	template := *job.ExclusiveKey
	resolved, err := workflows.ResolveValue(template, map[string]any{"inputs": job.Inputs})
	if err != nil {
		return fmt.Errorf("job %s: exclusiveKey %q: %w", job.Kind, template, err)
	}
	key, ok := resolved.(string)
	switch {
	case !ok:
		return fmt.Errorf("job %s: exclusiveKey %q resolves to %T, not a string", job.Kind, template, resolved)
	case key == "":
		return fmt.Errorf("job %s: exclusiveKey %q resolves to an empty string", job.Kind, template)
	case len(key) > maxExclusiveKeyBytes:
		return fmt.Errorf("job %s: exclusiveKey %q resolves to more than %d bytes", job.Kind, template, maxExclusiveKeyBytes)
	}
	job.ExclusiveKey = &key
	return nil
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
	case model.OnConflictfail:
		if !isExclusive(job) {
			return fmt.Errorf("job %s: onConflict fail requires exclusive", job.Kind)
		}
	default:
		return fmt.Errorf("job %s: unknown onConflict %q", job.Kind, *job.OnConflict)
	}
	if err := validateExclusiveKey(job); err != nil {
		return err
	}
	for i := range job.FollowUps {
		if err := ValidateJob(&job.FollowUps[i]); err != nil {
			return err
		}
	}
	return nil
}

// validateExclusiveKey rejects what a key slot cannot honour, and a kind
// slot that would be named like one. A key slot's waiting list can hold
// Jobs of different kinds, so neither run state, which belongs to a kind,
// nor a policy that picks among waiting Jobs applies.
func validateExclusiveKey(job *model.Job) error {
	if !hasExclusiveKey(job) {
		if isExclusive(job) && strings.HasPrefix(job.Kind, keySlotPrefix) {
			return fmt.Errorf("job %s: an exclusive kind must not start with %q, the slot of a key would share its name", job.Kind, keySlotPrefix)
		}
		return nil
	}
	if !isExclusive(job) {
		return fmt.Errorf("job %s: exclusiveKey requires exclusive", job.Kind)
	}
	if len(carriedOutputKeys(job)) > 0 {
		return fmt.Errorf("job %s: exclusiveKey and carryOutputs exclude each other", job.Kind)
	}
	switch onConflictOf(job) {
	case model.OnConflictqueue, model.OnConflictfail:
		return nil
	default:
		return fmt.Errorf("job %s: exclusiveKey requires onConflict queue or fail, not %s", job.Kind, *job.OnConflict)
	}
}

// rejectedStatus is the HTTP status of a Job refused because its slot is
// taken (s. OnConflictfail).
const rejectedStatus = 409

func slotSubject(job *model.Job) string {
	if hasExclusiveKey(job) {
		return fmt.Sprintf("exclusive key %q", *job.ExclusiveKey)
	}
	return fmt.Sprintf("exclusive kind %q", job.Kind)
}

// heldError is why a fail Job is refused a slot held by holder: a Job's id,
// a promoter's placeholder, or nothing if the slot was freed in between.
func heldError(job *model.Job, holder string) string {
	if holder == "" || strings.HasPrefix(holder, placeholderPrefix) {
		return slotSubject(job) + " is held"
	}
	return slotSubject(job) + " is held by job " + holder
}

func waitingJobsError(job *model.Job) string {
	return slotSubject(job) + " has waiting jobs"
}

// reject settles job as FAILED with reason without running any of it, not
// even its cleanup, which would run while another Job holds the slot.
func reject(job *model.Job, reason string) {
	now := nowMillis()
	job.Errors = append(job.Errors, reason)
	if job.Outputs == nil {
		job.Outputs = map[string]any{}
	}
	job.Outputs["failure"] = FailureOutput(rejectedStatus, "", reason)
	job.FinishedAt = now
	job.UpdatedAt = now
	if job.Cleanup != nil {
		job.Cleanup.Status = model.StatusDISMISSED
		job.Cleanup.FinishedAt = now
	}
	job.Status = job.GetStatus()
}

// chooseWaiting applies policy to a slot's waiting Jobs, oldest first: the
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
