package jobs

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ldproxy/xtralink/model"
)

func keyedJob(kind, worker, key string, policy model.OnConflict, inputs map[string]any) model.Job {
	exclusive := true
	return NewJobFromConfiguration(model.JobConfiguration{
		Kind: kind, Priority: 1, Partials: []string{worker}, Inputs: inputs,
		Exclusive: &exclusive, ExclusiveKey: &key, OnConflict: &policy,
	})
}

// waitWithoutPromoting stores job on its slot's waiting list and leaves it
// there, as a crash between appending and promoting would, so the slot is
// free while a Job waits for it.
func waitWithoutPromoting(t *testing.T, b Backend, job *model.Job) {
	t.Helper()
	switch b := b.(type) {
	case *MemoryBackend:
		b.mu.Lock()
		defer b.mu.Unlock()
		stored := b.storeLocked(job, NoopJobListener{})
		b.waiting[slotOf(stored)] = append(b.waiting[slotOf(stored)], stored.Id)
	case *RedisBackend:
		ctx := context.Background()
		if err := b.store(ctx, job, NoopJobListener{}); err != nil {
			t.Fatalf("store: %v", err)
		}
		if err := b.client.RPush(ctx, b.keyWaiting+slotOf(job), job.Id).Err(); err != nil {
			t.Fatalf("RPUSH: %v", err)
		}
	default:
		t.Fatalf("no waiting list to append to in %T", b)
	}
}

func failureOf(job *model.Job) map[string]any {
	failure, _ := outputValue(job.Outputs, "failure").(map[string]any)
	return failure
}

func assertRejected(t *testing.T, b Backend, jobID, detail string) {
	t.Helper()
	job := jobOf(t, b, jobID)
	if job.Status != model.StatusFAILED || !IsSettled(job) {
		t.Errorf("rejected job status=%s settled=%v, want settled FAILED", job.Status, IsSettled(job))
	}
	if len(job.Errors) != 1 || job.Errors[0] != detail {
		t.Errorf("rejected job errors = %q, want [%q]", job.Errors, detail)
	}
	failure := failureOf(job)
	if failure["status"] != float64(409) || failure["detail"] != detail {
		t.Errorf("failure output = %v, want status 409 and detail %q", failure, detail)
	}
	if _, ok := failure["type"]; ok {
		t.Errorf("failure output = %v, want no type", failure)
	}
}

func TestExclusiveKey_KindsWithTheSameKeyShareASlot(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b Backend) {
		worker, key := uniqueType("worker"), uniqueType("nba")
		delivery := keyedJob(uniqueType("delivery"), worker, key, model.OnConflictqueue, nil)
		change := keyedJob(uniqueType("change"), worker, key, model.OnConflictqueue, nil)
		other := keyedJob(delivery.Kind, worker, key+"-other", model.OnConflictqueue, nil)
		pushAll(t, b, &delivery, &change, &other)

		got := openPartOf(t, b, worker)
		if len(got) != 2 || !slices.Contains(got, delivery.Id) || !slices.Contains(got, other.Id) {
			t.Fatalf("queued partials belong to %v, want the first job's and the other key's", got)
		}

		for range 2 {
			runOne(t, b, worker, nil, false)
		}
		if got := openPartOf(t, b, worker); len(got) != 1 || got[0] != change.Id {
			t.Fatalf("after the first settled, queued partials belong to %v, want the second kind's job", got)
		}
		runOne(t, b, worker, nil, false)
		if got := jobOf(t, b, change.Id); got.Status != model.StatusSUCCESSFUL {
			t.Errorf("second kind's job status = %s, want SUCCESSFUL", got.Status)
		}
	})
}

func TestExclusiveKey_NeverSharesASlotWithAKind(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b Backend) {
		worker, name := uniqueType("worker"), uniqueType("nba")
		byKind := exclusiveJob(name, worker, model.OnConflictqueue)
		byKey := keyedJob(uniqueType("change"), worker, name, model.OnConflictqueue, nil)
		pushAll(t, b, &byKind, &byKey)

		if got := openPartOf(t, b, worker); len(got) != 2 {
			t.Errorf("queued partials belong to %v, want both jobs'", got)
		}

		prefixed := exclusiveJob(keySlotPrefix+name, worker, model.OnConflictqueue)
		if err := b.PushJob(&prefixed); err == nil || !strings.Contains(err.Error(), keySlotPrefix) {
			t.Errorf("push of an exclusive kind named like a key slot: err = %v, want it rejected", err)
		}
	})
}

