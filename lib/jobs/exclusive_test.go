package jobs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ldproxy/xtralink/model"
)

func exclusiveJob(kind, worker string, policy model.OnConflict, carryOutputs ...string) model.Job {
	exclusive := true
	cfg := model.JobConfiguration{Kind: kind, Priority: 1, Partials: []string{worker}, Exclusive: &exclusive, OnConflict: &policy}
	if len(carryOutputs) > 0 {
		cfg.CarryOutputs = &carryOutputs
	}
	return NewJobFromConfiguration(cfg)
}

func pushAll(t *testing.T, b Backend, jobs ...*model.Job) {
	t.Helper()
	for _, job := range jobs {
		if err := b.PushJob(job); err != nil {
			t.Fatalf("PushJob: %v", err)
		}
	}
}

// openPartOf returns the Jobs the queued PartialJobs of worker belong to.
func openPartOf(t *testing.T, b Backend, worker string) []string {
	t.Helper()
	open, err := b.GetOpen(worker)
	if err != nil {
		t.Fatalf("GetOpen: %v", err)
	}
	jobIDs := make([]string, len(open))
	for i, partialJob := range open {
		jobIDs[i] = partialJob.PartOf
	}
	return jobIDs
}

// runOne takes worker's next PartialJob and finishes it, setting outputs
// first, or failing it for good if fail is set.
func runOne(t *testing.T, b Backend, worker string, outputs map[string]any, fail bool) *model.PartialJob {
	t.Helper()
	partialJob, err := b.Take(worker, "test")
	if err != nil || partialJob == nil {
		t.Fatalf("Take(%s) = %v, %v", worker, partialJob, err)
	}
	_ = b.StartJob(partialJob.PartOf)
	for key, value := range outputs {
		if err := b.SetOutput(partialJob.PartOf, key, model.OutputValue{Value: value}); err != nil {
			t.Fatalf("SetOutput: %v", err)
		}
	}
	if fail {
		if err := b.Error(partialJob.Id, "broke", false); err != nil {
			t.Fatalf("Error: %v", err)
		}
		return partialJob
	}
	_ = b.UpdatePartialJob(partialJob.Id, 1)
	if err := b.Done(partialJob.Id); err != nil {
		t.Fatalf("Done: %v", err)
	}
	return partialJob
}

func jobOf(t *testing.T, b Backend, id string) *model.Job {
	t.Helper()
	job, err := b.GetJob(id)
	if err != nil || job == nil {
		t.Fatalf("GetJob(%s) = %v, %v", id, job, err)
	}
	return job
}

// outputValue reads an OutputValue back from a stored outputs map, where
// it arrives as the generic map JSON decodes it into.
func outputValue(outputs map[string]any, key string) any {
	wrapped, _ := outputs[key].(map[string]any)
	return wrapped["value"]
}

func previousOf(t *testing.T, b Backend, jobID string) map[string]any {
	t.Helper()
	previous, _ := jobOf(t, b, jobID).Inputs[previousInput].(map[string]any)
	return previous
}

func TestExclusive_SecondJobWaitsUntilTheFirstSettles(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b Backend) {
		kind, worker := uniqueType("exclusive"), uniqueType("worker")
		first, second := exclusiveJob(kind, worker, model.OnConflictqueue), exclusiveJob(kind, worker, model.OnConflictqueue)
		pushAll(t, b, &first, &second)

		if got := openPartOf(t, b, worker); len(got) != 1 || got[0] != first.Id {
			t.Fatalf("queued partials belong to %v, want only the first job's", got)
		}
		if waiting := jobOf(t, b, second.Id); waiting.Status != model.StatusACCEPTED || waiting.Progress.Total != 0 {
			t.Errorf("waiting job status=%s total=%d, want ACCEPTED with nothing queued", waiting.Status, waiting.Progress.Total)
		}

		runOne(t, b, worker, nil, false)

		if got := openPartOf(t, b, worker); len(got) != 1 || got[0] != second.Id {
			t.Fatalf("after the first settled, queued partials belong to %v, want the second job's", got)
		}
		runOne(t, b, worker, nil, false)
		if got := jobOf(t, b, second.Id); got.Status != model.StatusSUCCESSFUL {
			t.Errorf("second job status = %s, want SUCCESSFUL", got.Status)
		}
	})
}

