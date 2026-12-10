package pkg

import (
	"bytes"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/lib/drivers"
	"github.com/ldproxy/xtralink/lib/drivers/gittest"
	"github.com/ldproxy/xtralink/lib/drivers/registrytest"
)

// newAppContext loads config like the CLI does; log collects what it logs.
func newAppContext(t *testing.T, config string) (appCtx *app.AppContext, log *bytes.Buffer) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, ".xtralink.yml")
	config = "settings:\n  targetDir: " + filepath.Join(dir, "mirrors") + "\n" + config
	if err := os.WriteFile(path, []byte(config), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	settings, err := app.LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	log = &bytes.Buffer{}
	return &app.AppContext{
		Logger:   zerolog.New(log),
		Settings: settings,
		Drivers:  drivers.NewFactory(),
	}, log
}

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	}
}

func assertMirror(t *testing.T, appCtx *app.AppContext, pkgId string, want ...string) {
	t.Helper()
	p, err := appCtx.Settings.GetPackage(pkgId)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := drivers.ScanManifest(p.ResolvedLocalPath)
	if err != nil {
		t.Fatalf("ScanManifest: %v", err)
	}
	var got []string
	for rel := range manifest {
		got = append(got, rel)
	}
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("mirror of %s = %v, want %v", pkgId, got, want)
	}
}

func assertFileContent(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != want {
		t.Errorf("%s = %q, want %q", path, got, want)
	}
}

