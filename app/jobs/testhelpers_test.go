package jobs

import (
	"context"
	"github.com/ldproxy/xtralink/lib/jobs"
	"github.com/ldproxy/xtralink/model"
	"time"
)

// fakeBackend is a minimal in-memory jobs.Backend stub used to test this
// adapter layer (input validation, field mapping, error wrapping) in
// isolation. The real Redis-backed implementation already has its own
// dedicated integration tests in lib/jobs; these tests are not about the
// queue itself, only about the thin CLI-facing functions on top of it.
type fakeBackend struct {
	pushedJob  *model.Job
	pushJobErr error

	getJobResult *model.Job
	getJobErr    error

	getJobsResult []*model.Job
	getJobsErr    error

	runState      *model.RunState
	resetRunState string

	kinds map[string]jobs.KindDefaults
}

func (f *fakeBackend) IsEnabled() bool                                  { return true }
func (f *fakeBackend) Listen(context.Context, jobs.Notifications) error { return nil }
func (f *fakeBackend) Heartbeat([]string) error                         { return nil }

func (f *fakeBackend) PushJob(job *model.Job) error {
	return f.PushJobListen(job, jobs.NoopJobListener{})
}
func (f *fakeBackend) PushJobListen(job *model.Job, onProgress jobs.JobListener) error {
	f.pushedJob = job
	return f.pushJobErr
}

func (f *fakeBackend) PushPartialJob(partialJob *model.PartialJob, untake bool) error { return nil }

func (f *fakeBackend) Take(partialJobType, executor string) (*model.PartialJob, error) {
	return nil, nil
}

func (f *fakeBackend) Done(partialJobID string) error { return nil }

func (f *fakeBackend) Error(partialJobID, message string, retry bool) error { return nil }
func (f *fakeBackend) DoneJob(jobID string) error                           { return nil }
func (f *fakeBackend) GetRunState(kind string) (*model.RunState, error)     { return f.runState, nil }
func (f *fakeBackend) ResetRunState(kind string) error {
	f.resetRunState = kind
	return nil
}
func (f *fakeBackend) ReleaseStaleSlots(time.Duration) error { return nil }

func (f *fakeBackend) RegisterKind(kind string, defaults jobs.KindDefaults) error {
	if f.kinds == nil {
		f.kinds = map[string]jobs.KindDefaults{}
	}
	f.kinds[kind] = defaults
	return nil
}
func (f *fakeBackend) GetKinds() (map[string]*jobs.KindDefaults, error) {
	kinds := map[string]*jobs.KindDefaults{}
	for kind, defaults := range f.kinds {
		kinds[kind] = &defaults
	}
	return kinds, nil
}
func (f *fakeBackend) GetKind(kind string) (*jobs.KindDefaults, error) {
	if defaults, ok := f.kinds[kind]; ok {
		return &defaults, nil
	}
	return nil, nil
}
func (f *fakeBackend) Cancel(jobID string) (bool, error) { return false, nil }

func (f *fakeBackend) GetJobs() ([]*model.Job, error) { return f.getJobsResult, f.getJobsErr }

func (f *fakeBackend) GetJob(id string) (*model.Job, error) { return f.getJobResult, f.getJobErr }

func (f *fakeBackend) GetPartialJob(id string) (*model.PartialJob, error) { return nil, nil }

func (f *fakeBackend) GetOpen(partialJobType string) ([]*model.PartialJob, error) {
	return nil, nil
}

func (f *fakeBackend) GetTaken() ([]*model.PartialJob, error) { return nil, nil }

func (f *fakeBackend) GetFailed() ([]*model.PartialJob, error) { return nil, nil }

func (f *fakeBackend) StartJob(jobID string) error { return nil }

func (f *fakeBackend) SetProgressDetails(jobID string, details map[string]any) error { return nil }

func (f *fakeBackend) SetOutput(jobID, key string, value model.OutputValue) error { return nil }
func (f *fakeBackend) SetOutputs(jobID string, outputs map[string]any) error {
	return nil
}

func (f *fakeBackend) InitJob(jobID string, totalDelta int, updates []model.ProgressUpdate) error {
	return nil
}

func (f *fakeBackend) UpdateJob(jobID string, currentDelta int, updates []model.ProgressUpdate) error {
	return nil
}

func (f *fakeBackend) UpdatePartialJob(partialJobID string, currentDelta int) error { return nil }
