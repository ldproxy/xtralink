package workflows

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/ldproxy/xtralink/app"
	appjobs "github.com/ldproxy/xtralink/app/jobs"
	"github.com/ldproxy/xtralink/lib/drivers"
	"github.com/ldproxy/xtralink/lib/jobs"
	"github.com/ldproxy/xtralink/lib/lock"
	"github.com/ldproxy/xtralink/lib/workflows"
	"github.com/ldproxy/xtralink/model"
)

func TestValidate_RejectsFlowFailThatWouldNotEndTheRun(t *testing.T) {
	appCtx := &app.AppContext{Settings: &app.Settings{}}
	registry := NewRegistry(appCtx)
	cases := map[string]workflows.Step{
		"continue_on_error": {Id: "abbruch", Action: "flow:fail", ContinueOnError: true},
		"retry_policy":      {Id: "abbruch", Action: "flow:fail", RetryPolicy: &workflows.RetryPolicy{Limit: 1}},
	}
	for field, step := range cases {
		wf := workflows.Workflow{Id: "wf", Steps: []workflows.Step{step}}
		err := Validate(appCtx, wf, registry)
		if err == nil || !strings.Contains(err.Error(), "step 0 (abbruch)") || !strings.Contains(err.Error(), field) {
			t.Errorf("%s: err = %v, want it to name the step and %s", field, err, field)
		}

		inHandler := workflows.Workflow{Id: "wf", Handlers: &workflows.Handlers{Failure: []workflows.Step{step}}}
		if err := Validate(appCtx, inHandler, registry); err == nil || !strings.Contains(err.Error(), "handlers.failure 0 (abbruch)") {
			t.Errorf("%s in a handler: err = %v, want it to name the handler step", field, err)
		}
	}
}

// flowFailAppCtx loads a configuration with one workflow, steps as given,
// wrapped by the job kind "step-a".
func flowFailAppCtx(t *testing.T, steps string) (*app.AppContext, *jobs.MemoryBackend) {
	t.Helper()
	config := `
settings:
  targetDir: ` + t.TempDir() + `

workflows:
  - id: refuses
    parameters:
      - name: antragsnummer
        type: string
    steps:` + steps + `

jobs:
  - kind: step-a
    workflow: refuses
`
	configPath := filepath.Join(t.TempDir(), ".xtralink.yml")
	if err := os.WriteFile(configPath, []byte(config), 0o644); err != nil {
		t.Fatalf("WriteFile config: %v", err)
	}
	settings, err := app.LoadSettings(configPath)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}

	backend := jobs.NewMemoryBackend()
	return &app.AppContext{
		Logger:   zerolog.Nop(),
		Settings: settings,
		Drivers:  drivers.NewFactory(),
		Jobs:     backend,
		Locks:    lock.NoopLocker{},
	}, backend
}

func processOnce(t *testing.T, appCtx *app.AppContext, backend *jobs.MemoryBackend) (model.JobResult, *model.Job) {
	t.Helper()
	job := jobs.NewJob("job-1", "pipeline", 1000, "", nil)
	if err := backend.PushJob(job); err != nil {
		t.Fatalf("PushJob: %v", err)
	}
	if err := backend.PushPartialJob(jobs.NewPartialJob("partial-1", "step-a", 1000, job.Id), false); err != nil {
		t.Fatalf("PushPartialJob: %v", err)
	}

	processor, err := WorkflowJobProcessor(appCtx, "step-a")
	if err != nil {
		t.Fatalf("WorkflowJobProcessor: %v", err)
	}
	taken, err := backend.Take("step-a", "test")
	if err != nil || taken == nil {
		t.Fatalf("Take: %v, %+v", err, taken)
	}
	result := processor.Process(taken, job, backend)

	stored, err := backend.GetJob(job.Id)
	if err != nil || stored == nil {
		t.Fatalf("GetJob: %v, %+v", err, stored)
	}
	return result, stored
}

// The backend round-trips outputs through JSON, so status comes back as a
// float64.
func TestWorkflowJobProcessor_StructuredFailureWritesTheFailureOutput(t *testing.T) {
	for _, c := range []struct {
		typeLine string
		want     map[string]any
	}{
		{"", map[string]any{"status": float64(409), "detail": "angehalten"}},
		{"\n        type: urn:nba:halted", map[string]any{"status": float64(409), "type": "urn:nba:halted", "detail": "angehalten"}},
	} {
		appCtx, backend := flowFailAppCtx(t, `
      - id: abbruch
        action: flow:fail
        status: "409"
        detail: angehalten`+c.typeLine)

		result, stored := processOnce(t, appCtx, backend)

		if result.Status != model.ResultFAILURE || !reflect.DeepEqual(result.Messages, []string{"angehalten"}) {
			t.Errorf("result = %+v, want FAILURE with exactly the detail", result)
		}
		if got := outputValues(stored.Outputs)["failure"]; !reflect.DeepEqual(got, c.want) {
			t.Errorf("Outputs[failure] = %#v, want %#v", got, c.want)
		}
	}
}

