package cli

import (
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

func TestPublishCmd_Arguments(t *testing.T) {
	var cli CLI
	parser, err := kong.New(&cli)
	if err != nil {
		t.Fatalf("kong.New: %v", err)
	}
	if _, err := parser.Parse([]string{"publish", "bplan", "--tag", "1.4.0", "--no-sync"}); err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cli.Publish.Id != "bplan" || cli.Publish.Tag != "1.4.0" || !cli.Publish.NoSync {
		t.Errorf("parsed %+v", cli.Publish)
	}
	if _, err := parser.Parse([]string{"publish"}); err != nil {
		t.Errorf("publish without an id should parse: %v", err)
	}
	if cli.Publish.AlsoTag != nil {
		t.Errorf("without --also-tag the configured list must stay in force, got %q", cli.Publish.AlsoTag)
	}

	release := []string{"publish", "--tag", "v1.3.0", "--also-tag", "latest", "--also-tag", "stable", "--skip-unchanged", "--since", "latest"}
	if _, err := parser.Parse(release); err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if strings.Join(cli.Publish.AlsoTag, ",") != "latest,stable" || !cli.Publish.SkipUnchanged || cli.Publish.Since != "latest" {
		t.Errorf("parsed %+v", cli.Publish)
	}
}
