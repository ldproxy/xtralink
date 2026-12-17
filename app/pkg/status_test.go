package pkg

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/lib/drivers"
)

func statusTestContext(t *testing.T, sources ...string) *app.AppContext {
	t.Helper()
	targetDir := t.TempDir()
	var pkgs []app.Package
	for _, id := range sources {
		pkgs = append(pkgs, app.Package{
			Id:                   id,
			Type:                 "FS",
			URL:                  filepath.Join(t.TempDir(), id),
			ResolvedLocalPath:    filepath.Join(targetDir, id),
			ResolvedManifestPath: filepath.Join(targetDir, app.ManifestDir, id+".json"),
		})
	}
	return &app.AppContext{
		Logger:   zerolog.Nop(),
		Settings: &app.Settings{General: app.GeneralConfig{TargetDir: targetDir}, Packages: pkgs},
		Drivers:  drivers.NewFactory(),
	}
}

func writeSource(t *testing.T, appCtx *app.AppContext, id, name, content string) {
	t.Helper()
	p, _ := appCtx.Settings.GetPackage(id)
	if err := os.MkdirAll(p.URL, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.URL, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func statusOfPackage(t *testing.T, appCtx *app.AppContext, id string) PackageStatus {
	t.Helper()
	statuses, err := Status(appCtx, id)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if len(statuses) != 1 {
		t.Fatalf("Status(%s) = %+v, want one package", id, statuses)
	}
	return statuses[0]
}

func TestStatus_FollowsPullsAndRemoteChanges(t *testing.T) {
	appCtx := statusTestContext(t, "files")
	writeSource(t, appCtx, "files", "a.yml", "a")

	if s := statusOfPackage(t, appCtx, "files"); s.Status != StatusNeverPulled || s.Remote == "" {
		t.Fatalf("before a pull: %+v, want never-pulled with the remote revision", s)
	}

	if err := Pull(appCtx, "files"); err != nil {
		t.Fatal(err)
	}
	pulled := statusOfPackage(t, appCtx, "files")
	if pulled.Status != StatusUpToDate || pulled.Pulled != pulled.Remote {
		t.Fatalf("after a pull: %+v, want up-to-date", pulled)
	}

	writeSource(t, appCtx, "files", "a.yml", "changed")
	changed := statusOfPackage(t, appCtx, "files")
	if changed.Status != StatusChanged || changed.Pulled != pulled.Pulled || changed.Remote == pulled.Remote {
		t.Fatalf("after a remote change: %+v, want changed", changed)
	}
}

func TestStatus_DoesNotWriteToTheTarget(t *testing.T) {
	appCtx := statusTestContext(t, "files")
	writeSource(t, appCtx, "files", "a.yml", "a")

	statusOfPackage(t, appCtx, "files")

	if _, err := os.Stat(filepath.Join(appCtx.Settings.General.TargetDir, "files")); !os.IsNotExist(err) {
		t.Errorf("status created the mirror: %v", err)
	}
	if _, err := os.Stat(filepath.Join(appCtx.Settings.General.TargetDir, app.ManifestDir)); !os.IsNotExist(err) {
		t.Errorf("status created the manifest dir: %v", err)
	}
}

func TestStatus_ReportsAnUnreadableRemoteAndChecksTheOthers(t *testing.T) {
	appCtx := statusTestContext(t, "missing", "files")
	writeSource(t, appCtx, "files", "a.yml", "a")

	statuses, err := Status(appCtx, "")
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if len(statuses) != 2 {
		t.Fatalf("Status = %+v, want both packages", statuses)
	}
	if s := statuses[0]; s.Id != "missing" || s.Status != StatusError || s.Error == "" {
		t.Errorf("unreadable package: %+v, want an error", s)
	}
	if s := statuses[1]; s.Id != "files" || s.Status != StatusNeverPulled {
		t.Errorf("readable package: %+v, want never-pulled", s)
	}
}

func TestStatus_RefusesAnUnknownPackage(t *testing.T) {
	appCtx := statusTestContext(t, "files")
	if _, err := Status(appCtx, "nope"); err == nil {
		t.Error("Status of an unknown package succeeded")
	}
}
