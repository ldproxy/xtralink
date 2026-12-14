package actions

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"github.com/ldproxy/xtralink/lib/workflows"
)

func runFlowFail(t *testing.T, params map[string]any) (workflows.Failure, string) {
	t.Helper()
	var buf bytes.Buffer
	logger := zerolog.New(&buf).With().Str("step", "abbruch").Logger()

	result, err := (&FlowFailAction{}).Run(&workflows.StepContext{Params: params, Logger: logger})
	if len(result.Outputs) != 0 {
		t.Errorf("outputs = %v, want none", result.Outputs)
	}
	var failure workflows.Failure
	if !errors.As(err, &failure) {
		t.Fatalf("err = %v, want a workflows.Failure", err)
	}
	return failure, buf.String()
}

func TestFlowFailAction_StructuredFailure(t *testing.T) {
	for _, status := range []any{409, "409"} {
		failure, log := runFlowFail(t, map[string]any{"status": status, "type": "urn:nba:halted", "detail": "angehalten"})
		want := workflows.Failure{Status: 409, Type: "urn:nba:halted", Detail: "angehalten"}
		if failure != want {
			t.Errorf("status %#v: failure = %+v, want %+v", status, failure, want)
		}
		if failure.Error() != "angehalten" {
			t.Errorf("status %#v: Error() = %q, want the detail", status, failure.Error())
		}
		if log != "" {
			t.Errorf("status %#v: logged %q, want nothing", status, log)
		}
	}
}

func TestFlowFailAction_InvalidStatusIsATechnicalFailureAndWarns(t *testing.T) {
	cases := []map[string]any{
		{"status": "409x", "detail": "angehalten"},
		{"status": 500, "detail": "angehalten"},
		{"status": 399, "detail": "angehalten"},
		{"status": "409", "detail": ""},
		{"status": 409},
	}
	for _, params := range cases {
		failure, log := runFlowFail(t, params)
		if failure.Status != 0 {
			t.Errorf("%v: Status = %d, want 0", params, failure.Status)
		}
		if !strings.Contains(log, `"level":"warn"`) || !strings.Contains(log, `"step":"abbruch"`) ||
			!strings.Contains(log, `"status":`) {
			t.Errorf("%v: log = %q, want a warning naming the step and the status", params, log)
		}
	}
}

func TestFlowFailAction_NullStatusIsATechnicalFailureWithTheDetail(t *testing.T) {
	failure, log := runFlowFail(t, map[string]any{"status": nil, "type": nil, "detail": "exit status 3"})
	if failure != (workflows.Failure{Detail: "exit status 3"}) {
		t.Errorf("failure = %+v, want only the detail", failure)
	}
	if failure.Error() != "exit status 3" {
		t.Errorf("Error() = %q, want the detail", failure.Error())
	}
	if log != "" {
		t.Errorf("logged %q, want nothing for an absent status", log)
	}
}

func TestFlowFailAction_EmptyDetailReadsFlowFail(t *testing.T) {
	failure, _ := runFlowFail(t, map[string]any{})
	if failure.Error() != "flow:fail" {
		t.Errorf("Error() = %q, want flow:fail", failure.Error())
	}
}
