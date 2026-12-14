package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ldproxy/xtralink/model"
	"github.com/rs/zerolog"
)

// MemoryBackend implements Backend entirely in memory, guarded by a single
// mutex - the "local" queue from app.GeneralConfig, recommended only for
// single-node setups (state is lost on restart, and separate processes
// never see each other's jobs). It shares no code with RedisBackend (s. its
// doc comment): the two have nothing in common beyond the Backend interface
// itself, so there is no template-method base class between them.
//
// Because every method below serializes on b.mu for its entire body, the
// SETNX-style "claim the right to finalize" dance RedisBackend needs in
// finalizeIfDone (guarding against two different *processes* racing) has no
// equivalent here - two goroutines can never both observe "not yet
// finished" before either writes, since the mutex already makes that
// impossible.
type MemoryBackend struct {
	mu sync.Mutex

	subscribers map[*subscriber]bool

	partial   map[string]*model.PartialJob
	jobs      map[string]*model.Job
	listeners map[string]JobListener

	// queues[type][priority] holds partial job IDs waiting to run. Index 0
	// is the oldest fresh push (LPush-equivalent: prepend), the last index
	// is the next one Take() pops (LMove RIGHT-equivalent: remove from the
	// end) - mirrors RedisBackend's per-(type,priority) list semantics
	// exactly, including untake's "goes straight to the front of the line"
	// behavior (RPush-equivalent: append at the end, i.e. next to be
	// popped).
	queues map[string]map[int][]string

	taken  map[string]bool
	failed []string

	// slots[slot] holds the id of the exclusive Job that holds that slot
	// (s. slotOf), waiting[slot] the ids of those waiting for it, oldest
	// first, and runStates[kind] what the last successful run of a kind
	// carried.
	slots     map[string]string
	waiting   map[string][]string
	runStates map[string]*model.RunState

	kinds map[string]*KindDefaults

	// Logger receives debug/trace output about setup, cleanup, sequence
	// and followUps decisions. Defaults to a no-op logger.
	Logger zerolog.Logger
}

func NewMemoryBackend() *MemoryBackend {
	return &MemoryBackend{
		partial:   map[string]*model.PartialJob{},
		jobs:      map[string]*model.Job{},
		queues:    map[string]map[int][]string{},
		taken:     map[string]bool{},
		listeners: map[string]JobListener{},
		slots:     map[string]string{},
		waiting:   map[string][]string{},
		runStates: map[string]*model.RunState{},
		kinds:     map[string]*KindDefaults{},
		Logger:    zerolog.Nop(),
	}
}

func (b *MemoryBackend) IsEnabled() bool { return true }

// cloneJob/clonePartialJob round-trip through JSON, the same serialize/
// deserialize boundary RedisBackend gets for free from actually being a
// separate process - every value stored in or read out of the maps is a
// full copy, so a caller mutating what Get.../Take returns can never
// corrupt this backend's internal state (or vice versa) without going
// through its methods. Marshal/Unmarshal of a well-formed Job/PartialJob
// value can't fail, so the errors are deliberately swallowed here.
func cloneJob(j *model.Job) *model.Job {
	if j == nil {
		return nil
	}
	raw, _ := json.Marshal(j)
	var out model.Job
	_ = json.Unmarshal(raw, &out)
	return &out
}

func clonePartialJob(p *model.PartialJob) *model.PartialJob {
	if p == nil {
		return nil
	}
	raw, _ := json.Marshal(p)
	var out model.PartialJob
	_ = json.Unmarshal(raw, &out)
	return &out
}

func cloneRunState(s *model.RunState) *model.RunState {
	if s == nil {
		return nil
	}
	raw, _ := json.Marshal(s)
	var out model.RunState
	_ = json.Unmarshal(raw, &out)
	return &out
}

func cloneKindDefaults(d *KindDefaults) *KindDefaults {
	if d == nil {
		return nil
	}
	raw, _ := json.Marshal(d)
	var out KindDefaults
	_ = json.Unmarshal(raw, &out)
	return &out
}

func (b *MemoryBackend) PushJob(job *model.Job) error {
	return b.PushJobListen(job, NoopJobListener{})
}

func (b *MemoryBackend) PushJobListen(job *model.Job, onProgress JobListener) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if err := prepareJob(b.Logger, job, b.getKindLocked, false); err != nil {
		return err
	}
	return b.pushJobLocked(job, onProgress)
}

func (b *MemoryBackend) pushJobLocked(job *model.Job, onProgress JobListener) error {
	if onConflictOf(job) == model.OnConflictfail {
		return b.pushOrRejectLocked(job, onProgress)
	}
	stored := b.storeLocked(job, onProgress)
	if isExclusive(stored) {
		slot := slotOf(stored)
		b.waiting[slot] = append(b.waiting[slot], stored.Id)
		return b.promoteLocked(slot)
	}
	return b.startLocked(stored)
}

