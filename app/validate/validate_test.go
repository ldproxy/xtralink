package validate

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/lib/check"
)

func loadApp(t *testing.T, config string) *app.AppContext {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".xtralink.yml")
	if err := os.WriteFile(path, []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	settings, err := app.LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	return app.NewAppContext("xtralink", "test", 0, settings)
}

func TestRun_OfflineChecksWorkflowsOnly(t *testing.T) {
	appCtx := loadApp(t, `
packages:
  - id: src
    type: FS
    url: ./src
workflows:
  - id: broken
    steps:
      - action: no:such_action
`)
	results := Run(context.Background(), appCtx, Options{Offline: true, Timeout: time.Second})
	if len(results) != 2 {
		t.Fatalf("results = %+v", results)
	}
	if r := results[0]; r.Service != "workflow broken" || r.Status != check.Fail {
		t.Errorf("workflow result = %+v", r)
	}
	if r := results[1]; r.Status != check.Skip {
		t.Errorf("connections result = %+v", r)
	}
}

func TestRun_ChecksTargetDirAndPackages(t *testing.T) {
	appCtx := loadApp(t, `
packages:
  - id: src
    type: FS
    url: ./src
  - id: gone
    type: FS
    url: ./gone
settings:
  targetDir: ./not/yet/created
`)
	byService := map[string]check.Result{}
	for _, r := range Run(context.Background(), appCtx, Options{Timeout: time.Second}) {
		byService[r.Service] = r
	}
	want := map[string]check.Status{"targetDir": check.OK, "package src": check.OK, "package gone": check.Fail}
	for service, status := range want {
		if byService[service].Status != status {
			t.Errorf("%s: %+v, want %s", service, byService[service], status)
		}
	}
	if _, err := os.Stat("not"); !os.IsNotExist(err) {
		t.Error("checking targetDir created it")
	}
}

func TestRun_WarnsAboutAConfigWithoutDefinitions(t *testing.T) {
	results := Run(context.Background(), loadApp(t, ""), Options{Offline: true})

	if results[0].Status != check.Warn || results[0].Name != "definitions" {
		t.Errorf("first result = %+v, want a definitions warning", results[0])
	}
	for _, r := range results {
		if r.Status == check.Fail {
			t.Errorf("an empty config should not fail validation: %+v", r)
		}
	}
}
