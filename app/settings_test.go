package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, ".xtralink.yml")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	return path
}

const minimalPackage = `
packages:
  - id: foo
    type: GIT
    url: https://example.com/foo.git
`

func TestLoadSettings_ParsesWorkflows(t *testing.T) {
	path := writeConfig(t, minimalPackage+`
workflows:
  - id: check-ldm
    defaults:
      retry_policy:
        limit: 2
        interval_sec: 5
    steps:
      - id: input
        action: pkg:find_each
        pkg: foo
        path: "*.zip"
      - action: pkg:mv_file
        from: foo
        to: foo
        path: ${outputs.input.path}
`)

	settings, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}

	if len(settings.Workflows) != 1 {
		t.Fatalf("len(Workflows) = %d, want 1", len(settings.Workflows))
	}
	wf := settings.Workflows[0]
	if wf.Id != "check-ldm" {
		t.Errorf("Id = %q", wf.Id)
	}
	if len(wf.Steps) != 2 {
		t.Fatalf("len(Steps) = %d, want 2", len(wf.Steps))
	}
	if wf.Steps[0].Params["pkg"] != "foo" {
		t.Errorf("step 0 Params = %+v", wf.Steps[0].Params)
	}
}

func TestLoadSettings_WorkflowsOptional(t *testing.T) {
	path := writeConfig(t, minimalPackage)

	settings, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if len(settings.Workflows) != 0 {
		t.Errorf("expected no workflows, got %+v", settings.Workflows)
	}
}

func TestLoadSettings_RejectsDuplicateWorkflowId(t *testing.T) {
	path := writeConfig(t, minimalPackage+`
workflows:
  - id: dup
    steps:
      - action: job:push
  - id: dup
    steps:
      - action: job:push
`)

	if _, err := LoadSettings(path); err == nil {
		t.Fatal("expected an error for duplicate workflow ids")
	}
}

func TestLoadSettings_RejectsDuplicateParamName(t *testing.T) {
	path := writeConfig(t, minimalPackage+`
workflows:
  - id: wf
    parameters:
      - name: pkg
      - name: pkg
    steps:
      - action: job:push
`)

	if _, err := LoadSettings(path); err == nil {
		t.Fatal("expected an error for duplicate param names")
	}
}

func TestLoadSettings_RejectsMissingParamName(t *testing.T) {
	path := writeConfig(t, minimalPackage+`
workflows:
  - id: wf
    parameters:
      - type: string
    steps:
      - action: job:push
`)

	if _, err := LoadSettings(path); err == nil {
		t.Fatal("expected an error for a param without a name")
	}
}

func TestLoadSettings_RejectsDuplicateStepId(t *testing.T) {
	path := writeConfig(t, minimalPackage+`
workflows:
  - id: wf
    steps:
      - id: same
        action: job:push
      - id: same
        action: job:push
`)

	if _, err := LoadSettings(path); err == nil {
		t.Fatal("expected an error for duplicate step ids")
	}
}

func TestLoadSettings_ImplicitStepIdCanCollideWithExplicit(t *testing.T) {
	path := writeConfig(t, minimalPackage+`
workflows:
  - id: wf
    steps:
      - action: job:push
      - id: "0"
        action: job:push
`)

	if _, err := LoadSettings(path); err == nil {
		t.Fatal("expected an error: step 0's implicit id \"0\" collides with step 1's explicit id \"0\"")
	}
}

func TestLoadSettings_RejectsMissingWorkflowId(t *testing.T) {
	path := writeConfig(t, minimalPackage+`
workflows:
  - steps:
      - action: job:push
`)

	if _, err := LoadSettings(path); err == nil {
		t.Fatal("expected an error for a workflow without an id")
	}
}

func TestLoadSettings_RejectsMissingStepAction(t *testing.T) {
	path := writeConfig(t, minimalPackage+`
workflows:
  - id: wf
    steps:
      - id: input
`)

	if _, err := LoadSettings(path); err == nil {
		t.Fatal("expected an error for a step without an action")
	}
}

