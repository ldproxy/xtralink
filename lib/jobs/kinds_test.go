package jobs

import (
	"bytes"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ldproxy/xtralink/model"
	"github.com/rs/zerolog"
)

func registryOf(entries map[string]*KindDefaults) kindGetter {
	return func(kind string) (*KindDefaults, error) { return entries[kind], nil }
}

func exclusiveDefaults(kind string) KindDefaults {
	exclusive, skipNew := true, model.OnConflictskipNew
	return KindDefaults{Partials: []string{kind}, Exclusive: &exclusive, OnConflict: &skipNew, CarryOutputs: &[]string{"cursor"}}
}

func TestApplyKindDefaults_FillsUnsetFields(t *testing.T) {
	defaults := exclusiveDefaults("sync")
	job := NewJobFromConfiguration(model.JobConfiguration{Kind: "sync"})

	if err := ApplyKindDefaults(&job, registryOf(map[string]*KindDefaults{"sync": &defaults})); err != nil {
		t.Fatalf("ApplyKindDefaults: %v", err)
	}
	if len(job.Partials) != 1 || job.Partials[0] != "sync" {
		t.Errorf("Partials = %v, want [sync]", job.Partials)
	}
	if job.Exclusive == nil || !*job.Exclusive {
		t.Errorf("Exclusive = %v, want true", job.Exclusive)
	}
	if job.OnConflict == nil || *job.OnConflict != model.OnConflictskipNew {
		t.Errorf("OnConflict = %v, want skipNew", job.OnConflict)
	}
	if job.CarryOutputs == nil || len(*job.CarryOutputs) != 1 || (*job.CarryOutputs)[0] != "cursor" {
		t.Errorf("CarryOutputs = %v, want [cursor]", job.CarryOutputs)
	}

	(*job.CarryOutputs)[0] = "changed"
	if (*defaults.CarryOutputs)[0] != "cursor" {
		t.Error("the Job shares its CarryOutputs with the registered defaults")
	}
}

func TestApplyKindDefaults_KeepsSetFields(t *testing.T) {
	defaults := exclusiveDefaults("sync")
	notExclusive, queue := false, model.OnConflictqueue
	job := NewJobFromConfiguration(model.JobConfiguration{
		Kind: "sync", Partials: []string{"other"}, Exclusive: &notExclusive, OnConflict: &queue, CarryOutputs: &[]string{},
	})

	if err := ApplyKindDefaults(&job, registryOf(map[string]*KindDefaults{"sync": &defaults})); err != nil {
		t.Fatalf("ApplyKindDefaults: %v", err)
	}
	if len(job.Partials) != 1 || job.Partials[0] != "other" {
		t.Errorf("Partials = %v, want the pushed [other]", job.Partials)
	}
	if *job.Exclusive || *job.OnConflict != model.OnConflictqueue || len(*job.CarryOutputs) != 0 {
		t.Errorf("exclusive fields = %v, %v, %v, want the pushed ones", *job.Exclusive, *job.OnConflict, *job.CarryOutputs)
	}
}

func TestApplyKindDefaults_UnregisteredKindStaysBare(t *testing.T) {
	job := NewJobFromConfiguration(model.JobConfiguration{Kind: "sync"})

	if err := ApplyKindDefaults(&job, registryOf(nil)); err != nil {
		t.Fatalf("ApplyKindDefaults: %v", err)
	}
	if job.Partials != nil || job.Exclusive != nil || job.OnConflict != nil || job.CarryOutputs != nil {
		t.Errorf("job = %+v, want it untouched", job)
	}
}

func TestApplyKindDefaults_FollowUpsGetExclusiveFieldsOnly(t *testing.T) {
	sync, report := exclusiveDefaults("sync"), exclusiveDefaults("report")
	job := NewJobFromConfiguration(model.JobConfiguration{
		Kind:      "sync",
		FollowUps: []model.JobConfiguration{{Kind: "report", FollowUps: []model.JobConfiguration{{Kind: "sync"}}}},
	})

	if err := ApplyKindDefaults(&job, registryOf(map[string]*KindDefaults{"sync": &sync, "report": &report})); err != nil {
		t.Fatalf("ApplyKindDefaults: %v", err)
	}
	for name, followUp := range map[string]model.Job{"follow-up": job.FollowUps[0], "its follow-up": job.FollowUps[0].FollowUps[0]} {
		if len(followUp.Partials) != 0 {
			t.Errorf("%s: Partials = %v, want none implied", name, followUp.Partials)
		}
		if followUp.Exclusive == nil || !*followUp.Exclusive || followUp.CarryOutputs == nil {
			t.Errorf("%s: exclusive fields = %v, %v, want its kind's", name, followUp.Exclusive, followUp.CarryOutputs)
		}
	}
}