func (b *MemoryBackend) storeLocked(job *model.Job, onProgress JobListener) *model.Job {
	stored := cloneJob(job)
	b.jobs[job.Id] = stored
	b.listeners[job.Id] = onProgress

	onProgress.OnProgress(*cloneJob(job))
	logJobPushed(b.Logger, job)
	return stored
}

// pushOrRejectLocked mirrors RedisBackend.pushOrReject.
func (b *MemoryBackend) pushOrRejectLocked(job *model.Job, onProgress JobListener) error {
	slot := slotOf(job)
	if holder, held := b.slots[slot]; held {
		b.pushRejectedLocked(job, heldError(job, holder), onProgress)
		return nil
	}
	if len(b.waiting[slot]) > 0 {
		b.pushRejectedLocked(job, waitingJobsError(job), onProgress)
		return b.promoteLocked(slot)
	}

	stored := b.storeLocked(job, onProgress)
	b.slots[slot] = stored.Id
	logJobPromoted(b.Logger, stored, 0)
	return b.startLocked(stored)
}

func (b *MemoryBackend) pushRejectedLocked(job *model.Job, reason string, onProgress JobListener) {
	reject(job, reason)
	b.storeLocked(job, onProgress)
	logJobFinished(b.Logger, job, "exclusive job rejected")
}

// startLocked queues what job runs first (s. Backend.PushJob). job must be
// the stored Job.
func (b *MemoryBackend) startLocked(job *model.Job) error {
	if job.Setup != nil {
		return b.pushPartialJobLocked(job.Setup, false)
	}
	return b.queuePartialsLocked(job)
}

// promoteLocked mirrors RedisBackend.promote. The mutex does what the
// placeholder does there: nobody can push or cancel between choosing a
// waiting Job and handing it the slot.
func (b *MemoryBackend) promoteLocked(slot string) error {
	if _, held := b.slots[slot]; held {
		return nil
	}
	waiting := slices.DeleteFunc(b.waiting[slot], func(id string) bool { return b.jobs[id] == nil })
	if len(waiting) == 0 {
		delete(b.waiting, slot)
		return nil
	}

	chosen, superseded := chooseWaiting(onConflictOf(b.jobs[waiting[len(waiting)-1]]), waiting)
	b.waiting[slot] = slices.DeleteFunc(waiting, func(id string) bool {
		return id == chosen || slices.Contains(superseded, id)
	})
	for _, id := range superseded {
		b.dismissWaitingLocked(b.jobs[id], supersededError(chosen))
	}

	job := b.jobs[chosen]
	b.slots[slot] = chosen
	if state := b.runStates[job.Kind]; state != nil && len(carriedOutputKeys(job)) > 0 {
		job.Inputs = withPrevious(job.Inputs, cloneRunState(state))
	}
	logJobPromoted(b.Logger, job, len(superseded))
	return b.startLocked(job)
}

// dismissWaitingLocked settles a Job that never held its slot. Nothing of
// it ever ran, so there is nothing to clean up either: its cleanup is
// dismissed with it.
func (b *MemoryBackend) dismissWaitingLocked(job *model.Job, reason string) {
	now := nowMillis()
	job.Status = model.StatusDISMISSED
	if reason != "" {
		job.Errors = append(job.Errors, reason)
	}
	job.FinishedAt = now
	job.UpdatedAt = now
	if job.Cleanup != nil {
		job.Cleanup.Status = model.StatusDISMISSED
		job.Cleanup.FinishedAt = now
	}
	logJobFinished(b.Logger, job, "waiting job dismissed")

	if listener := b.listeners[job.Id]; listener != nil {
		listener.OnProgress(*cloneJob(job))
	}
}

// onSettledLocked mirrors RedisBackend.onSettled.
func (b *MemoryBackend) onSettledLocked(job *model.Job, followUps bool) error {
	if isExclusive(job) {
		if job.GetStatus() == model.StatusSUCCESSFUL && len(carriedOutputKeys(job)) > 0 {
			b.runStates[job.Kind] = cloneRunState(newRunState(job))
		}
		if slot := slotOf(job); b.slots[slot] == job.Id {
			delete(b.slots, slot)
			if err := b.promoteLocked(slot); err != nil {
				return err
			}
		}
	}
	if !followUps {
		return nil
	}
	return b.pushFollowUpsLocked(job)
}

// queuePartialsLocked mirrors RedisBackend.queuePartials. job must be the
// stored Job, since queueing grows its total and registers sequence slots.
func (b *MemoryBackend) queuePartialsLocked(job *model.Job) error {
	partialJobs := newPartialJobs(job)
	if len(partialJobs) == 0 {
		return nil
	}

	job.Init(len(partialJobs))
	for _, partialJob := range partialJobs {
		if err := b.pushPartialJobLocked(partialJob, false); err != nil {
			return err
		}
	}
	return nil
}

func (b *MemoryBackend) PushPartialJob(partialJob *model.PartialJob, untake bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.pushPartialJobLocked(partialJob, untake)
}

