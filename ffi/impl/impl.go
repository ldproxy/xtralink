package impl

import (
	"context"
	"fmt"
	"io"
	"runtime/debug"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	api "github.com/ldproxy/xtralink/ffi/api"
	"github.com/ldproxy/xtralink/lib/jobs"
	"github.com/ldproxy/xtralink/lib/redisconn"
	model "github.com/ldproxy/xtralink/model"
)

//=== JobQueue ===

type JobQueue struct {
	backend        jobs.Backend
	runner         *jobs.Runner
	stopRunner     context.CancelFunc
	runnerStopped  chan struct{}
	started        bool
	cancelListener atomic.Pointer[api.CancelListener]
}

// The  runner is built here, not in Start, so that Register works
// in either order: the natural FFI lifecycle is register-then-start, but Start
// may equally come first (Runner picks up processors registered while it runs).
func NewJobQueue() *JobQueue {
	runner := jobs.NewRunner2()
	runner.OnError = func(err error) {
		fmt.Printf("xtralink - Runner error: %v\n", err)
	}

	queue := &JobQueue{runner: runner}
	runner.OnCancel = queue.notifyCancelListener
	return queue
}

func (s *JobQueue) Start(cfg model.QueueConfiguration) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("internal error occurred: %v\n%s", r, debug.Stack())
		}
	}()

	if s.started {
		return nil
	}

	s.backend, err = s.backendFor(cfg)
	if err != nil {
		return err
	}
	s.runner.Backend = s.backend
	s.runner.Concurrency = cfg.Concurrency
	s.runner.Executor = cfg.Executor

	ctx, cancel := context.WithCancel(context.Background())
	s.stopRunner = cancel
	s.runnerStopped = make(chan struct{})
	go func(runner *jobs.Runner, stopped chan struct{}) {
		defer close(stopped)
		if err := runner.Run(ctx); err != nil && runner.OnError != nil {
			runner.OnError(err)
		}
	}(s.runner, s.runnerStopped)
	s.started = true

	return nil
}

// backendFor builds the backend for a Start. A memory backend from an
// earlier Start is kept, because it holds the queue itself; a Redis or RPC
// backend keeps nothing worth reusing, since the queue lives elsewhere.
//
// An unreachable RPC endpoint does not fail Start: the runner reports failed
// takes and keeps polling, so executors may start before the queue does.
func (s *JobQueue) backendFor(cfg model.QueueConfiguration) (jobs.Backend, error) {
	if cfg.Queue == model.QueueREDIS {
		redisConfig, err := redisConfigOf(cfg)
		if err != nil {
			return nil, err
		}
		return jobs.NewRedisBackend(redisConfig.NewClient(), deref(cfg.Cluster)), nil
	}
	if cfg.Queue == model.QueueRPC {
		url := deref(cfg.RpcUrl)
		if url == "" {
			return nil, fmt.Errorf("queue RPC needs rpcUrl")
		}
		return jobs.NewRemoteBackend(url), nil
	}
	if memory, ok := s.backend.(*jobs.MemoryBackend); ok {
		return memory, nil
	}
	return jobs.NewMemoryBackend(), nil
}

// redisConfigOf checks the connection the same way the config file's
// settings.redis is checked, so that a missing certificate fails Start
// rather than the first command.
func redisConfigOf(cfg model.QueueConfiguration) (redisconn.Config, error) {
	config := redisconn.Config{
		Nodes:       cfg.Redis,
		ClusterMode: cfg.RedisClusterMode,
		User:        deref(cfg.RedisUser),
		Password:    deref(cfg.RedisPassword),
		DB:          cfg.RedisDb,
	}
	if tls := cfg.RedisTls; tls != nil {
		config.TLS = &redisconn.TLSConfig{
			CA:                 deref(tls.Ca),
			Cert:               deref(tls.Cert),
			Key:                deref(tls.Key),
			ServerName:         deref(tls.ServerName),
			InsecureSkipVerify: deref(tls.InsecureSkipVerify),
		}
	}
	if !config.IsConfigured() {
		return config, fmt.Errorf("queue REDIS needs at least one entry in redis")
	}
	return config, config.Normalize("redis")
}