func TestOnConflictFail_RejectsAJobWhoseSlotIsHeld(t *testing.T) {
	cases := map[string]func(kind, worker string) model.Job{
		"key": func(kind, worker string) model.Job {
			return keyedJob(kind, worker, "nba-"+worker, model.OnConflictfail, nil)
		},
		"kind": func(kind, worker string) model.Job {
			return exclusiveJob(kind, worker, model.OnConflictfail)
		},
	}
	for name, newJob := range cases {
		t.Run(name, func(t *testing.T) {
			forBothBackends(t, func(t *testing.T, b Backend) {
				kind, worker := uniqueType("change"), uniqueType("worker")
				holder := newJob(kind, worker)
				holder.OnConflict = ptr(model.OnConflictqueue)
				pushAll(t, b, &holder)

				refused := newJob(kind, worker)
				refused.Setup = NewPartialJob("setup-"+refused.Id, SetupKind(kind), 1, refused.Id)
				refused.Cleanup = NewPartialJob("cleanup-"+refused.Id, CleanupKind(kind), 1, refused.Id)
				pushAll(t, b, &refused)

				subject := `exclusive kind "` + kind + `"`
				if name == "key" {
					subject = `exclusive key "nba-` + worker + `"`
				}
				assertRejected(t, b, refused.Id, subject+" is held by job "+holder.Id)

				for _, queue := range []string{worker, SetupKind(kind), CleanupKind(kind)} {
					for _, jobID := range openPartOf(t, b, queue) {
						if jobID == refused.Id {
							t.Errorf("rejected job has a partial queued in %s", queue)
						}
					}
				}

				runOne(t, b, worker, nil, false)
				if got := jobOf(t, b, holder.Id); got.Status != model.StatusSUCCESSFUL {
					t.Errorf("holder status = %s, want SUCCESSFUL", got.Status)
				}
				if got := openPartOf(t, b, worker); len(got) != 0 {
					t.Errorf("after the holder settled, queued partials belong to %v, want none", got)
				}
			})
		})
	}
}

func TestOnConflictFail_DoesNotOvertakeWaitingJobs(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b Backend) {
		worker, key := uniqueType("worker"), uniqueType("nba")
		waiting := keyedJob(uniqueType("delivery"), worker, key, model.OnConflictqueue, nil)
		waitWithoutPromoting(t, b, &waiting)

		refused := keyedJob(uniqueType("change"), worker, key, model.OnConflictfail, nil)
		pushAll(t, b, &refused)

		assertRejected(t, b, refused.Id, `exclusive key "`+key+`" has waiting jobs`)
		if got := openPartOf(t, b, worker); len(got) != 1 || got[0] != waiting.Id {
			t.Errorf("queued partials belong to %v, want the waiting job's", got)
		}
	})
}

func TestOnConflictFail_RunsAndHoldsAFreeSlot(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b Backend) {
		worker, key := uniqueType("worker"), uniqueType("nba")
		runs := keyedJob(uniqueType("change"), worker, key, model.OnConflictfail, nil)
		next := keyedJob(uniqueType("delivery"), worker, key, model.OnConflictqueue, nil)
		pushAll(t, b, &runs, &next)

		if got := openPartOf(t, b, worker); len(got) != 1 || got[0] != runs.Id {
			t.Fatalf("queued partials belong to %v, want only the fail job's", got)
		}
		runOne(t, b, worker, nil, false)
		if got := jobOf(t, b, runs.Id); got.Status != model.StatusSUCCESSFUL {
			t.Errorf("fail job status = %s, want SUCCESSFUL", got.Status)
		}
		if got := openPartOf(t, b, worker); len(got) != 1 || got[0] != next.Id {
			t.Errorf("after the fail job settled, queued partials belong to %v, want the next job's", got)
		}
	})
}

func TestExclusiveKey_IsResolvedOnPush(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b Backend) {
		worker, id := uniqueType("worker"), uniqueType("id")

		job := keyedJob(uniqueType("change"), worker, "nba-${inputs.id}", model.OnConflictqueue, map[string]any{"id": id})
		pushAll(t, b, &job)
		if got := jobOf(t, b, job.Id).ExclusiveKey; got == nil || *got != "nba-"+id {
			t.Errorf("stored exclusiveKey = %v, want nba-%s", got, id)
		}

		kind := uniqueType("delivery")
		if err := b.RegisterKind(kind, KindDefaults{
			Partials: []string{worker}, Exclusive: ptr(true), ExclusiveKey: ptr("nba-${inputs.id}"),
		}); err != nil {
			t.Fatalf("RegisterKind: %v", err)
		}
		bare := NewJobFromConfiguration(model.JobConfiguration{Kind: kind, Priority: 1, Inputs: map[string]any{"id": id}})
		pushAll(t, b, &bare)
		if got := jobOf(t, b, bare.Id).ExclusiveKey; got == nil || *got != "nba-"+id {
			t.Errorf("exclusiveKey from the registry = %v, want nba-%s", got, id)
		}
		if got := openPartOf(t, b, worker); len(got) != 1 || got[0] != job.Id {
			t.Errorf("queued partials belong to %v, want only the first job's: both resolve to one key", got)
		}
	})
}