// pushPartialJobLocked with untake re-queues a taken PartialJob, and only a
// taken one (s. RedisBackend.PushPartialJob).
func (b *MemoryBackend) pushPartialJobLocked(partialJob *model.PartialJob, untake bool) error {
	if !untake {
		return b.enqueueLocked(partialJob, false)
	}

	stored := b.partial[partialJob.Id]
	if !b.taken[partialJob.Id] || stored == nil || !sameTake(stored, partialJob) {
		logStaleRequeue(b.Logger, partialJob.Id)
		return nil
	}
	delete(b.taken, partialJob.Id)
	// The stored copy, not the caller's: it carries the progress reported
	// since the caller read it.
	return b.enqueueLocked(stored, true)
}

// enqueueLocked stores partialJob and puts it into its queue. A requeue goes
// to the front of the line and keeps the Sequence slot it registered at its
// original push.
func (b *MemoryBackend) enqueueLocked(partialJob *model.PartialJob, requeue bool) error {
	stored := clonePartialJob(partialJob)
	b.partial[stored.Id] = stored

	// Only a fresh push registers a Sequence slot - a requeue is of a
	// PartialJob already counted once at its original push, incrementing
	// again would double-count it.
	if !requeue && stored.PartOf != "" {
		if job := b.jobs[stored.PartOf]; job != nil && job.Sequence != nil && !isSetupOrCleanup(job, stored.Id) {
			next := job.Sequence.Remaining
			stored.Sequence = &next
			job.Sequence.Remaining++
			b.Logger.Trace().Str("job", job.Id).Str("partialJob", stored.Id).Int("sequence", next).Msg("sequence slot registered")
		}
	}

	byPriority := b.queues[stored.Kind]
	if byPriority == nil {
		byPriority = map[int][]string{}
		b.queues[stored.Kind] = byPriority
	}

	if requeue {
		byPriority[stored.Priority] = append(byPriority[stored.Priority], stored.Id)
	} else {
		byPriority[stored.Priority] = append([]string{stored.Id}, byPriority[stored.Priority]...)
	}
	b.notifyWorkLocked()
	return nil
}

// Take scans partialJobType's queue, highest priority first, for the first
// PartialJob whose sequence gate is currently open (s.
// sequenceReadyLocked) - almost always just the very next one, unless its
// parent Job has Parallel=false and it isn't its Sequence's turn yet, in
// which case it is skipped in favor of a later (but eligible) one, leaving
// the rest of the queue's relative order untouched.
func (b *MemoryBackend) Take(partialJobType, executor string) (*model.PartialJob, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	byPriority := b.queues[partialJobType]
	if byPriority == nil {
		return nil, nil
	}

	for _, p := range descendingPriorities(byPriority) {
		ids := byPriority[p]
		for i := len(ids) - 1; i >= 0; i-- {
			id := ids[i]
			partialJob := b.partial[id]
			if partialJob == nil || !b.sequenceReadyLocked(partialJob) {
				continue
			}

			remaining := make([]string, 0, len(ids)-1)
			remaining = append(remaining, ids[:i]...)
			remaining = append(remaining, ids[i+1:]...)
			byPriority[p] = remaining

			b.taken[id] = true
			now := nowMillis()
			partialJob.Executor = executor
			partialJob.StartedAt = now
			partialJob.UpdatedAt = now
			partialJob.BaseJob.Status = partialJob.GetStatus()
			partialJob.Progress.Percent = partialJob.Percent()

			return clonePartialJob(partialJob), nil
		}
	}

	return nil, nil
}

// sequenceReadyLocked reports whether partialJob may run right now: always
// true for a standalone PartialJob (no parent Job), one whose parent Job is
// unsequenced (the default, plain sharding - no ordering constraint), and
// for the Job's setup/cleanup, which sit outside the sequence entirely
// (s. isSetupOrCleanup); otherwise only once its parent's CurrentSequence
// has reached its own Sequence.
func (b *MemoryBackend) sequenceReadyLocked(partialJob *model.PartialJob) bool {
	if partialJob.PartOf == "" {
		return true
	}
	job := b.jobs[partialJob.PartOf]
	if job == nil || job.Sequence == nil || isSetupOrCleanup(job, partialJob.Id) {
		return true
	}
	ready := partialJob.Sequence != nil && *partialJob.Sequence == job.Sequence.Current
	if !ready {
		logSequenceGated(b.Logger, job, partialJob)
	}
	return ready
}

func descendingPriorities(byPriority map[int][]string) []int {
	priorities := make([]int, 0, len(byPriority))
	for p := range byPriority {
		priorities = append(priorities, p)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(priorities)))
	return priorities
}

func (b *MemoryBackend) Done(partialJobID string) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if !b.taken[partialJobID] {
		return nil
	}
	delete(b.taken, partialJobID)

	partialJob := b.partial[partialJobID]
	if partialJob != nil && partialJob.PartOf != "" {
		if err := b.onPartialJobDoneLocked(partialJob); err != nil {
			return err
		}
	}

	delete(b.partial, partialJobID)
	return nil
}

