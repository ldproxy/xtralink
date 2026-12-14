package app

import (
	"strings"
	"testing"
	"time"

	"github.com/ldproxy/xtralink/model"
)

const minimalPackageAndWorkflows = `
packages:
  - id: foo
    type: GIT
    url: https://example.com/foo.git

workflows:
  - id: nba-transform
    parameters:
      - name: foo
        type: string
    steps:
      - action: pkg:find_any
        pkg: foo
        path: "*.zip"
  - id: nba-transaction
    steps:
      - action: pkg:find_any
        pkg: foo
        path: "*.zip"
`

func TestLoadSettings_ParsesJobDefinitions(t *testing.T) {
	path := writeConfig(t, minimalPackageAndWorkflows+`
jobs:
  - kind: nba-transformation
    workflow: nba-transform
    outputs:
      foo: ${outputs.0.foo}
  - kind: nba-transaction-step
    workflow: nba-transaction
    parameters:
      foo: ${parent.outputs.foo}
    outputs:
      bar: ${outputs.0.bar}
`)

	settings, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if len(settings.JobDefinitions) != 2 {
		t.Fatalf("len(JobDefinitions) = %d, want 2", len(settings.JobDefinitions))
	}

	if settings.JobDefinitions[0].Kind != "nba-transformation" {
		t.Errorf("[0].Kind = %q", settings.JobDefinitions[0].Kind)
	}
	if settings.JobDefinitions[0].Workflow != "nba-transform" {
		t.Errorf("[0].Workflow = %q", settings.JobDefinitions[0].Workflow)
	}
	if settings.JobDefinitions[1].Parameters["foo"] != "${parent.outputs.foo}" {
		t.Errorf("[1].Parameters[foo] = %v", settings.JobDefinitions[1].Parameters["foo"])
	}
}

func TestLoadSettings_RejectsDuplicateJobDefinitionId(t *testing.T) {
	path := writeConfig(t, minimalPackageAndWorkflows+`
jobs:
  - kind: shared-id
    workflow: nba-transform
  - kind: shared-id
    workflow: nba-transaction
`)
	if _, err := LoadSettings(path); err == nil {
		t.Fatal("expected an error for a duplicate jobs id")
	}
}

func TestLoadSettings_RejectsDefinitionWithoutWorkflow(t *testing.T) {
	path := writeConfig(t, minimalPackageAndWorkflows+`
jobs:
  - kind: nba-transformation
`)
	if _, err := LoadSettings(path); err == nil {
		t.Fatal("expected an error for a jobDefinition without a workflow")
	}
}

func TestLoadSettings_RejectsDefinitionReferencingUnknownWorkflow(t *testing.T) {
	path := writeConfig(t, minimalPackageAndWorkflows+`
jobs:
  - kind: nba-transformation
    workflow: does-not-exist
`)
	if _, err := LoadSettings(path); err == nil {
		t.Fatal("expected an error for a jobDefinition referencing an unknown workflow")
	}
}

func TestSettings_GetJobDefinition(t *testing.T) {
	path := writeConfig(t, minimalPackageAndWorkflows+`
jobs:
  - kind: nba-transformation
    workflow: nba-transform
  - kind: nba-transaction-step
    workflow: nba-transaction
`)
	settings, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}

	def, err := settings.GetJobDefinition("nba-transaction-step")
	if err != nil {
		t.Fatalf("GetJobDefinition: %v", err)
	}
	if def.Kind != "nba-transaction-step" || def.Workflow != "nba-transaction" {
		t.Errorf("GetJobDefinition returned %+v", def)
	}
	if _, err := settings.GetJobDefinition("missing"); err == nil {
		t.Fatal("expected an error for an unknown job definition id")
	}
}

func TestLoadSettings_ParsesOrphanTimeout(t *testing.T) {
	path := writeConfig(t, minimalPackageAndWorkflows+`
jobs:
  - kind: slow
    workflow: nba-transform
    orphanTimeout: 10m
  - kind: never-reaped
    workflow: nba-transform
    orphanTimeout: -1s
  - kind: default
    workflow: nba-transaction
`)

	settings, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	for i, want := range []time.Duration{10 * time.Minute, -time.Second, 0} {
		if got := settings.JobDefinitions[i].OrphanTimeout; got != want {
			t.Errorf("[%d].OrphanTimeout = %v, want %v", i, got, want)
		}
	}
}

func TestLoadSettings_ParsesExclusiveFields(t *testing.T) {
	path := writeConfig(t, minimalPackageAndWorkflows+`
jobs:
  - kind: sync
    workflow: nba-transform
    exclusive: true
    onConflict: skipWaiting
    carryOutputs: [cursor, etag]
`)

	settings, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	def := settings.JobDefinitions[0]
	if def.Exclusive == nil || !*def.Exclusive || def.OnConflict == nil || *def.OnConflict != model.OnConflictskipWaiting {
		t.Errorf("exclusive = %v, onConflict = %v", def.Exclusive, def.OnConflict)
	}
	if len(def.CarryOutputs) != 2 || def.CarryOutputs[0] != "cursor" || def.CarryOutputs[1] != "etag" {
		t.Errorf("carryOutputs = %v", def.CarryOutputs)
	}
}