func TestSettings_HasWorkflowAndGetWorkflow(t *testing.T) {
	path := writeConfig(t, minimalPackage+`
workflows:
  - id: check-ldm
    steps:
      - action: job:push
`)
	settings, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}

	if !settings.HasWorkflow("check-ldm") {
		t.Error("expected HasWorkflow(check-ldm) to be true")
	}
	if settings.HasWorkflow("missing") {
		t.Error("expected HasWorkflow(missing) to be false")
	}

	wf, err := settings.GetWorkflow("check-ldm")
	if err != nil {
		t.Fatalf("GetWorkflow: %v", err)
	}
	if wf.Id != "check-ldm" {
		t.Errorf("GetWorkflow returned %+v", wf)
	}

	if _, err := settings.GetWorkflow("missing"); err == nil {
		t.Fatal("expected an error for an unknown workflow id")
	}
}

func TestLoadSettings_JobsDefaultsToLocalWithMaxConcurrentOne(t *testing.T) {
	path := writeConfig(t, minimalPackage)

	settings, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if settings.General.Queue != "local" {
		t.Errorf("JobQueue.Queue = %q, want local", settings.General.Queue)
	}
	if settings.General.MaxConcurrent != 1 {
		t.Errorf("JobQueue.MaxConcurrent = %d, want 1", settings.General.MaxConcurrent)
	}
}

func TestLoadSettings_ParsesRedisQueueConfig(t *testing.T) {
	path := writeConfig(t, minimalPackage+`
settings:
  queue: redis
  maxConcurrent: 4
  redis:
    - localhost:6379
    - localhost:6380
`)

	settings, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if settings.General.Queue != "redis" {
		t.Errorf("JobQueue.Queue = %q, want redis", settings.General.Queue)
	}
	if settings.General.MaxConcurrent != 4 {
		t.Errorf("JobQueue.MaxConcurrent = %d, want 4", settings.General.MaxConcurrent)
	}
	if nodes := settings.General.Redis.Nodes; len(nodes) != 2 || nodes[0] != "localhost:6379" || nodes[1] != "localhost:6380" {
		t.Errorf("Redis.Nodes = %v", nodes)
	}
}

func TestLoadSettings_RejectsInvalidQueueValue(t *testing.T) {
	path := writeConfig(t, minimalPackage+`
settings:
  queue: memcached
`)
	if _, err := LoadSettings(path); err == nil {
		t.Fatal("expected an error for an invalid settings.queue value")
	}
}

func TestLoadSettings_RejectsRedisQueueWithoutNodes(t *testing.T) {
	path := writeConfig(t, minimalPackage+`
settings:
  queue: redis
`)
	if _, err := LoadSettings(path); err == nil {
		t.Fatal("expected an error for settings.queue=redis without settings.redis")
	}
}

func TestLoadSettings_RPCQueueModes(t *testing.T) {
	cases := map[string]struct {
		rpc        string
		wantClient bool
		wantErr    bool
	}{
		"server":               {rpc: "    listen: \":7080\"\n", wantClient: false},
		"client":               {rpc: "    url: http://queue:7080/\n", wantClient: true},
		"both":                 {rpc: "    listen: \":7080\"\n    url: http://queue:7080/\n", wantErr: true},
		"neither":              {rpc: "    listen: \"\"\n", wantErr: true},
		"server allowing push": {rpc: "    listen: \":7080\"\n    allowPush: true\n", wantClient: false},
		"client allowing push": {rpc: "    url: http://queue:7080/\n    allowPush: true\n", wantErr: true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			path := writeConfig(t, minimalPackage+"\nsettings:\n  queue: rpc\n  rpc:\n"+c.rpc)
			settings, err := LoadSettings(path)
			if c.wantErr {
				if err == nil {
					t.Fatal("expected an error")
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadSettings: %v", err)
			}
			if settings.General.RPC.IsClient() != c.wantClient {
				t.Errorf("IsClient = %v, want %v", settings.General.RPC.IsClient(), c.wantClient)
			}
		})
	}
}