// onPartialJobDoneLocked mirrors RedisBackend.onPartialJobDone.
func (b *MemoryBackend) onPartialJobDoneLocked(partialJob *model.PartialJob) error {
	job := b.jobs[partialJob.PartOf]
	if job == nil {
		return nil
	}

	if job.Setup != nil && job.Setup.Id == partialJob.Id {
		b.Logger.Debug().Str("job", job.Id).Str("partialJob", partialJob.Id).Msg("setup finished")
		b.syncEmbeddedPartialJobLocked(job, "setup", partialJob)
		if job.Status == model.StatusDISMISSED {
			return b.finalizeIfDismissedLocked(job)
		}
		return b.queuePartialsLocked(job)
	}
	if job.Cleanup != nil && job.Cleanup.Id == partialJob.Id {
		b.Logger.Debug().Str("job", job.Id).Str("partialJob", partialJob.Id).Msg("cleanup finished")
		b.syncEmbeddedPartialJobLocked(job, "cleanup", partialJob)

		listener := b.listeners[partialJob.PartOf]
		if listener != nil {
			listener.OnProgress(*cloneJob(job))
		}

		return b.onSettledLocked(job, true)
	}

	job.UpdatedAt = nowMillis()
	if job.Sequence != nil {
		b.advanceSequenceLocked(job)
	}
	if job.Status == model.StatusDISMISSED {
		return b.finalizeIfDismissedLocked(job)
	}
	return b.finalizeIfDoneLocked(job)
}

func (b *MemoryBackend) syncEmbeddedPartialJobLocked(job *model.Job, field string, partialJob *model.PartialJob) {
	done := clonePartialJob(partialJob)
	done.UpdatedAt = nowMillis()
	if done.FinishedAt <= 0 {
		done.FinishedAt = done.UpdatedAt
	}
	done.BaseJob.Status = done.GetStatus()
	switch field {
	case "setup":
		job.Setup = done
	case "cleanup":
		job.Cleanup = done
	}
}

// onPartialJobPermanentlyFailedLocked mirrors
// RedisBackend.onPartialJobPermanentlyFailed.
func (b *MemoryBackend) onPartialJobPermanentlyFailedLocked(partialJob *model.PartialJob) error {
	job := b.jobs[partialJob.PartOf]
	if job == nil {
		return nil
	}
	if job.Setup != nil && job.Setup.Id == partialJob.Id {
		b.Logger.Debug().Str("job", job.Id).Str("partialJob", partialJob.Id).Strs("errors", partialJob.Errors).Msg("setup failed")
		b.syncEmbeddedPartialJobLocked(job, "setup", partialJob)
		return b.forceFailLocked(job, partialJob.Errors)
	}
	if job.Cleanup != nil && job.Cleanup.Id == partialJob.Id {
		b.Logger.Debug().Str("job", job.Id).Str("partialJob", partialJob.Id).Strs("errors", partialJob.Errors).Msg("cleanup failed")
		b.syncEmbeddedPartialJobLocked(job, "cleanup", partialJob)
		job.Errors = append(job.Errors, partialJob.Errors...)
		job.BaseJob.Status = job.GetStatus()

		listener := b.listeners[partialJob.PartOf]
		if listener != nil {
			listener.OnProgress(*cloneJob(job))
		}
		return b.onSettledLocked(job, false)
	}

	// A sequenced Job is a pipeline: every later part was written assuming
	// the earlier ones ran, so a permanent failure stops it rather than
	// opening the next slot. -1 is the same "no slot is open" value
	// advanceSequence uses once a sequence runs out, so every PartialJob
	// still queued stays gated forever and none of them can be taken. The
	// Job itself ends failed here and now, with its progress short of total
	// - which is the truth about work that never happened.
	//
	// An unsequenced Job is a fan-out instead, where the parts are
	// independent, so there one failure does not stop the others.
	if job.Sequence != nil {
		logSequenceStopped(b.Logger, job, partialJob)
		job.Sequence.Current = -1
		return b.forceFailLocked(job, partialJob.Errors)
	}

	job.Update(partialJob.Progress.Total - partialJob.Progress.Current)
	job.Errors = append(job.Errors, partialJob.Errors...)
	job.BaseJob.Status = job.GetStatus()

	listener := b.listeners[partialJob.PartOf]
	if listener != nil {
		listener.OnProgress(*cloneJob(job))
	}

	if job.Status == model.StatusDISMISSED {
		return b.finalizeIfDismissedLocked(job)
	}
	return b.finalizeIfDoneLocked(job)
}

