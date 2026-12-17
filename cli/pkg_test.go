package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alecthomas/kong"
	"github.com/rs/zerolog"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/app/workflows/actions"
	"github.com/ldproxy/xtralink/lib/drivers"
	"github.com/ldproxy/xtralink/lib/workflows"
)

func pushTestContext(t *testing.T) *app.AppContext {
	t.Helper()
	targetDir := t.TempDir()
	pkgs := []app.Package{
		{Id: "files", Type: "FS", URL: t.TempDir(), ResolvedLocalPath: filepath.Join(targetDir, "files")},
		{Id: "unpulled", Type: "FS", URL: t.TempDir(), ResolvedLocalPath: filepath.Join(targetDir, "unpulled")},
		{Id: "gitpkg", Type: "GIT", URL: "https://example.com/repo.git", ResolvedLocalPath: filepath.Join(targetDir, "gitpkg")},
	}
	for _, p := range pkgs {
		if p.Id != "unpulled" {
			if err := os.MkdirAll(p.ResolvedLocalPath, 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	return &app.AppContext{
		Logger:   zerolog.Nop(),
		Settings: &app.Settings{General: app.GeneralConfig{TargetDir: targetDir}, Packages: pkgs},
		Drivers:  drivers.NewFactory(),
	}
}

// "pkg push" on the command line and "pkg:push" in a workflow are one
// operation: same effect, same errors - the action only names itself in
// front of them.
func TestPkgPushCmd_BehavesLikeThePkgPushAction(t *testing.T) {
	appCtx := pushTestContext(t)
	files, _ := appCtx.Settings.GetPackage("files")
	action := &actions.PushAction{AppCtx: appCtx}

	for _, id := range []string{"files", "unpulled", "gitpkg", "does-not-exist"} {
		t.Run(id, func(t *testing.T) {
			name := id + ".txt"
			if err := os.WriteFile(filepath.Join(files.ResolvedLocalPath, name), []byte(id), 0o644); err != nil {
				t.Fatal(err)
			}

			cmdErr := (&PushCmd{Id: id}).Run(appCtx)
			_, actionErr := action.Run(&workflows.StepContext{Params: map[string]any{"pkg": id}})

			if (cmdErr == nil) != (actionErr == nil) || (cmdErr != nil && "pkg:push: "+cmdErr.Error() != actionErr.Error()) {
				t.Errorf("pkg push returned %v, pkg:push returned %v", cmdErr, actionErr)
			}
			if cmdErr != nil && strings.Contains(cmdErr.Error(), "pkg:push") {
				t.Errorf("pkg push error %q should not speak of the workflow action", cmdErr)
			}
		})
	}

	if _, err := os.Stat(filepath.Join(files.URL, "files.txt")); err != nil {
		t.Errorf("pkg push should have carried files.txt to the remote: %v", err)
	}
}

func TestPkgPushCmd_TakesOnlyAPackageId(t *testing.T) {
	var cli struct {
		Pkg Pkg `cmd:""`
	}
	parser, err := kong.New(&cli)
	if err != nil {
		t.Fatalf("kong.New: %v", err)
	}
	if _, err := parser.Parse([]string{"pkg", "push", "files"}); err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cli.Pkg.Push.Id != "files" {
		t.Errorf("Id = %q, want files", cli.Pkg.Push.Id)
	}
	if _, err := parser.Parse([]string{"pkg", "push", "source", "target", "tag"}); err == nil {
		t.Error("the old source/target/tag form should be rejected")
	}
}

func TestPubPushCmd_Arguments(t *testing.T) {
	var cli CLI
	parser, err := kong.New(&cli)
	if err != nil {
		t.Fatalf("kong.New: %v", err)
	}
	if _, err := parser.Parse([]string{"pub", "push", "bplan", "--tag", "1.4.0", "--no-sync"}); err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cli.Pub.Push.Id != "bplan" || cli.Pub.Push.Tag != "1.4.0" || !cli.Pub.Push.NoSync {
		t.Errorf("parsed %+v", cli.Pub.Push)
	}
	if _, err := parser.Parse([]string{"pub", "push"}); err != nil {
		t.Errorf("pub push without an id should parse: %v", err)
	}
	if cli.Pub.Push.AlsoTag != nil {
		t.Errorf("without --also-tag the configured list must stay in force, got %q", cli.Pub.Push.AlsoTag)
	}

	release := []string{"pub", "push", "--tag", "v1.3.0", "--also-tag", "latest", "--also-tag", "stable", "--skip-unchanged", "--since", "latest"}
	if _, err := parser.Parse(release); err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if strings.Join(cli.Pub.Push.AlsoTag, ",") != "latest,stable" || !cli.Pub.Push.SkipUnchanged || cli.Pub.Push.Since != "latest" {
		t.Errorf("parsed %+v", cli.Pub.Push)
	}
}

func statusTestContext(t *testing.T) *app.AppContext {
	t.Helper()
	appCtx := pushTestContext(t)
	for i, p := range appCtx.Settings.Packages {
		appCtx.Settings.Packages[i].ResolvedManifestPath = filepath.Join(appCtx.Settings.General.TargetDir, app.ManifestDir, p.Id+".json")
	}
	return appCtx
}

func TestPkgStatusCmd_ExitCodeTellsWhetherToPull(t *testing.T) {
	appCtx := statusTestContext(t)
	files, _ := appCtx.Settings.GetPackage("files")
	exitCode := func(err error) int {
		var coder interface{ ExitCode() int }
		switch {
		case err == nil:
			return 0
		case errors.As(err, &coder):
			return coder.ExitCode()
		default:
			return 1
		}
	}
	run := func(cmd *StatusCmd) (string, int) {
		var out strings.Builder
		cmd.out = &out
		return out.String(), exitCode(cmd.Run(appCtx))
	}

	if _, code := run(&StatusCmd{Id: "files"}); code != 2 {
		t.Errorf("never pulled: exit code %d, want 2", code)
	}

	if err := (&PullCmd{Id: "files"}).Run(appCtx); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	cmd := &StatusCmd{Id: "files", JSON: true, out: &out}
	if code := exitCode(cmd.Run(appCtx)); code != 0 {
		t.Errorf("after a pull: exit code %d, want 0", code)
	}
	if !strings.Contains(out.String(), `"status": "up-to-date"`) {
		t.Errorf("json output = %s", out.String())
	}

	if err := os.WriteFile(filepath.Join(files.URL, "new.txt"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, code := run(&StatusCmd{Id: "files"}); code != 2 {
		t.Errorf("remote changed: exit code %d, want 2", code)
	}

	if _, code := run(&StatusCmd{Id: "gitpkg"}); code != 1 {
		t.Errorf("unreachable remote: exit code %d, want 1", code)
	}
}

func TestPkgStatusCmd_PrintsOneTabSeparatedLinePerPackage(t *testing.T) {
	appCtx := statusTestContext(t)
	var out strings.Builder
	(&StatusCmd{Id: "files", out: &out}).Run(appCtx)

	fields := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\t")
	if len(fields) != 5 || fields[0] != "files" || fields[1] != "FS" || fields[2] != "never-pulled" || fields[3] != "" || fields[4] == "" {
		t.Errorf("output = %q, want files, FS, never-pulled, no pulled revision, the remote one", out.String())
	}
}