func TestWorkflowJobProcessor_TechnicalFailureKeepsTodaysMessage(t *testing.T) {
	appCtx, backend := flowFailAppCtx(t, `
      - id: abbruch
        action: flow:fail
        status: 500
        detail: kaputt`)

	result, stored := processOnce(t, appCtx, backend)

	if result.Status != model.ResultFAILURE || len(result.Messages) != 1 ||
		!strings.HasPrefix(result.Messages[0], `workflow "refuses" failed: `) || !strings.Contains(result.Messages[0], "kaputt") {
		t.Errorf("result = %+v, want FAILURE with the workflow error", result)
	}
	if _, ok := stored.Outputs["failure"]; ok {
		t.Errorf("Outputs = %v, want no failure output", stored.Outputs)
	}
}

// The spec's example, with a stand-in for nba-cli that refuses unless its
// first argument is "ok".
const nbaExampleSteps = `
      - id: plan
        action: cmd:exec
        continue_on_error: true
        cmd: %s ${parameters.antragsnummer}
      - id: abbruch
        if: ${!outputs.plan._ok}
        action: flow:fail
        status: ${outputs.plan.failureStatus ?? null}
        type: ${outputs.plan.failureType ?? null}
        detail: ${outputs.plan.failureDetail ?? outputs.plan._error}`

const nbaCli = `#!/bin/sh
[ "$1" = ok ] && exit 0
echo "failureStatus=409" >> "$XTRALINK_OUTPUTS"
echo "failureDetail=angehalten: letzte Lieferung nicht quittiert" >> "$XTRALINK_OUTPUTS"
exit 3
`

func TestWorkflowJobProcessor_FlowFailEndToEnd(t *testing.T) {
	script := filepath.Join(t.TempDir(), "nba-cli")
	if err := os.WriteFile(script, []byte(nbaCli), 0o755); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	appCtx, backend := flowFailAppCtx(t, strings.Replace(nbaExampleSteps, "%s", script, 1))

	refused := runJobToEnd(t, appCtx, backend, "refused")
	if refused.Status != model.StatusFAILED {
		t.Errorf("refused: Status = %s, want failed", refused.Status)
	}
	failure, _ := outputValues(refused.Outputs)["failure"].(map[string]any)
	if failure["status"] != float64(409) {
		t.Errorf("refused: Outputs[failure] = %#v, want status 409", failure)
	}
	if !reflect.DeepEqual(refused.Errors, []string{"angehalten: letzte Lieferung nicht quittiert"}) {
		t.Errorf("refused: Errors = %q, want exactly the detail", refused.Errors)
	}

	planned := runJobToEnd(t, appCtx, backend, "ok")
	if planned.Status != model.StatusSUCCESSFUL {
		t.Errorf("planned: Status = %s, want successful (errors=%v)", planned.Status, planned.Errors)
	}
}

func runJobToEnd(t *testing.T, appCtx *app.AppContext, backend *jobs.MemoryBackend, antragsnummer string) *model.Job {
	t.Helper()
	job, err := appjobs.Push(appCtx, appjobs.PushRequest{JobConfiguration: model.JobConfiguration{
		Kind:     "step-a",
		Priority: 1000,
		Inputs:   map[string]any{"antragsnummer": antragsnummer},
	}})
	if err != nil {
		t.Fatalf("Push: %v", err)
	}

	processor, err := WorkflowJobProcessor(appCtx, "step-a")
	if err != nil {
		t.Fatalf("WorkflowJobProcessor: %v", err)
	}
	r := jobs.NewRunner(backend, "test")
	r.PollInterval = 5 * time.Millisecond
	r.Register(processor)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	runnerDone := make(chan error, 1)
	go func() { runnerDone <- r.Run(ctx) }()
	defer func() {
		cancel()
		<-runnerDone
	}()

	for ctx.Err() == nil {
		current, err := backend.GetJob(job.Id)
		if err != nil {
			t.Fatalf("GetJob: %v", err)
		}
		if current != nil && current.FinishedAt > 0 {
			return current
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timed out waiting for the job to finish")
	return nil
}