// advanceSequenceLocked mirrors RedisBackend.advanceSequence: decrements
// Job.SequenceRemaining[sequence] (the PartialJob that just finished or
// permanently failed) and, once a Sequence's count reaches zero, advances
// Job.CurrentSequence to the next one already known (registered by an
// earlier PushPartialJob covering all Sequences up front) - repeating in
// case that next Sequence turns out to already be empty too.
func (b *MemoryBackend) advanceSequenceLocked(job *model.Job) {
	job.Sequence.Remaining--

	if job.Sequence.Remaining <= 0 {
		job.Sequence.Current = -1
	} else {
		job.Sequence.Current++
	}
	logSequenceAdvanced(b.Logger, job)
	b.notifyWorkLocked()
}

// finalizeIfDoneLocked mirrors RedisBackend.finalizeIfDone, minus the SETNX
// claim (s. MemoryBackend's doc comment - the mutex already makes it
// impossible for two calls to both see "not yet finished" here).
func (b *MemoryBackend) finalizeIfDoneLocked(job *model.Job) error {
	if !job.IsDone() || job.FinishedAt > 0 {
		return nil
	}

	job.FinishedAt = nowMillis()
	job.BaseJob.Status = job.GetStatus()
	logJobFinished(b.Logger, job, "job finished")

	listener := b.listeners[job.Id]
	if listener != nil {
		listener.OnProgress(*cloneJob(job))
	}

	if job.Cleanup != nil {
		return b.pushPartialJobLocked(job.Cleanup, false)
	}
	return b.onSettledLocked(job, true)
}

// forceFailLocked mirrors RedisBackend.forceFail: it ends a Job as failed
// regardless of isDone(), for a permanently failed setup PartialJob (no
// others were ever created) and for a sequenced Job stopping at a failed
// part (the rest never will be).
//
// A failed Job still runs its cleanup, exactly as a successful one does:
// undoing what a half-finished Job left behind is the case cleanup exists
// for, and the one where skipping it leaves the mess. Follow-ups are the
// opposite - further work predicated on this Job having produced something
// - so pushFollowUpsLocked declines them.
func (b *MemoryBackend) forceFailLocked(job *model.Job, errors []string) error {
	job.Errors = append(job.Errors, errors...)
	if job.FinishedAt <= 0 {
		job.FinishedAt = nowMillis()
	}
	job.BaseJob.Status = job.GetStatus()
	logJobFinished(b.Logger, job, "job force-failed")

	listener := b.listeners[job.Id]
	if listener != nil {
		listener.OnProgress(*cloneJob(job))
	}

	if job.Cleanup != nil {
		return b.pushPartialJobLocked(job.Cleanup, false)
	}
	return b.onSettledLocked(job, true)
}

// pushFollowUpsLocked mirrors RedisBackend.pushFollowUps, including its
// refusal to spawn follow-up work for a cancelled Job or a failed pipeline,
// and the known gap it documents for an unsequenced one.
func (b *MemoryBackend) pushFollowUpsLocked(job *model.Job) error {
	if job.Status == model.StatusDISMISSED {
		logFollowUpsSkipped(b.Logger, job, "job dismissed")
		return nil
	}
	if job.Sequence != nil && job.HasErrors() {
		logFollowUpsSkipped(b.Logger, job, "sequenced job failed")
		return nil
	}
	if job.HasErrors() && !job.IsStarted() {
		logFollowUpsSkipped(b.Logger, job, "job failed before any work started")
		return nil
	}
	logFollowUpsPushed(b.Logger, job)

	for _, followUp := range job.FollowUps {
		if err := prepareJob(b.Logger, &followUp, b.getKindLocked, true); err != nil {
			return err
		}
		if err := b.pushJobLocked(&followUp, NoopJobListener{}); err != nil {
			return err
		}
	}
	return nil
}

func (b *MemoryBackend) StartJob(jobID string) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	job := b.jobs[jobID]
	if job == nil || job.FinishedAt > 0 {
		return nil
	}
	job.StartedAt = nowMillis()
	job.BaseJob.Status = job.GetStatus()
	// Percent depends on startedAt too: a Job with no scope of its own
	// (total 0) counts as complete the moment it starts.
	job.Progress.Percent = job.Percent()

	listener := b.listeners[jobID]
	if listener != nil {
		listener.OnProgress(*cloneJob(job))
	}

	return nil
}

func (b *MemoryBackend) SetProgressDetails(jobID string, details map[string]any) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	job := b.jobs[jobID]
	if job == nil {
		return nil
	}
	job.Progress.Details = details

	listener := b.listeners[jobID]
	if listener != nil {
		listener.OnProgress(*cloneJob(job))
	}

	return nil
}

func (b *MemoryBackend) SetOutput(jobID, key string, value model.OutputValue) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	job := b.jobs[jobID]
	if job == nil {
		return nil
	}
	if job.Outputs == nil {
		job.Outputs = map[string]any{}
	}
	job.Outputs[key] = value
	return nil
}

func (b *MemoryBackend) SetOutputs(jobID string, outputs map[string]any) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	job := b.jobs[jobID]
	if job == nil {
		return nil
	}
	if job.Outputs == nil {
		job.Outputs = map[string]any{}
	}
	job.Outputs = outputs
	return nil
}

