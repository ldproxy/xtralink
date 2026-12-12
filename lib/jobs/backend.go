package jobs

import (
	"context"
	"time"

	"github.com/ldproxy/xtralink/model"
)

type JobListener interface {
	OnProgress(job model.Job)
}

type NoopJobListener struct{}

func (NoopJobListener) OnProgress(job model.Job) {}

// Backend is the storage/orchestration contract for the job queue. Jobs and
// PartialJobs are pushed through the explicit PushJob / PushPartialJob
// methods.
type Backend interface {
	IsEnabled() bool

	// Listen subscribes n to this backend's events until ctx is done:
	// pushes and cancellations from this process, and with RedisBackend
	// also from every other process sharing the queue. It returns once the
	// subscription is in place. An error means it is not (yet) in place;
	// RedisBackend keeps retrying in the background, so the caller should
	// report it and carry on, with polling as the fallback.
	Listen(ctx context.Context, n Notifications) error

	// PushJob stores a new Job and queues what it can run first: its setup
	// PartialJob if it declares one, otherwise one PartialJob per kind in
	// its Partials. A Job with setup gets its Partials queued only once that
	// setup finishes successfully (s. Done), since the setup step is what
	// prepares them; a failed setup fails the Job without them.
	//
	// An exclusive Job is stored ACCEPTED with nothing queued and waits in
	// its kind's waiting list until it holds the kind's slot; only then is
	// it started as above. It gives the slot up once it is settled, which
	// promotes the next waiting Job of its kind (s. OnConflict).
	//
	// Before any of that, the defaults registered for the Job's kind fill
	// what it leaves unset (s. RegisterKind, ApplyKindDefaults); its
	// follow-ups get the same when they are pushed in turn.
	PushJob(job *model.Job) error
	PushJobListen(job *model.Job, onProgress JobListener) error
	// PushPartialJob enqueues a PartialJob. If untake is true, the partial
	// job is being re-queued after having been taken (e.g. a retry).
	PushPartialJob(partialJob *model.PartialJob, untake bool) error

	// Take removes and returns the highest-priority open PartialJob of the
	// given type, marking it started for executor.
	Take(partialJobType, executor string) (*model.PartialJob, error)
	// Done marks a taken PartialJob as finished successfully. If the
	// PartialJob belongs to a Job, this also runs the setup/cleanup/followUps
	// decision: a finishing setup PartialJob queues the Job's Partials, a
	// finishing regular PartialJob may push the cleanup PartialJob once the
	// Job is done, and a finishing cleanup PartialJob pushes the Job's
	// followUps.
	Done(partialJobID string) error
	// Error marks a taken PartialJob as failed; if retry is true it is
	// re-queued instead.
	Error(partialJobID, message string, retry bool) error
	// DoneJob removes a Job wholesale, used to retire Jobs that finished long
	// enough ago to be of no further interest. Its PartialJobs are already
	// gone by then - Done deletes each one as it finishes. Unknown ids are not
	// an error.
	DoneJob(jobID string) error
	// Cancel dismisses a Job: its queued PartialJobs are dropped, its
	// running ones are left to finish, and the Job winds down to DISMISSED
	// once the last of them reports. Reports false if the Job is unknown or
	// already terminal (finished, or dismissed by an earlier call).
	//
	// Unlike its neighbours this reports a bool as well as an error: whether
	// the Job was still cancellable has to be decided where the state is,
	// not in a caller-side pre-read that races other executors.
	//
	// An exclusive Job still waiting for its slot never ran, so it is
	// settled DISMISSED right away.
	Cancel(jobID string) (bool, error)

	// GetRunState returns what the last successful exclusive Job of kind
	// carried for the next one (s. Job.CarryOutputs), or nil if none did.
	// It outlives the Job that wrote it.
	GetRunState(kind string) (*model.RunState, error)
	// ResetRunState forgets kind's run state, so its next Job starts
	// without inputs._previous.
	ResetRunState(kind string) error
	// RegisterKind stores what every Job of kind gets on push, replacing
	// what was registered before. A processor registers the kinds it
	// processes when it starts, so a pusher needs no job definitions.
	RegisterKind(kind string, defaults KindDefaults) error
	// GetKind returns what is registered for kind, or nil if nothing is.
	GetKind(kind string) (*KindDefaults, error)
	// GetKinds returns every registered kind with its defaults.
	GetKinds() (map[string]*KindDefaults, error)

	// ReleaseStaleSlots frees exclusive slots that a crash left held: by
	// a promoter's placeholder older than interval, by a Job that is gone,
	// or by one settled longer than interval ago. Then it promotes every
	// kind with Jobs waiting. The housekeeping sweep calls it.
	ReleaseStaleSlots(interval time.Duration) error

	GetJobs() ([]*model.Job, error)
	GetJob(id string) (*model.Job, error)
	GetPartialJob(id string) (*model.PartialJob, error)
	GetOpen(partialJobType string) ([]*model.PartialJob, error)
	GetTaken() ([]*model.PartialJob, error)
	GetFailed() ([]*model.PartialJob, error)

	// Heartbeat refreshes UpdatedAt of the given PartialJobs, the ones a
	// Runner is running right now, so orphan sweeps elsewhere can tell a
	// live executor from a dead one. Ids that are gone are skipped.
	Heartbeat(partialJobIDs []string) error

	// StartJob sets Job.startedAt to now, if not already started. Called by
	// the Runner for the first non-setup PartialJob of a Job that gets taken.
	// A finished Job is left alone, so its cleanup never starts a Job that
	// failed before starting.
	StartJob(jobID string) error
	// SetProgressDetails overwrites Job.progressDetails wholesale. This is
	// the one-time, type-specific initial build done by a setup step;
	// ongoing per-delta updates go through InitJob/UpdateJob/
	// UpdatePartialJob instead.
	SetProgressDetails(jobID string, details map[string]any) error
	// SetOutput writes a single Job.outputs entry - typically called once
	// by a cleanup step to publish its result.
	SetOutput(jobID, key string, value model.OutputValue) error
	SetOutputs(jobID string, outputs map[string]any) error

	// InitJob grows Job.total by totalDelta and applies the same delta to
	// progressDetails via the declarative updates.
	InitJob(jobID string, totalDelta int, updates []model.ProgressUpdate) error
	// UpdateJob grows Job.current by currentDelta and applies the same
	// delta to progressDetails via the declarative updates. Only for a Job
	// with no PartialJobs of its own - a PartialJob's worker reports
	// through UpdatePartialJob, which already covers the Job level.
	UpdateJob(jobID string, currentDelta int, updates []model.ProgressUpdate) error
	// UpdatePartialJob grows PartialJob.current by currentDelta and fans the
	// same delta out to its Job's current, plus the progressDetails paths
	// the PartialJob's progress-update descriptor declares (if any) - the
	// single generic entry point for worker progress reports.
	UpdatePartialJob(partialJobID string, currentDelta int) error
}
