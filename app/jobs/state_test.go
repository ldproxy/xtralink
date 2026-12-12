package jobs

import (
	"testing"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/model"
)

func TestGetState_ReturnsTheBackendsRunState(t *testing.T) {
	backend := &fakeBackend{runState: &model.RunState{JobId: "job-1"}}

	state, err := GetState(&app.AppContext{Jobs: backend}, "sync")
	if err != nil || state == nil || state.JobId != "job-1" {
		t.Errorf("GetState = %+v, %v, want job-1's state", state, err)
	}
}

func TestResetState_ResetsTheKind(t *testing.T) {
	backend := &fakeBackend{}

	if err := ResetState(&app.AppContext{Jobs: backend}, "sync"); err != nil {
		t.Fatalf("ResetState: %v", err)
	}
	if backend.resetRunState != "sync" {
		t.Errorf("reset %q, want sync", backend.resetRunState)
	}
}