func (b *MemoryBackend) Error(partialJobID, message string, retry bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if !b.taken[partialJobID] {
		return nil
	}
	delete(b.taken, partialJobID)

	partialJob := b.partial[partialJobID]
	if partialJob == nil {
		return nil
	}

	partialJob.Errors = append(partialJob.Errors, message)
	partialJob.UpdatedAt = nowMillis()
	partialJob.BaseJob.Status = partialJob.GetStatus()

	if retry && len(partialJob.Errors) <= maxRetries {
		logPartialJobRetry(b.Logger, partialJob, message)
		return b.enqueueLocked(partialJob, true)
	}

	logPartialJobFailed(b.Logger, partialJob, message)
	b.failed = append(b.failed, partialJobID)

	if partialJob.PartOf != "" {
		return b.onPartialJobPermanentlyFailedLocked(partialJob)
	}
	return nil
}

// Cancel dismisses a Job (s. Backend.Cancel).
func (b *MemoryBackend) Cancel(jobID string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	job := b.jobs[jobID]
	if job == nil || job.FinishedAt > 0 || job.Status == model.StatusDISMISSED {
		return false, nil
	}

	for s := range b.subscribers {
		s.notifyCancel(jobID)
	}
	if b.removeWaitingLocked(job) {
		b.dismissWaitingLocked(job, "")
		return true, nil
	}

	job.Status = model.StatusDISMISSED
	job.UpdatedAt = nowMillis()

	queued, _ := b.livePartialsLocked(jobID)
	b.Logger.Debug().Str("job", jobID).Int("droppedQueued", len(queued)).Msg("job cancelled")
	for _, id := range queued {
		b.dropQueuedPartialJobLocked(job, id)
	}

	if err := b.finalizeIfDismissedLocked(job); err != nil {
		return true, err
	}
	return true, nil
}

// removeWaitingLocked takes job off its slot's waiting list and reports
// whether it was on it.
func (b *MemoryBackend) removeWaitingLocked(job *model.Job) bool {
	slot := slotOf(job)
	waiting := b.waiting[slot]
	i := slices.Index(waiting, job.Id)
	if i < 0 {
		return false
	}
	b.waiting[slot] = slices.Delete(waiting, i, i+1)
	return true
}

// livePartialsLocked reports which of jobID's PartialJobs are still waiting
// in a queue and which are currently taken. Permanently failed ones live on
// in b.partial but are in neither, so they correctly do not count.
func (b *MemoryBackend) livePartialsLocked(jobID string) (queued []string, taken []string) {
	for _, byPriority := range b.queues {
		for _, ids := range byPriority {
			for _, id := range ids {
				if pj := b.partial[id]; pj != nil && pj.PartOf == jobID {
					queued = append(queued, id)
				}
			}
		}
	}
	for id := range b.taken {
		if pj := b.partial[id]; pj != nil && pj.PartOf == jobID {
			taken = append(taken, id)
		}
	}
	return queued, taken
}

// dropQueuedPartialJobLocked removes a never-taken PartialJob, advancing the
// same sequence bookkeeping a completion would so a Parallel=false Job
// cannot stall on a slot that will now never run.
func (b *MemoryBackend) dropQueuedPartialJobLocked(job *model.Job, partialJobID string) {
	partialJob := b.partial[partialJobID]
	if partialJob == nil {
		return
	}

	if byPriority := b.queues[partialJob.Kind]; byPriority != nil {
		ids := byPriority[partialJob.Priority]
		for i, id := range ids {
			if id == partialJobID {
				remaining := make([]string, 0, len(ids)-1)
				remaining = append(remaining, ids[:i]...)
				remaining = append(remaining, ids[i+1:]...)
				byPriority[partialJob.Priority] = remaining
				break
			}
		}
	}

	delete(b.partial, partialJobID)

	if job.Sequence != nil {
		b.advanceSequenceLocked(job)
	}
}

// finalizeIfDismissedLocked mirrors RedisBackend.finalizeIfDismissed: the
// finalizeIfDoneLocked of a cancelled Job, gated on "nothing of this Job is
// left to run" instead of on progress, which a dismissed Job never
// completes.
func (b *MemoryBackend) finalizeIfDismissedLocked(job *model.Job) error {
	if job.Status != model.StatusDISMISSED || job.FinishedAt > 0 {
		return nil
	}

	queued, taken := b.livePartialsLocked(job.Id)
	if len(queued) > 0 || len(taken) > 0 {
		return nil
	}

	// Progress is deliberately left where cancellation caught it: a Job
	// stopped at 3 of 10 reports 30%, not a completion it never reached.
	job.FinishedAt = nowMillis()
	logJobFinished(b.Logger, job, "dismissed job finished")

	listener := b.listeners[job.Id]
	if listener != nil {
		listener.OnProgress(*cloneJob(job))
	}

	// Cleanup still runs - it is the release-resources step - but followUps
	// never do, since spawning more work is the opposite of cancelling.
	if job.Cleanup != nil {
		return b.pushPartialJobLocked(job.Cleanup, false)
	}
	return b.onSettledLocked(job, true)
}