func deref[T any](value *T) T {
	var zero T
	if value == nil {
		return zero
	}
	return *value
}

// Stops the dispatch loop but keeps runner and registrations, so a later Start
// resumes with the same processors. Blocks until in-flight PartialJobs have
// finished, for at most the Runner's ShutdownTimeout, then releases the
// backend's connections: calls reaching a Redis backend after Stop fail.
func (s *JobQueue) Stop() {
	defer func() { recover() }()

	if s.stopRunner == nil {
		return
	}

	s.stopRunner()
	<-s.runnerStopped
	s.stopRunner = nil
	s.runnerStopped = nil
	s.started = false

	if closer, ok := s.backend.(io.Closer); ok {
		if err := closer.Close(); err != nil && s.runner.OnError != nil {
			s.runner.OnError(err)
		}
	}
}

func (s *JobQueue) Register(jobType string, priority int32, processor api.JobProcessor) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("internal error occurred: %v\n%s", r, debug.Stack())
		}
	}()

	s.runner.Register(&jobs.JobProcessor{Kind: jobType, Priority: int(priority), Process: func(partialJob *model.PartialJob, job *model.Job, backend jobs.Backend) model.JobResult {
		// A standalone PartialJob has no Job, and the FFI passes values, so
		// the processor gets an empty one rather than a nil it cannot see.
		if job == nil {
			job = &model.Job{}
		}
		result, err := processor.Process(*partialJob, *job)
		if err != nil {
			//fmt.Printf("JOBS: Processor for %s returned error: %v\n%s", partialJob.Kind, err, debug.Stack())
			return model.JobResult{Status: model.ResultFAILURE, Messages: append(result.Messages, err.Error())}
		}
		//fmt.Printf("JOBS: Processor for %s returned result: %v\n", partialJob.Kind, result)
		return result
	}})

	return nil
}

func (s *JobQueue) Push(cfg model.JobConfiguration, onProgress api.JobListener) model.Job {
	job := jobs.NewJobFromConfiguration(cfg)

	//TODO: pass listener to backend and have it call back on progress updates, not just on job creation

	err := s.backend.PushJobListen(&job, onProgress)
	if err != nil {
		job.Errors = append(job.Errors, err.Error())
		job.StartedAt = time.Now().UnixMilli()
		job.FinishedAt = job.StartedAt
		job.BaseJob.Status = model.StatusFAILED

		return job
	}

	return job
}

func (s *JobQueue) PushPartial(cfg model.PartialJobConfiguration) model.PartialJob {
	job := CreatePartial(cfg)

	return s.pushPartial(&job, false)
}

func (s *JobQueue) RepushPartial(id string) model.PartialJob {
	job, err := s.backend.GetPartialJob(id)

	if err != nil || job == nil {
		return model.PartialJob{}
	}

	return s.pushPartial(job, true)
}

func (s *JobQueue) pushPartial(job *model.PartialJob, untake bool) model.PartialJob {
	err := s.backend.PushPartialJob(job, untake)
	if err != nil {
		job.Errors = append(job.Errors, err.Error())
		job.StartedAt = time.Now().UnixMilli()
		job.FinishedAt = job.StartedAt
		job.BaseJob.Status = model.StatusFAILED

		return *job
	}

	return *job
}

func (s *JobQueue) WaitFor(id string) model.Job {
	job, _ := s.backend.GetJob(id)
	if job == nil {
		return model.Job{}
	}

	for job.FinishedAt <= 0 {
		time.Sleep(1000 * time.Millisecond)
		next, _ := s.backend.GetJob(id)
		if next == nil {
			break
		}
		job = next
	}

	return *job
}

func (s *JobQueue) WaitForPartial(id string) model.PartialJob {
	job2, _ := s.backend.GetPartialJob(id)
	if job2 == nil {
		return model.PartialJob{}
	}

	for job2.FinishedAt <= 0 {
		//fmt.Printf("JOBS: waiting for partial job %s to finish, current status: %v\n", job2.Id, job2.Status)
		time.Sleep(1000 * time.Millisecond)
		job3, _ := s.backend.GetPartialJob(id)
		if job3 == nil {
			break
		}
		job2 = job3
	}

	return *job2
}