// A full-repository GIT package's mirror is the clone itself, .git
// included; none of that may reach the image.
func TestPublish_RoundTripFromGitThroughRegistry(t *testing.T) {
	repo := gittest.NewRepo(t)
	repo.Commit(map[string]string{
		"bplan/a.yml":      "a",
		"bplan/README.md":  "readme",
		"bplan/sub/b.yml":  "b",
		"shared/c.yml":     "c",
		"other/d.yml":      "d",
		"drafts/e.yml":     "e",
		"shared/drafts.md": "x",
	})
	registry := registrytest.Start(t)

	appCtx, _ := newAppContext(t, `
packages:
  - id: configs
    type: GIT
    url: `+repo.URL+`
  - id: pulled
    type: OCI
    url: oci://`+registry+`/my-org/bplan
    tag: 1.0.0
publications:
  - id: bplan
    from: configs
    include: ["bplan/**", "shared/**"]
    exclude: ["**/*.md"]
    to: oci://`+registry+`/my-org/bplan
    tag: 1.0.0
`)

	if err := Publish(appCtx, PublishOptions{Id: "bplan"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	configs, _ := appCtx.Settings.GetPackage("configs")
	if _, err := os.Stat(filepath.Join(configs.ResolvedLocalPath, ".git")); err != nil {
		t.Fatalf("expected the source mirror to be a clone with .git: %v", err)
	}

	if err := Pull(appCtx, "pulled"); err != nil {
		t.Fatalf("Pull: %v", err)
	}
	assertMirror(t, appCtx, "pulled", "bplan/a.yml", "bplan/sub/b.yml", "shared/c.yml")
}

func TestPublish_TagFlagOverridesConfiguredTag(t *testing.T) {
	source := t.TempDir()
	writeFiles(t, source, map[string]string{"a.yml": "a"})
	registry := registrytest.Start(t)
	appCtx, _ := newAppContext(t, `
packages:
  - id: files
    type: FS
    url: `+source+`
  - id: pulled
    type: OCI
    url: oci://`+registry+`/x/files
    tag: "2.0"
publications:
  - id: pub
    from: files
    to: oci://`+registry+`/x/files
    tag: "1.0"
`)

	if err := Publish(appCtx, PublishOptions{Tag: "2.0"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if err := Pull(appCtx, "pulled"); err != nil {
		t.Fatalf("Pull of the overridden tag: %v", err)
	}
	assertMirror(t, appCtx, "pulled", "a.yml")
}

func TestPublish_PullsEachSourceOnce(t *testing.T) {
	source := t.TempDir()
	writeFiles(t, source, map[string]string{"a/x.yml": "x", "b/y.yml": "y"})
	registry := registrytest.Start(t)
	config := `
packages:
  - id: files
    type: FS
    url: ` + source + `
publications:
  - id: a
    from: files
    include: ["a/**"]
    to: oci://` + registry + `/x/a
  - id: b
    from: files
    include: ["b/**"]
    to: oci://` + registry + `/x/b
`

	appCtx, log := newAppContext(t, config)
	if err := Publish(appCtx, PublishOptions{Tag: "latest"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if pulls := strings.Count(log.String(), `"message":"processing remote"`); pulls != 1 {
		t.Errorf("source pulled %d times, want 1", pulls)
	}
	if published := strings.Count(log.String(), `"message":"published"`); published != 2 {
		t.Errorf("%d publications published, want 2", published)
	}

	log.Reset()
	if err := Publish(appCtx, PublishOptions{Tag: "latest", NoSync: true}); err != nil {
		t.Fatalf("Publish --no-sync: %v", err)
	}
	if strings.Contains(log.String(), `"message":"processing remote"`) {
		t.Error("--no-sync must not pull")
	}
}

func TestPublish_NoSyncWithoutMirrorIsError(t *testing.T) {
	appCtx, _ := newAppContext(t, `
packages:
  - id: files
    type: FS
    url: `+t.TempDir()+`
publications:
  - id: pub
    from: files
    to: oci://127.0.0.1:1/x/files
`)
	err := Publish(appCtx, PublishOptions{Id: "pub", Tag: "latest", NoSync: true})
	if err == nil || !strings.Contains(err.Error(), "no local mirror") {
		t.Errorf("expected a missing-mirror error, got %v", err)
	}
}

func TestPublish_UnknownIdIsError(t *testing.T) {
	appCtx, _ := newAppContext(t, `
packages:
  - id: files
    type: FS
    url: /tmp/files
`)
	if err := Publish(appCtx, PublishOptions{Id: "nope", NoSync: true}); err == nil {
		t.Error("expected an error for an unknown publication")
	}
	if err := Publish(appCtx, PublishOptions{NoSync: true}); err == nil {
		t.Error("expected an error when there are no publications")
	}
}

func TestPublish_GitTag(t *testing.T) {
	repo := gittest.NewRepo(t)
	first := repo.Commit(map[string]string{"a.yml": "first"})
	registry := registrytest.Start(t)
	appCtx, log := newAppContext(t, `
packages:
  - id: configs
    type: GIT
    url: `+repo.URL+`
  - id: pulled
    type: OCI
    url: oci://`+registry+`/my-org/bplan
    tag: 1.4.0
publications:
  - id: bplan
    from: configs
    to: oci://`+registry+`/my-org/bplan
    tag: 1.4.0
    gitTag: true
`)

	if err := Publish(appCtx, PublishOptions{Id: "bplan"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	commit, message, found := repo.TagCommit("bplan/1.4.0")
	if !found || commit != first {
		t.Fatalf("tag bplan/1.4.0 points at %s (found %v), want the pulled commit %s", commit, found, first)
	}
	if !strings.Contains(message, "sha256:") || !strings.Contains(log.String(), extractDigest(message)) {
		t.Errorf("tag message %q should carry the published image digest", message)
	}

	if err := Publish(appCtx, PublishOptions{Id: "bplan"}); err != nil {
		t.Fatalf("an identical second publish should succeed, got %v", err)
	}

	repo.Commit(map[string]string{"a.yml": "second"})
	// A fresh context: one process pulls a repository at most once.
	appCtx.Drivers = drivers.NewFactory()
	err := Publish(appCtx, PublishOptions{Id: "bplan"})
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("publishing another commit under the same tag should fail, got %v", err)
	}
	if commit, _, _ := repo.TagCommit("bplan/1.4.0"); commit != first {
		t.Errorf("the git tag moved to %s", commit)
	}

	// The conflict is found before the image is pushed, so the image under
	// that tag still holds the first commit's content.
	if err := Pull(appCtx, "pulled"); err != nil {
		t.Fatalf("Pull: %v", err)
	}
	pulled, _ := appCtx.Settings.GetPackage("pulled")
	assertFileContent(t, filepath.Join(pulled.ResolvedLocalPath, "a.yml"), "first")
}

func TestPublish_RefusesGitTagLatestFromTagFlag(t *testing.T) {
	appCtx, _ := newAppContext(t, `
packages:
  - id: configs
    type: GIT
    url: /tmp/repo.git
publications:
  - id: bplan
    from: configs
    to: oci://127.0.0.1:1/x/bplan
    tag: "1.0"
    gitTag: true
`)
	err := Publish(appCtx, PublishOptions{Id: "bplan", Tag: "latest", NoSync: true})
	if err == nil || !strings.Contains(err.Error(), "--tag") {
		t.Errorf("expected a --tag error, got %v", err)
	}
}

func TestPull_PackageFiltersRestrictTheMirror(t *testing.T) {
	source := t.TempDir()
	writeFiles(t, source, map[string]string{"a.yml": "a", "b.md": "b", "drafts/c.yml": "c"})
	appCtx, _ := newAppContext(t, `
packages:
  - id: files
    type: FS
    url: `+source+`
    include: ["**/*.yml"]
    exclude: ["drafts/**"]
`)
	if err := Pull(appCtx, "files"); err != nil {
		t.Fatalf("Pull: %v", err)
	}
	assertMirror(t, appCtx, "files", "a.yml")

	if err := Pull(appCtx, "files"); err != nil {
		t.Fatalf("second Pull: %v", err)
	}
	assertMirror(t, appCtx, "files", "a.yml")
}

func TestPull_FilteredGitPackageMirrorHasNoGitDir(t *testing.T) {
	repo := gittest.NewRepo(t)
	repo.Commit(map[string]string{"a.yml": "a", "b.md": "b"})
	appCtx, _ := newAppContext(t, `
packages:
  - id: configs
    type: GIT
    url: `+repo.URL+`
    exclude: ["*.md"]
`)
	if err := Pull(appCtx, "configs"); err != nil {
		t.Fatalf("Pull: %v", err)
	}
	assertMirror(t, appCtx, "configs", "a.yml")
}

func extractDigest(message string) string {
	i := strings.Index(message, "sha256:")
	return strings.Fields(message[i:])[0]
}