// DoneJob is a plain removal of the Job. The listener goes with it: there is
// nothing left to report progress on.
func (b *MemoryBackend) DoneJob(jobID string) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	delete(b.jobs, jobID)
	delete(b.listeners, jobID)
	return nil
}

func (b *MemoryBackend) GetRunState(kind string) (*model.RunState, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return cloneRunState(b.runStates[kind]), nil
}

func (b *MemoryBackend) ResetRunState(kind string) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	delete(b.runStates, kind)
	return nil
}

func (b *MemoryBackend) RegisterKind(kind string, defaults KindDefaults) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	registered := cloneKindDefaults(&defaults)
	warnIfKindRedefined(b.Logger, kind, b.kinds[kind], registered)
	b.kinds[kind] = registered
	return nil
}

func (b *MemoryBackend) GetKind(kind string) (*KindDefaults, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.getKindLocked(kind)
}

func (b *MemoryBackend) GetKinds() (map[string]*KindDefaults, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	kinds := make(map[string]*KindDefaults, len(b.kinds))
	for kind, defaults := range b.kinds {
		kinds[kind] = cloneKindDefaults(defaults)
	}
	return kinds, nil
}

func (b *MemoryBackend) getKindLocked(kind string) (*KindDefaults, error) {
	return cloneKindDefaults(b.kinds[kind]), nil
}

// ReleaseStaleSlots mirrors RedisBackend.ReleaseStaleSlots. Under the
// mutex no promote or release is ever caught halfway, so this only finds
// what a bug left behind; it is here so both backends answer the sweep
// the same way.
func (b *MemoryBackend) ReleaseStaleSlots(interval time.Duration) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	for slot, holder := range b.slots {
		if staleHolder(holder, b.jobs[holder], interval) {
			logStaleSlotReleased(b.Logger, slot, holder)
			delete(b.slots, slot)
		}
	}
	for _, slot := range slices.Collect(maps.Keys(b.waiting)) {
		if err := b.promoteLocked(slot); err != nil {
			return err
		}
	}
	return nil
}

func (b *MemoryBackend) GetJobs() ([]*model.Job, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	result := make([]*model.Job, 0, len(b.jobs))
	for _, job := range b.jobs {
		result = append(result, cloneJob(job))
	}
	return result, nil
}

func (b *MemoryBackend) GetJob(id string) (*model.Job, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return cloneJob(b.jobs[id]), nil
}

func (b *MemoryBackend) GetPartialJob(id string) (*model.PartialJob, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return clonePartialJob(b.partial[id]), nil
}

func (b *MemoryBackend) GetOpen(partialJobType string) ([]*model.PartialJob, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	result := make([]*model.PartialJob, 0)
	byPriority := b.queues[partialJobType]
	if byPriority == nil {
		return result, nil
	}

	for _, p := range descendingPriorities(byPriority) {
		ids := byPriority[p]
		// ids[len-1] is next up (s. Take) - report in that order.
		for i := len(ids) - 1; i >= 0; i-- {
			if pj := b.partial[ids[i]]; pj != nil {
				result = append(result, clonePartialJob(pj))
			}
		}
	}
	return result, nil
}

func (b *MemoryBackend) GetTaken() ([]*model.PartialJob, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	result := make([]*model.PartialJob, 0, len(b.taken))
	for id := range b.taken {
		if pj := b.partial[id]; pj != nil {
			result = append(result, clonePartialJob(pj))
		}
	}
	return result, nil
}

func (b *MemoryBackend) GetFailed() ([]*model.PartialJob, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	result := make([]*model.PartialJob, 0, len(b.failed))
	for _, id := range b.failed {
		if pj := b.partial[id]; pj != nil {
			result = append(result, clonePartialJob(pj))
		}
	}
	return result, nil
}

func (b *MemoryBackend) InitJob(jobID string, totalDelta int, updates []model.ProgressUpdate) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	job := b.jobs[jobID]
	if job == nil {
		return nil
	}
	job.Init(totalDelta)
	return applyProgressUpdatesToJob(job, totalDelta, updates)
}

func (b *MemoryBackend) UpdateJob(jobID string, currentDelta int, updates []model.ProgressUpdate) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	job := b.jobs[jobID]
	if job == nil {
		return nil
	}
	job.Update(currentDelta)
	return applyProgressUpdatesToJob(job, currentDelta, updates)
}

func (b *MemoryBackend) UpdatePartialJob(partialJobID string, currentDelta int) (err error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	partialJob := b.partial[partialJobID]
	if partialJob == nil {
		return fmt.Errorf("partial job not found: %s", partialJobID)
	}
	if !b.taken[partialJobID] {
		logStaleUpdate(b.Logger, partialJobID)
		return nil
	}
	partialJob.Update(currentDelta)

	if partialJob.PartOf == "" {
		return nil
	}

	job := b.jobs[partialJob.PartOf]
	if job == nil {
		return nil
	}
	job.Update(currentDelta)

	err = applyProgressUpdatesToJob(job, currentDelta, partialJob.ProgressUpdates)

	listener := b.listeners[partialJob.PartOf]
	if listener != nil {
		listener.OnProgress(*cloneJob(job))
	}

	return err
}