// loggingTo points b's logger at a buffer, for the tests that check what
// the backend warns about.
func loggingTo(t *testing.T, b Backend) *bytes.Buffer {
	t.Helper()
	var logged bytes.Buffer
	switch backend := b.(type) {
	case *MemoryBackend:
		backend.Logger = zerolog.New(&logged)
	case *RedisBackend:
		backend.Logger = zerolog.New(&logged)
	default:
		t.Fatalf("no logger on %T", b)
	}
	return &logged
}

func TestRegisterKind_GetReturnsWhatWasRegistered(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b Backend) {
		kind := uniqueType("sync")
		if got, err := b.GetKind(kind); err != nil || got != nil {
			t.Fatalf("GetKind before registering = %+v, %v, want nil", got, err)
		}

		if err := b.RegisterKind(kind, exclusiveDefaults(kind)); err != nil {
			t.Fatalf("RegisterKind: %v", err)
		}
		got, err := b.GetKind(kind)
		if err != nil || got == nil {
			t.Fatalf("GetKind = %+v, %v", got, err)
		}
		if len(got.Partials) != 1 || got.Partials[0] != kind || got.Exclusive == nil || !*got.Exclusive ||
			*got.OnConflict != model.OnConflictskipNew || (*got.CarryOutputs)[0] != "cursor" {
			t.Errorf("GetKind = %+v, want what was registered", got)
		}
	})
}

func TestGetKinds_ListsEveryRegisteredKind(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b Backend) {
		first, second := uniqueType("sync"), uniqueType("upgrade")
		for _, kind := range []string{first, second} {
			if err := b.RegisterKind(kind, exclusiveDefaults(kind)); err != nil {
				t.Fatalf("RegisterKind(%s): %v", kind, err)
			}
		}

		kinds, err := b.GetKinds()
		if err != nil {
			t.Fatalf("GetKinds: %v", err)
		}
		for _, kind := range []string{first, second} {
			if got := kinds[kind]; got == nil || got.Partials[0] != kind {
				t.Errorf("GetKinds()[%s] = %+v, want its registered entry", kind, got)
			}
		}
	})
}

func TestRegisterKind_OverwritesAndWarnsWhenTheEntryDiffers(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b Backend) {
		logged := loggingTo(t, b)
		kind := uniqueType("sync")

		_ = b.RegisterKind(kind, exclusiveDefaults(kind))
		_ = b.RegisterKind(kind, exclusiveDefaults(kind))
		if logged.Len() > 0 {
			t.Errorf("registering the same defaults again warned: %s", logged)
		}

		if err := b.RegisterKind(kind, KindDefaults{Partials: []string{kind}}); err != nil {
			t.Fatalf("RegisterKind: %v", err)
		}
		if got, _ := b.GetKind(kind); got == nil || got.Exclusive != nil {
			t.Errorf("GetKind = %+v, want the last registration", got)
		}
		if !strings.Contains(logged.String(), `"level":"warn"`) || !strings.Contains(logged.String(), kind) {
			t.Errorf("expected a warning naming %s, logged: %s", kind, logged)
		}
	})
}

func TestPushJob_UnregisteredKindStaysBareAndWarns(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b Backend) {
		logged := loggingTo(t, b)
		kind := uniqueType("ad-hoc")
		job := NewJobFromConfiguration(model.JobConfiguration{Kind: kind, Priority: 1})

		if err := b.PushJob(&job); err != nil {
			t.Fatalf("PushJob: %v", err)
		}
		if taken, err := b.Take(kind, "test"); err != nil || taken != nil {
			t.Errorf("Take = %+v, %v, want nothing queued", taken, err)
		}
		if !strings.Contains(logged.String(), "nothing to run") {
			t.Errorf("expected a warning, logged: %s", logged)
		}
	})
}