// Exclusivity is per kind: a non-exclusive Job of the same kind ignores
// the slot.
func TestExclusive_NonExclusiveJobOfTheKindIgnoresTheSlot(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b Backend) {
		kind, worker := uniqueType("exclusive"), uniqueType("worker")
		exclusive := exclusiveJob(kind, worker, model.OnConflictqueue)
		plain := NewJobFromConfiguration(model.JobConfiguration{Kind: kind, Priority: 1, Partials: []string{worker}})
		pushAll(t, b, &exclusive, &plain)

		if got := openPartOf(t, b, worker); len(got) != 2 {
			t.Errorf("queued partials belong to %v, want both jobs'", got)
		}
	})
}

func TestExclusive_ConcurrentPushesAndSweepsNeverRunTwoAtOnce(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b Backend) {
		kind, worker := uniqueType("exclusive"), uniqueType("worker")
		const pushers, perPusher = 4, 6

		var mu sync.Mutex
		running := map[string]int{}
		var overlaps atomic.Int32
		process := func(partialJob *model.PartialJob, _ *model.Job, backend Backend) model.JobResult {
			mu.Lock()
			for other, n := range running {
				if other != partialJob.PartOf && n > 0 {
					overlaps.Add(1)
				}
			}
			running[partialJob.PartOf]++
			mu.Unlock()

			time.Sleep(2 * time.Millisecond)

			mu.Lock()
			running[partialJob.PartOf]--
			mu.Unlock()
			_ = backend.UpdatePartialJob(partialJob.Id, 1)
			return model.Success()
		}

		runners := []*Runner{fastRunner(b), fastRunner(b)}
		for _, r := range runners {
			r.Concurrency = 4
			r.Register(&JobProcessor{Kind: worker, Priority: 1, Process: process})
		}
		ctx, cancel := context.WithCancel(context.Background())
		var stopped sync.WaitGroup
		for _, r := range runners {
			stopped.Add(1)
			go func() { defer stopped.Done(); _ = r.Run(ctx) }()
		}
		defer func() { cancel(); stopped.Wait() }()

		// The sweep runs alongside with no grace at all, so it frees the
		// slot of every settled holder and every promoter's placeholder it
		// sees, racing each release and promotion in flight.
		sweeping, stopSweeping := context.WithCancel(context.Background())
		var swept sync.WaitGroup
		swept.Add(1)
		go func() {
			defer swept.Done()
			for sweeping.Err() == nil {
				if err := b.ReleaseStaleSlots(0); err != nil {
					t.Errorf("ReleaseStaleSlots: %v", err)
					return
				}
				time.Sleep(time.Millisecond)
			}
		}()
		defer func() { stopSweeping(); swept.Wait() }()

		exclusive := true
		var ids sync.Map
		var pushing sync.WaitGroup
		for range pushers {
			pushing.Add(1)
			go func() {
				defer pushing.Done()
				for range perPusher {
					job := NewJobFromConfiguration(model.JobConfiguration{
						Kind: kind, Priority: 1, Partials: []string{worker, worker}, Exclusive: &exclusive,
					})
					if err := b.PushJob(&job); err != nil {
						t.Errorf("PushJob: %v", err)
						return
					}
					ids.Store(job.Id, true)
					time.Sleep(time.Millisecond)
				}
			}()
		}
		pushing.Wait()

		deadline := time.Now().Add(20 * time.Second)
		for {
			settled := 0
			ids.Range(func(id, _ any) bool {
				if job, _ := b.GetJob(id.(string)); job != nil && IsSettled(job) && job.Status == model.StatusSUCCESSFUL {
					settled++
				}
				return true
			})
			if settled == pushers*perPusher {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("only %d of %d jobs ran to success", settled, pushers*perPusher)
			}
			time.Sleep(10 * time.Millisecond)
		}

		if n := overlaps.Load(); n > 0 {
			t.Errorf("partials of two different jobs ran at once %d times", n)
		}
	})
}