func TestLoadSettings_RejectsRPCSettingsWithoutRPCQueue(t *testing.T) {
	path := writeConfig(t, minimalPackage+`
settings:
  rpc:
    url: http://queue:7080/
`)
	if _, err := LoadSettings(path); err == nil {
		t.Fatal("expected an error for settings.rpc without settings.queue=rpc")
	}
}

func TestLoadSettings_RejectsNegativeMaxConcurrent(t *testing.T) {
	path := writeConfig(t, minimalPackage+`
settings:
  maxConcurrent: -1
`)
	if _, err := LoadSettings(path); err == nil {
		t.Fatal("expected an error for a negative settings.maxConcurrent")
	}
}

func TestLoadSettings_RejectsEmptyRedisNode(t *testing.T) {
	path := writeConfig(t, minimalPackage+`
settings:
  queue: redis
  redis:
    - ""
`)
	if _, err := LoadSettings(path); err == nil {
		t.Fatal("expected an error for an empty settings.redis entry")
	}
}

func TestLoadSettings_UnknownKeyIsError(t *testing.T) {
	cases := map[string]string{
		"top level": `
settings:
  targetDir: /tmp/t
jobDefinitions:
  - id: transform-step
    workflow: transform
packages:
  - id: foo
    type: FS
    url: /tmp/r
`,
		"inside a package": `
settings:
  targetDir: /tmp/t
packages:
  - id: foo
    type: FS
    url: /tmp/r
    localpath: typo
`,
		"inside a workflow": `
settings:
  targetDir: /tmp/t
packages:
  - id: foo
    type: FS
    url: /tmp/r
workflows:
  - id: wf
    describe: a misspelled description
    steps: []
`,
	}

	for name, config := range cases {
		t.Run(name, func(t *testing.T) {
			path := writeConfig(t, config)
			_, err := LoadSettings(path)
			if err == nil {
				t.Fatal("expected an unrecognized key to be rejected")
			}
			if !strings.Contains(err.Error(), "could not parse yaml") {
				t.Errorf("error %q should report a parse failure", err.Error())
			}
		})
	}
}

// A Step's action parameters are an inline map, so strict decoding must
// still let arbitrary keys through there - that is the whole mechanism by
// which an Action interprets its own parameters.
func TestLoadSettings_StepActionParametersStayFree(t *testing.T) {
	path := writeConfig(t, `
settings:
  targetDir: /tmp/t
packages:
  - id: foo
    type: FS
    url: /tmp/r
workflows:
  - id: wf
    steps:
      - id: pulled
        action: pkg:pull
        pkg: foo
      - action: job:push
        kind: nba-apply
        anything: at all
        nested:
          deeper: value
`)

	settings, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}

	steps := settings.Workflows[0].Steps
	if steps[0].Params["pkg"] != "foo" {
		t.Errorf("step 0 params = %+v", steps[0].Params)
	}
	if steps[1].Params["anything"] != "at all" {
		t.Errorf("step 1 params = %+v", steps[1].Params)
	}
	if nested, ok := steps[1].Params["nested"].(map[string]any); !ok || nested["deeper"] != "value" {
		t.Errorf("step 1 nested params = %+v", steps[1].Params["nested"])
	}
}

func TestLoadSettings_EmptyFileIsAValidConfig(t *testing.T) {
	path := writeConfig(t, "")

	settings, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("an empty config should load, got %v", err)
	}
	if settings.General.TargetDir != "." {
		t.Errorf("targetDir = %q, want the default \".\"", settings.General.TargetDir)
	}
}

func TestLoadSettings_TargetDirLivesInTheSettingsBlock(t *testing.T) {
	path := writeConfig(t, `
settings:
  targetDir: /tmp/mirrors
packages:
  - id: foo
    type: FS
    url: /tmp/remote
`)

	settings, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if settings.General.TargetDir != "/tmp/mirrors" {
		t.Errorf("TargetDir = %q", settings.General.TargetDir)
	}
	if got := settings.Packages[0].ResolvedLocalPath; got != "/tmp/mirrors/foo" {
		t.Errorf("ResolvedLocalPath = %q, want it resolved under the settings targetDir", got)
	}
}