func TestPushJob_RegisteredKindRunsItsPartialExclusively(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b Backend) {
		logged := loggingTo(t, b)
		kind := uniqueType("upgrade")
		if err := b.RegisterKind(kind, exclusiveDefaults(kind)); err != nil {
			t.Fatalf("RegisterKind: %v", err)
		}
		queue := model.OnConflictqueue
		first := NewJobFromConfiguration(model.JobConfiguration{Kind: kind, Priority: 1, OnConflict: &queue})
		second := NewJobFromConfiguration(model.JobConfiguration{Kind: kind, Priority: 1, OnConflict: &queue})

		for _, job := range []*model.Job{&first, &second} {
			if err := b.PushJob(job); err != nil {
				t.Fatalf("PushJob: %v", err)
			}
		}

		taken, err := b.Take(kind, "test")
		if err != nil || taken == nil || taken.PartOf != first.Id {
			t.Fatalf("Take = %+v, %v, want the first Job's partial", taken, err)
		}
		if next, _ := b.Take(kind, "test"); next != nil {
			t.Errorf("Take = %+v, want nothing while the first Job holds the slot", next)
		}
		if got, _ := b.GetJob(second.Id); got == nil || got.Exclusive == nil || !*got.Exclusive || got.Status != model.StatusACCEPTED {
			t.Errorf("second Job = %+v, want an exclusive one waiting", got)
		}
		if strings.Contains(logged.String(), "nothing to run") {
			t.Errorf("a registered kind warned: %s", logged)
		}
	})
}

// A follow-up is pushed on settle through the registry as well, with the
// exclusive fields of its kind but never an implied partial.
func TestPushJob_FollowUpsOnSettleGetExclusiveFieldsOnly(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b Backend) {
		kind, worker, next := uniqueType("job"), uniqueType("worker"), uniqueType("next")
		if err := b.RegisterKind(next, exclusiveDefaults(next)); err != nil {
			t.Fatalf("RegisterKind: %v", err)
		}
		job := NewJobFromConfiguration(model.JobConfiguration{
			Kind: kind, Priority: 1, Partials: []string{worker},
			FollowUps: []model.JobConfiguration{{Kind: next, Priority: 1, Cleanup: true}},
		})
		if err := b.PushJob(&job); err != nil {
			t.Fatalf("PushJob: %v", err)
		}

		r := fastRunner(b)
		r.Register(&JobProcessor{Kind: worker, Priority: 1, Process: complete})
		var followUp *model.Job
		runUntil(t, r, 3*time.Second, "the follow-up", func() bool {
			jobs, _ := b.GetJobs()
			for _, j := range jobs {
				if j.Kind == next {
					followUp = j
				}
			}
			return followUp != nil
		})

		if len(followUp.Partials) != 0 {
			t.Errorf("follow-up Partials = %v, want none implied", followUp.Partials)
		}
		if followUp.Exclusive == nil || !*followUp.Exclusive {
			t.Errorf("follow-up Exclusive = %v, want its kind's true", followUp.Exclusive)
		}
	})
}

func TestRPC_KindsAreServedWithoutAllowPush(t *testing.T) {
	owner := NewMemoryBackend()
	remote := remoteOf(t, owner)
	kind := uniqueType("sync")

	if err := remote.RegisterKind(kind, exclusiveDefaults(kind)); err != nil {
		t.Fatalf("RegisterKind: %v", err)
	}
	if got, _ := owner.GetKind(kind); got == nil || got.Exclusive == nil || !*got.Exclusive {
		t.Errorf("owner's entry = %+v, want the registered one", got)
	}
	got, err := remote.GetKind(kind)
	if err != nil || got == nil || got.Partials[0] != kind {
		t.Errorf("remote GetKind = %+v, %v", got, err)
	}
	if kinds, err := remote.GetKinds(); err != nil || kinds[kind] == nil {
		t.Errorf("remote GetKinds = %+v, %v, want %s listed", kinds, err, kind)
	}
	if got, err := remote.GetKind(uniqueType("none")); err != nil || got != nil {
		t.Errorf("remote GetKind of an unregistered kind = %+v, %v, want nil", got, err)
	}
}

// A client that knows nothing about the kind pushes it bare; the owner's
// registry is what makes it run.
func TestRPC_OwnersRegistryFillsAPushedJob(t *testing.T) {
	owner := NewMemoryBackend()
	server := httptest.NewServer(&RPCHandler{Backend: owner, AllowPush: true})
	t.Cleanup(server.Close)
	client := NewRemoteBackend(server.URL)
	kind := uniqueType("upgrade")
	if err := owner.RegisterKind(kind, exclusiveDefaults(kind)); err != nil {
		t.Fatalf("RegisterKind: %v", err)
	}

	job := NewJobFromConfiguration(model.JobConfiguration{Kind: kind, Priority: 1})
	if err := client.PushJob(&job); err != nil {
		t.Fatalf("PushJob: %v", err)
	}

	got, _ := owner.GetJob(job.Id)
	if got == nil || len(got.Partials) != 1 || got.Exclusive == nil || !*got.Exclusive {
		t.Fatalf("owner's Job = %+v, want it filled from the registry", got)
	}
	if taken, _ := owner.Take(kind, "test"); taken == nil || taken.PartOf != job.Id {
		t.Errorf("Take = %+v, want the pushed Job's partial", taken)
	}
}