func TestExclusiveKey_UnresolvableKeyRejectsThePush(t *testing.T) {
	cases := map[string]struct {
		template string
		inputs   map[string]any
	}{
		"missing input": {"nba-${inputs.id}", nil},
		"empty":         {"${inputs.id}", map[string]any{"id": ""}},
		"not a string":  {"${inputs.id}", map[string]any{"id": 5}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			forBothBackends(t, func(t *testing.T, b Backend) {
				kind := uniqueType("change")
				job := keyedJob(kind, uniqueType("worker"), c.template, model.OnConflictqueue, c.inputs)
				err := b.PushJob(&job)
				if err == nil || !strings.Contains(err.Error(), kind) || !strings.Contains(err.Error(), c.template) {
					t.Errorf("err = %v, want one naming %s and %s", err, kind, c.template)
				}
				if stored, _ := b.GetJob(job.Id); stored != nil {
					t.Error("rejected push stored the job")
				}
			})
		})
	}
}

func TestExclusiveKey_InvalidCombinationsAreRejected(t *testing.T) {
	cases := map[string]struct {
		configure func(job *model.Job)
		want      string
	}{
		"key without exclusive": {func(job *model.Job) { job.Exclusive = ptr(false) }, "exclusiveKey requires exclusive"},
		"key with carryOutputs": {func(job *model.Job) { job.CarryOutputs = &[]string{"cursor"} }, "carryOutputs"},
		"key with skipNew":      {func(job *model.Job) { job.OnConflict = ptr(model.OnConflictskipNew) }, "queue or fail"},
		"key with skipWaiting":  {func(job *model.Job) { job.OnConflict = ptr(model.OnConflictskipWaiting) }, "queue or fail"},
		"fail without exclusive": {func(job *model.Job) {
			job.ExclusiveKey = nil
			job.Exclusive = nil
			job.OnConflict = ptr(model.OnConflictfail)
		}, "onConflict fail requires exclusive"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			forBothBackends(t, func(t *testing.T, b Backend) {
				job := keyedJob(uniqueType("change"), uniqueType("worker"), "nba-1", model.OnConflictqueue, nil)
				c.configure(&job)
				if err := b.PushJob(&job); err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("err = %v, want one containing %q", err, c.want)
				}
			})
		})
	}
}

func TestReleaseStaleSlots_FreesAKeySlotHeldByAMissingJob(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b Backend) {
		worker, key := uniqueType("worker"), uniqueType("nba")
		active := keyedJob(uniqueType("delivery"), worker, key, model.OnConflictqueue, nil)
		waiting := keyedJob(uniqueType("change"), worker, key, model.OnConflictqueue, nil)
		pushAll(t, b, &active, &waiting)

		if err := b.DoneJob(active.Id); err != nil {
			t.Fatalf("DoneJob: %v", err)
		}
		if err := b.ReleaseStaleSlots(time.Minute); err != nil {
			t.Fatalf("ReleaseStaleSlots: %v", err)
		}
		if !slices.Contains(openPartOf(t, b, worker), waiting.Id) {
			t.Error("waiting job not promoted after its key slot was freed")
		}
	})
}

func TestExclusiveKey_ConcurrentQueueAndFailPushesNeverRunTwoAtOnce(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b Backend) {
		worker, key := uniqueType("worker"), uniqueType("nba")
		kinds := []string{uniqueType("delivery"), uniqueType("change"), uniqueType("receipt")}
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

		var queued, failing sync.Map
		var pushing sync.WaitGroup
		for p := range pushers {
			pushing.Add(1)
			go func() {
				defer pushing.Done()
				for i := range perPusher {
					policy := model.OnConflictqueue
					if (p+i)%3 == 0 {
						policy = model.OnConflictfail
					}
					job := keyedJob(kinds[(p+i)%len(kinds)], worker, key, policy, nil)
					job.Partials = []string{worker, worker}
					if err := b.PushJob(&job); err != nil {
						t.Errorf("PushJob: %v", err)
						return
					}
					if policy == model.OnConflictfail {
						failing.Store(job.Id, true)
					} else {
						queued.Store(job.Id, true)
					}
					time.Sleep(time.Millisecond)
				}
			}()
		}
		pushing.Wait()

		deadline := time.Now().Add(20 * time.Second)
		for {
			pending := 0
			queued.Range(func(id, _ any) bool {
				if job, _ := b.GetJob(id.(string)); job == nil || !IsSettled(job) || job.Status != model.StatusSUCCESSFUL {
					pending++
				}
				return true
			})
			failing.Range(func(id, _ any) bool {
				if job, _ := b.GetJob(id.(string)); job == nil || !IsSettled(job) {
					pending++
				}
				return true
			})
			if pending == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%d jobs still pending", pending)
			}
			time.Sleep(10 * time.Millisecond)
		}

		failing.Range(func(id, _ any) bool {
			job, _ := b.GetJob(id.(string))
			if job.Status == model.StatusFAILED && failureOf(job)["status"] != float64(409) {
				t.Errorf("fail job %s failed without a 409: errors %q", job.Id, job.Errors)
			}
			return true
		})
		if n := overlaps.Load(); n > 0 {
			t.Errorf("partials of two different jobs ran at once %d times", n)
		}
	})
}

func ptr[T any](value T) *T {
	return &value
}