func TestLoadSettings_RejectsCarryOutputsWithoutExclusive(t *testing.T) {
	path := writeConfig(t, minimalPackageAndWorkflows+`
jobs:
  - kind: sync
    workflow: nba-transform
    carryOutputs: [cursor]
`)

	if _, err := LoadSettings(path); err == nil || !strings.Contains(err.Error(), "requires exclusive") {
		t.Errorf("err = %v, want carryOutputs without exclusive rejected", err)
	}
}

func TestLoadSettings_RejectsUnknownOnConflict(t *testing.T) {
	path := writeConfig(t, minimalPackageAndWorkflows+`
jobs:
  - kind: sync
    workflow: nba-transform
    exclusive: true
    onConflict: skipAll
`)

	if _, err := LoadSettings(path); err == nil || !strings.Contains(err.Error(), "onConflict") {
		t.Errorf("err = %v, want an unknown onConflict rejected", err)
	}
}

func TestLoadSettings_ParsesExclusiveKey(t *testing.T) {
	path := writeConfig(t, minimalPackageAndWorkflows+`
jobs:
  - kind: nba-change
    workflow: nba-transform
    exclusive: true
    exclusiveKey: nba-${inputs.id}
    onConflict: fail
`)

	settings, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	def := settings.JobDefinitions[0]
	if def.ExclusiveKey != "nba-${inputs.id}" || def.OnConflict == nil || *def.OnConflict != model.OnConflictfail {
		t.Errorf("exclusiveKey = %q, onConflict = %v", def.ExclusiveKey, def.OnConflict)
	}
}

func TestLoadSettings_RejectsInvalidExclusiveKeyAndFail(t *testing.T) {
	cases := map[string]struct {
		fields string
		want   string
	}{
		"key without exclusive":      {"exclusiveKey: nba-${inputs.id}", "exclusiveKey requires exclusive"},
		"key with carryOutputs":      {"exclusive: true\n    exclusiveKey: nba-${inputs.id}\n    carryOutputs: [cursor]", "carryOutputs"},
		"key with skipNew":           {"exclusive: true\n    exclusiveKey: nba-${inputs.id}\n    onConflict: skipNew", "queue or fail"},
		"key with skipWaiting":       {"exclusive: true\n    exclusiveKey: nba-${inputs.id}\n    onConflict: skipWaiting", "queue or fail"},
		"fail without exclusive":     {"onConflict: fail", "onConflict fail requires exclusive"},
		"key with a broken template": {"exclusive: true\n    exclusiveKey: nba-${inputs.}", "exclusiveKey"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			path := writeConfig(t, minimalPackageAndWorkflows+`
jobs:
  - kind: nba-change
    workflow: nba-transform
    `+c.fields+"\n")

			if _, err := LoadSettings(path); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want one containing %q", err, c.want)
			}
		})
	}
}

func TestLoadSettings_RejectsJobMappingSyntaxErrors(t *testing.T) {
	for section, mapping := range map[string]string{
		"parameters": "parameters:\n      foo: ${parent.inputs.foo ?}",
		"outputs":    "outputs:\n      result: ${outputs.a._ok ? 'x'}",
	} {
		path := writeConfig(t, minimalPackageAndWorkflows+`
jobs:
  - kind: sync
    workflow: nba-transform
    `+mapping+`
`)
		if _, err := LoadSettings(path); err == nil || !strings.Contains(err.Error(), "jobs[0] (sync): "+section) {
			t.Errorf("%s: err = %v, want a syntax error naming the mapping", section, err)
		}
	}
}

const workflowWithRequiredParams = `
packages:
  - id: foo
    type: GIT
    url: https://example.com/foo.git

workflows:
  - id: needs-params
    parameters:
      - name: antrag
        type: string
        required: true
      - name: stage
        type: string
        required: true
        default: prod
    steps: []
`

func TestLoadSettings_RejectsExplicitParametersMissingARequiredParam(t *testing.T) {
	path := writeConfig(t, workflowWithRequiredParams+`
jobs:
  - kind: transaction
    workflow: needs-params
    parameters:
      unrelated: value
`)
	_, err := LoadSettings(path)
	want := `jobs[0] (transaction): parameters: workflow "needs-params" requires parameter "antrag", which is not mapped`
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want it to contain %q", err, want)
	}
}

func TestLoadSettings_AcceptsRequiredParamsMappedDefaultedOrLeftToInputs(t *testing.T) {
	for name, jobs := range map[string]string{
		"mapped": `
    parameters:
      antrag: ${parent.inputs.antrag}`,
		"left to inputs": "",
	} {
		path := writeConfig(t, workflowWithRequiredParams+`
jobs:
  - kind: transaction
    workflow: needs-params`+jobs+"\n")
		if _, err := LoadSettings(path); err != nil {
			t.Errorf("%s: LoadSettings: %v", name, err)
		}
	}
}