func TestExclusive_OnConflictPicksTheJobToRun(t *testing.T) {
	cases := []struct {
		policy     model.OnConflict
		runs       int // index into the three waiting jobs
		superseded []int
	}{
		{model.OnConflictqueue, 0, nil},
		{model.OnConflictskipNew, 0, []int{1, 2}},
		{model.OnConflictskipWaiting, 2, []int{0, 1}},
	}
	for _, c := range cases {
		t.Run(string(c.policy), func(t *testing.T) {
			forBothBackends(t, func(t *testing.T, b Backend) {
				kind, worker := uniqueType("exclusive"), uniqueType("worker")
				active := exclusiveJob(kind, worker, c.policy)
				waiting := []model.Job{exclusiveJob(kind, worker, c.policy), exclusiveJob(kind, worker, c.policy), exclusiveJob(kind, worker, c.policy)}
				pushAll(t, b, &active, &waiting[0], &waiting[1], &waiting[2])

				for _, job := range waiting {
					if got := jobOf(t, b, job.Id).Status; got != model.StatusACCEPTED {
						t.Errorf("before promotion status = %s, want ACCEPTED", got)
					}
				}

				runOne(t, b, worker, nil, false)

				runs := waiting[c.runs].Id
				if got := openPartOf(t, b, worker); len(got) != 1 || got[0] != runs {
					t.Errorf("queued partials belong to %v, want job %d's", got, c.runs)
				}
				for i, job := range waiting {
					got := jobOf(t, b, job.Id)
					switch {
					case i == c.runs:
					case slices.Contains(c.superseded, i):
						want := "superseded by " + runs
						if got.Status != model.StatusDISMISSED || !IsSettled(got) || len(got.Errors) != 1 || got.Errors[0] != want {
							t.Errorf("job %d: status=%s settled=%v errors=%q, want settled DISMISSED with %q", i, got.Status, IsSettled(got), got.Errors, want)
						}
					default:
						if got.Status != model.StatusACCEPTED {
							t.Errorf("job %d: status = %s, want still ACCEPTED", i, got.Status)
						}
					}
				}
			})
		})
	}
}

func TestExclusive_CancelOfAWaitingJobSettlesItWithoutReleasing(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b Backend) {
		kind, worker := uniqueType("exclusive"), uniqueType("worker")
		active, waiting := exclusiveJob(kind, worker, model.OnConflictqueue), exclusiveJob(kind, worker, model.OnConflictqueue)
		pushAll(t, b, &active, &waiting)

		if ok, err := b.Cancel(waiting.Id); !ok || err != nil {
			t.Fatalf("Cancel = %v, %v", ok, err)
		}
		if got := jobOf(t, b, waiting.Id); got.Status != model.StatusDISMISSED || !IsSettled(got) || len(got.Errors) != 0 {
			t.Errorf("cancelled waiting job status=%s settled=%v errors=%q, want settled DISMISSED without errors", got.Status, IsSettled(got), got.Errors)
		}
		if got := openPartOf(t, b, worker); len(got) != 1 || got[0] != active.Id {
			t.Errorf("queued partials belong to %v, want only the active job's", got)
		}

		runOne(t, b, worker, nil, false)
		if got := openPartOf(t, b, worker); len(got) != 0 {
			t.Errorf("cancelled job promoted anyway: queued partials belong to %v", got)
		}
	})
}