// applyProgressUpdatesToJob is the in-memory equivalent of RedisBackend's
// applyProgressUpdates: it applies delta to each declared progressDetails
// path via incrJSONPath, the same generic, job-type-agnostic mechanism
// (paths must already exist, initialized by a type-specific setup step via
// SetProgressDetails).
func applyProgressUpdatesToJob(job *model.Job, delta int, updates []model.ProgressUpdate) error {
	if len(updates) == 0 {
		return nil
	}
	if len(job.Progress.Details) == 0 {
		return fmt.Errorf("progressDetails is empty, cannot apply update targets")
	}

	for _, u := range updates {
		d := delta
		if u.Operation == model.ProgressOperationSUBTRACT {
			d = -d
		}
		if err := incrJSONPath(job.Progress.Details, u.Path, d); err != nil {
			return err
		}
	}

	return nil
}

// jsonPathSegment is one dot-separated part of a RedisJSON-style dot path
// (e.g. "levels" or "demo[5]" in "tileSets.vineyards.progress.levels.demo[5]"),
// split into its map key and optional trailing array index.
type jsonPathSegment struct {
	key   string
	index int // -1 if this segment has no "[N]" suffix
}

func parseJSONPath(path string) ([]jsonPathSegment, error) {
	parts := strings.Split(path, ".")
	segments := make([]jsonPathSegment, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			return nil, fmt.Errorf("invalid progressDetails path %q: empty segment", path)
		}
		i := strings.IndexByte(part, '[')
		if i < 0 {
			segments = append(segments, jsonPathSegment{key: part, index: -1})
			continue
		}
		if !strings.HasSuffix(part, "]") {
			return nil, fmt.Errorf("invalid progressDetails path %q: malformed index in %q", path, part)
		}
		idx, err := strconv.Atoi(part[i+1 : len(part)-1])
		if err != nil {
			return nil, fmt.Errorf("invalid progressDetails path %q: bad index in %q", path, part)
		}
		segments = append(segments, jsonPathSegment{key: part[:i], index: idx})
	}
	return segments, nil
}

// incrJSONPath walks root (an unmarshaled JSON object) along path - the
// same dot-path convention RedisJSON's JSON.NUMINCRBY takes, e.g.
// "tileSets.vineyards.progress.levels.demo[5]" - and adds delta to the
// numeric leaf it finds there, in place.
func incrJSONPath(root map[string]any, path string, delta int) error {
	segments, err := parseJSONPath(path)
	if err != nil {
		return err
	}

	var current any = root
	for i, seg := range segments {
		m, ok := current.(map[string]any)
		if !ok {
			return fmt.Errorf("progressDetails path %q: expected an object at segment %d", path, i)
		}
		val, ok := m[seg.key]
		if !ok {
			return fmt.Errorf("progressDetails path %q: missing key %q", path, seg.key)
		}
		last := i == len(segments)-1

		if seg.index < 0 {
			if last {
				n, ok := val.(float64)
				if !ok {
					return fmt.Errorf("progressDetails path %q: value at %q is not a number", path, seg.key)
				}
				m[seg.key] = n + float64(delta)
				return nil
			}
			current = val
			continue
		}

		arr, ok := val.([]any)
		if !ok {
			return fmt.Errorf("progressDetails path %q: value at %q is not an array", path, seg.key)
		}
		if seg.index >= len(arr) {
			return fmt.Errorf("progressDetails path %q: index %d out of range (len %d)", path, seg.index, len(arr))
		}
		if last {
			n, ok := arr[seg.index].(float64)
			if !ok {
				return fmt.Errorf("progressDetails path %q: value at index %d is not a number", path, seg.index)
			}
			arr[seg.index] = n + float64(delta)
			return nil
		}
		current = arr[seg.index]
	}
	return nil
}

func (b *MemoryBackend) Listen(ctx context.Context, n Notifications) error {
	s := newSubscriber()

	b.mu.Lock()
	if b.subscribers == nil {
		b.subscribers = map[*subscriber]bool{}
	}
	b.subscribers[s] = true
	b.mu.Unlock()

	go func() {
		s.deliver(ctx, n)
		b.mu.Lock()
		delete(b.subscribers, s)
		b.mu.Unlock()
	}()
	return nil
}

func (b *MemoryBackend) notifyWorkLocked() {
	for s := range b.subscribers {
		s.notifyWork()
	}
}

func (b *MemoryBackend) Heartbeat(partialJobIDs []string) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	now := nowMillis()
	for _, id := range partialJobIDs {
		if partialJob := b.partial[id]; partialJob != nil && b.taken[id] {
			partialJob.UpdatedAt = now
		}
	}
	return nil
}