func (s *JobQueue) Init(jobId string, progress model.InitProgress) {
	s.backend.InitJob(jobId, progress.Total, []model.ProgressUpdate{})
	s.backend.SetProgressDetails(jobId, progress.Details)
}

func (s *JobQueue) UpdatePartial(id string, delta int32) {
	s.backend.UpdatePartialJob(id, int(delta))
}

func (s *JobQueue) Outputs(id string, outputs model.SetOutputs) {
	s.backend.SetOutputs(id, outputs.Outputs)
}

// Cancel dismisses a Job: queued PartialJobs are dropped, running ones are
// left to finish, and the Job winds down once the last of them reports.
// The CancelListener of every started JobQueue sharing the backend is
// notified asynchronously, this one included, so processors running
// PartialJobs of the Job can stop early wherever they run.
func (s *JobQueue) Cancel(id string) bool {
	cancelled, err := s.backend.Cancel(id)
	return err == nil && cancelled
}

func (s *JobQueue) notifyCancelListener(jobID string) {
	if listener := s.cancelListener.Load(); listener != nil {
		(*listener).OnCancel(jobID)
	}
}

func (s *JobQueue) OnCancel(listener api.CancelListener) {
	s.cancelListener.Store(&listener)
}

// Delete retires a settled Job ahead of its TTL. Any other Job is left
// alone: its PartialJobs, cleanup included, may still be queued or running,
// and pulling the Job out from under them is what Cancel is for. It goes through the runner so
// the Job's finalize processor runs exactly as it does on TTL expiry.
func (s *JobQueue) Delete(id string) bool {
	job, err := s.backend.GetJob(id)
	if err != nil || job == nil || !jobs.IsSettled(job) {
		return false
	}
	return s.runner.DeleteJob(job) == nil
}

func (s *JobQueue) Get(id string) (model.Job, bool) {
	job, err := s.backend.GetJob(id)
	if err != nil || job == nil {
		return model.Job{}, false
	}
	return *job, true
}

func (s *JobQueue) GetPartial(id string) (model.PartialJob, bool) {
	job, err := s.backend.GetPartialJob(id)
	if err != nil || job == nil {
		return model.PartialJob{}, false
	}
	return *job, true
}

func (s *JobQueue) List() model.JobList {
	jobs, _ := s.backend.GetJobs()
	return model.JobList{Jobs: values(jobs)}
}

func (s *JobQueue) Taken() model.PartialJobList {
	partialJobs, _ := s.backend.GetTaken()
	return model.PartialJobList{PartialJobs: values(partialJobs)}
}

func (s *JobQueue) Failed() model.PartialJobList {
	partialJobs, _ := s.backend.GetFailed()
	return model.PartialJobList{PartialJobs: values(partialJobs)}
}

// Rpc serves a LOCAL queue to xtralink executors in rpc client mode. A Redis
// queue is not served: executors reach it directly.
func (s *JobQueue) Rpc(request string) string {
	if _, local := s.backend.(*jobs.MemoryBackend); !s.started || !local {
		return string(jobs.RPCUnavailable([]byte(request), "job queue is not served by this process"))
	}
	return string(jobs.NewRPCHandler(s.backend).Handle([]byte(request)))
}

func values[T any](pointers []*T) []T {
	result := make([]T, 0, len(pointers))
	for _, pointer := range pointers {
		if pointer != nil {
			result = append(result, *pointer)
		}
	}
	return result
}

func CreatePartial(cfg model.PartialJobConfiguration) model.PartialJob {
	job := *jobs.NewPartialJob(
		uuid.NewString(),
		cfg.Kind,
		cfg.Priority,
		cfg.PartOf,
	)
	job.Progress = cfg.Progress
	job.ProgressUpdates = cfg.ProgressUpdates
	job.Context = cfg.Context
	job.Sequence = cfg.Sequence

	return job
}