func TestExclusive_CancelOfTheActiveJobPromotesTheNext(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b Backend) {
		kind, worker := uniqueType("exclusive"), uniqueType("worker")
		active, waiting := exclusiveJob(kind, worker, model.OnConflictqueue), exclusiveJob(kind, worker, model.OnConflictqueue)
		pushAll(t, b, &active, &waiting)

		if ok, err := b.Cancel(active.Id); !ok || err != nil {
			t.Fatalf("Cancel = %v, %v", ok, err)
		}
		if got := openPartOf(t, b, worker); len(got) != 1 || got[0] != waiting.Id {
			t.Errorf("queued partials belong to %v, want the next job's", got)
		}
	})
}

func TestExclusive_RunStateCarriesTheLastSuccessfulOutputs(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b Backend) {
		kind, worker := uniqueType("exclusive"), uniqueType("worker")
		newJob := func() model.Job { return exclusiveJob(kind, worker, model.OnConflictqueue, "cursor", "etag") }

		first := newJob()
		pushAll(t, b, &first)
		if previous := previousOf(t, b, first.Id); previous != nil {
			t.Errorf("first job got _previous %v without any run state", previous)
		}

		// Pushed while the first one runs, so it has to see the first one's
		// outputs: injection happens at promotion.
		second := newJob()
		pushAll(t, b, &second)
		runOne(t, b, worker, map[string]any{"cursor": 1, "other": "x"}, false)

		state, err := b.GetRunState(kind)
		if err != nil || state == nil {
			t.Fatalf("GetRunState = %v, %v", state, err)
		}
		if state.JobId != first.Id || state.FinishedAt <= 0 || len(state.Outputs) != 1 || outputValue(state.Outputs, "cursor") != float64(1) {
			t.Errorf("run state = %+v, want the first job's cursor and nothing else", state)
		}

		previous := previousOf(t, b, second.Id)
		previousOutputs, _ := previous["outputs"].(map[string]any)
		if previous["jobId"] != first.Id || outputValue(previousOutputs, "cursor") != float64(1) {
			t.Errorf("second job's _previous = %v, want the first job's cursor", previous)
		}

		third := newJob()
		pushAll(t, b, &third)
		runOne(t, b, worker, map[string]any{"cursor": 2}, true)
		if state, _ := b.GetRunState(kind); state == nil || state.JobId != first.Id {
			t.Errorf("after a failed run the state is %+v, want the first job's still", state)
		}
		if previous := previousOf(t, b, third.Id); previous["jobId"] != first.Id {
			t.Errorf("job after a failed run got _previous %v, want the first job's", previous)
		}

		if err := b.DoneJob(first.Id); err != nil {
			t.Fatalf("DoneJob: %v", err)
		}
		if state, _ := b.GetRunState(kind); state == nil || state.JobId != first.Id {
			t.Errorf("run state = %+v after its job was removed, want it kept", state)
		}

		runOne(t, b, worker, nil, false)
		if err := b.ResetRunState(kind); err != nil {
			t.Fatalf("ResetRunState: %v", err)
		}
		if state, _ := b.GetRunState(kind); state != nil {
			t.Errorf("run state = %+v after reset, want none", state)
		}
		fourth := newJob()
		pushAll(t, b, &fourth)
		if previous := previousOf(t, b, fourth.Id); previous != nil {
			t.Errorf("job after a reset got _previous %v", previous)
		}
	})
}

func TestPushJob_RejectsReservedInputsAndCarryWithoutExclusive(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b Backend) {
		worker := uniqueType("worker")
		reserved := NewJobFromConfiguration(model.JobConfiguration{
			Kind: uniqueType("job"), Priority: 1, Partials: []string{worker}, Inputs: map[string]any{previousInput: "mine"},
		})
		if err := b.PushJob(&reserved); err == nil || !strings.Contains(err.Error(), previousInput) {
			t.Errorf("push with inputs.%s: err = %v, want it rejected", previousInput, err)
		}

		carry := []string{"cursor"}
		notExclusive := NewJobFromConfiguration(model.JobConfiguration{
			Kind: uniqueType("job"), Priority: 1, Partials: []string{worker}, CarryOutputs: &carry,
		})
		if err := b.PushJob(&notExclusive); err == nil || !strings.Contains(err.Error(), "requires exclusive") {
			t.Errorf("push with carryOutputs but not exclusive: err = %v, want it rejected", err)
		}

		if got := openPartOf(t, b, worker); len(got) != 0 {
			t.Errorf("rejected pushes queued partials of %v", got)
		}
	})
}