func TestLoadSettings_TopLevelTargetDirIsRejected(t *testing.T) {
	path := writeConfig(t, `
targetDir: /tmp/mirrors
packages:
  - id: foo
    type: FS
    url: /tmp/remote
`)

	_, err := LoadSettings(path)
	if err == nil {
		t.Fatal("expected a top-level targetDir to be rejected now that it lives under settings")
	}
	if !strings.Contains(err.Error(), "targetDir") {
		t.Errorf("error %q should name the key that moved", err.Error())
	}
}

func TestLoadSettings_ParsesRedisMapping(t *testing.T) {
	t.Setenv("REDIS_PASSWORD", "s3cret")
	path := writeConfig(t, minimalPackage+`
settings:
  queue: redis
  redis:
    nodes: [redis-1:6379]
    user: xtralink
    password: ${REDIS_PASSWORD}
    db: 2
    tls:
      serverName: redis.internal
`)
	settings, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	redis := settings.General.Redis
	if len(redis.Nodes) != 1 || redis.User != "xtralink" || redis.Password != "s3cret" || redis.DB != 2 {
		t.Errorf("Redis = %+v", redis)
	}
	if tls := redis.Options().TLSConfig; tls == nil || tls.ServerName != "redis.internal" {
		t.Errorf("TLSConfig = %+v", tls)
	}
}

func TestLoadSettings_UnknownRedisKeyIsError(t *testing.T) {
	for name, block := range map[string]string{
		"redis":     "  redis:\n    nodes: [a:1]\n    passwrd: x\n",
		"redis.tls": "  redis:\n    nodes: [a:1]\n    tls:\n      certificate: x\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := writeConfig(t, minimalPackage+"\nsettings:\n"+block)
			if _, err := LoadSettings(path); err == nil || !strings.Contains(err.Error(), "not found") {
				t.Fatalf("error = %v, want an unknown-field error", err)
			}
		})
	}
}

func TestLoadSettings_ChecksStepTemplatesAndFields(t *testing.T) {
	cases := []struct {
		name, steps, want string
	}{
		{"unknown step id", `
    steps:
      - id: compare
        action: semver:compare
      - action: cmd:exec
        if: ${outputs.compair.newer}`, `workflows[0] (wf): steps 1 (1): "outputs.compair.newer": "compair" is not the id of an earlier step`},
		{"syntax", `
    steps:
      - id: a
        action: cmd:exec
        cmd: echo ${parameters.x ??}`, "workflows[0] (wf): steps 0 (a): cmd: ${parameters.x ??}: expected a value"},
		{"if type", `
    steps:
      - action: cmd:exec
        if: [true]`, "steps 0 (0): if: must be true, false or a single ${...} placeholder"},
		{"handler sees no workflow step", `
    steps:
      - id: main
        action: cmd:exec
    handlers:
      always:
        - action: cmd:exec
          if: ${outputs.main._ok}`, `handlers.always 0 (0): "outputs.main._ok": "main" is not the id of an earlier step`},
		{"handler sees no other handler", `
    steps:
      - action: cmd:exec
    handlers:
      failure:
        - id: notify
          action: cmd:exec
      always:
        - action: cmd:exec
          if: ${outputs.notify._ok}`, `handlers.always 0 (0): "outputs.notify._ok": "notify" is not the id of an earlier step`},
	}
	for _, c := range cases {
		path := writeConfig(t, minimalPackage+"\nworkflows:\n  - id: wf"+c.steps+"\n")
		if _, err := LoadSettings(path); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want it to contain %q", c.name, err, c.want)
		}
	}
}

func TestLoadSettings_AcceptsHandlerStepsNamingEarlierHandlerSteps(t *testing.T) {
	path := writeConfig(t, minimalPackage+`
workflows:
  - id: wf
    steps:
      - action: cmd:exec
    handlers:
      always:
        - id: notify
          action: cmd:exec
          continue_on_error: true
        - action: cmd:exec
          if: ${!outputs.notify._ok}
`)
	if _, err := LoadSettings(path); err != nil {
		t.Errorf("LoadSettings: %v", err)
	}
}
