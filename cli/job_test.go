package cli

import (
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/lib/jobs"
)

func newJobPushContext(general app.GeneralConfig) (*app.AppContext, *jobs.MemoryBackend) {
	backend := jobs.NewMemoryBackend()
	return &app.AppContext{
		Logger:   zerolog.Nop(),
		Settings: &app.Settings{General: general},
		Jobs:     backend,
	}, backend
}

func TestJobPushCmd_LocalQueueIsError(t *testing.T) {
	appCtx, backend := newJobPushContext(app.GeneralConfig{Queue: "local"})

	err := (&JobPushCmd{Kind: "demo", Priority: 1000}).Run(appCtx)
	if err == nil || !strings.Contains(err.Error(), "only be pushed to a redis or rpc queue") {
		t.Fatalf("err = %v, want the local queue to be refused", err)
	}
	if pushed, _ := backend.GetJobs(); len(pushed) != 0 {
		t.Errorf("pushed %d jobs onto a queue that dies with the process", len(pushed))
	}
}

func TestJobPushCmd_RPCServerModeIsError(t *testing.T) {
	appCtx, _ := newJobPushContext(app.GeneralConfig{Queue: "rpc", RPC: app.RPCConfig{Listen: "127.0.0.1:0"}})

	err := (&JobPushCmd{Kind: "demo", Priority: 1000}).Run(appCtx)
	if err == nil || !strings.Contains(err.Error(), "settings.rpc.url is required") {
		t.Fatalf("err = %v, want rpc server mode to be refused", err)
	}
}

func TestJobPushCmd_SharedQueuePushes(t *testing.T) {
	for _, general := range []app.GeneralConfig{
		{Queue: "redis"},
		{Queue: "rpc", RPC: app.RPCConfig{URL: "http://127.0.0.1:1"}},
	} {
		appCtx, backend := newJobPushContext(general)

		if err := (&JobPushCmd{Kind: "demo", Priority: 1000}).Run(appCtx); err != nil {
			t.Fatalf("queue %s: Run: %v", general.Queue, err)
		}
		if pushed, _ := backend.GetJobs(); len(pushed) != 1 {
			t.Errorf("queue %s: pushed %d jobs, want 1", general.Queue, len(pushed))
		}
	}
}