func TestReleaseStaleSlots_FreesASlotHeldByAMissingJob(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b Backend) {
		kind, worker := uniqueType("exclusive"), uniqueType("worker")
		active, waiting := exclusiveJob(kind, worker, model.OnConflictqueue), exclusiveJob(kind, worker, model.OnConflictqueue)
		pushAll(t, b, &active, &waiting)

		// Gone while it holds the slot, as if its process died mid-settle and
		// its retention ran out.
		if err := b.DoneJob(active.Id); err != nil {
			t.Fatalf("DoneJob: %v", err)
		}
		if err := b.ReleaseStaleSlots(time.Minute); err != nil {
			t.Fatalf("ReleaseStaleSlots: %v", err)
		}

		var promoted bool
		for _, jobID := range openPartOf(t, b, worker) {
			promoted = promoted || jobID == waiting.Id
		}
		if !promoted {
			t.Error("waiting job not promoted after its slot was freed")
		}
	})
}

// The sweep reads a stale holder, then a release and promotion install
// the next one before the sweep deletes: the delete has to see that the
// slot changed hands and leave it alone.
func TestRedisBackend_SlotChangesOnlyWhileTheExpectedHolderHoldsIt(t *testing.T) {
	b := requireRedis(t)
	ctx := context.Background()
	kind := uniqueType("exclusive")
	if err := b.client.Set(ctx, b.keySlot+kind, "next-holder", 0).Err(); err != nil {
		t.Fatalf("SET: %v", err)
	}

	for _, next := range []string{"", "someone-else"} {
		if changed, err := b.swapSlot(ctx, kind, "stale-holder", next); changed || err != nil {
			t.Errorf("swapSlot(stale-holder -> %q) = %v, %v, want refused", next, changed, err)
		}
	}
	if holder, _ := b.client.Get(ctx, b.keySlot+kind).Result(); holder != "next-holder" {
		t.Errorf("slot holder = %q, want next-holder untouched", holder)
	}

	if changed, err := b.swapSlot(ctx, kind, "next-holder", ""); !changed || err != nil {
		t.Errorf("swapSlot by the holder itself = %v, %v, want the slot freed", changed, err)
	}
}

// A promoter that died holding the placeholder leaves the slot taken with
// Jobs waiting behind it.
func TestRedisBackend_ReleaseStaleSlotsFreesAnAbandonedPlaceholder(t *testing.T) {
	b := requireRedis(t)
	ctx := context.Background()
	kind, worker := uniqueType("exclusive"), uniqueType("worker")
	abandoned := fmt.Sprintf("%s%d", placeholderPrefix, nowMillis()-time.Hour.Milliseconds())
	if err := b.client.Set(ctx, b.keySlot+kind, abandoned, 0).Err(); err != nil {
		t.Fatalf("SET: %v", err)
	}

	waiting := exclusiveJob(kind, worker, model.OnConflictqueue)
	pushAll(t, b, &waiting)
	if got := openPartOf(t, b, worker); len(got) != 0 {
		t.Fatalf("job started behind a held slot: %v", got)
	}

	if err := b.ReleaseStaleSlots(time.Minute); err != nil {
		t.Fatalf("ReleaseStaleSlots: %v", err)
	}
	if got := openPartOf(t, b, worker); len(got) != 1 || got[0] != waiting.Id {
		t.Errorf("queued partials belong to %v, want the waiting job's", got)
	}
}
