package pkg

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/lib/drivers"
	"github.com/ldproxy/xtralink/lib/drivers/gittest"
	rt "github.com/ldproxy/xtralink/lib/drivers/registrytest"
)

type autoTagFixture struct {
	skipFixture
	appCtx *app.AppContext
	log    *bytes.Buffer
}

func newAutoTagFixture(t *testing.T, extraConfig string) autoTagFixture {
	repo := gittest.NewRepo(t)
	repo.Commit(map[string]string{"a.yml": "a"})
	registry := rt.New(t)
	f := autoTagFixture{skipFixture: skipFixture{repo: repo, registry: registry, config: `
packages:
  - id: configs
    type: GIT
    url: ` + repo.URL + `
publications:
  - id: pub
    from: configs
    to: oci://` + registry.Host + `/x/pub
    autoTag: true
    gitTag: true
` + extraConfig}}
	f.appCtx, f.log = newAppContext(t, f.config)
	return f
}

func on(year int, month time.Month, day int) func() time.Time {
	return func() time.Time { return time.Date(year, month, day, 12, 0, 0, 0, time.UTC) }
}

func (f autoTagFixture) release(t *testing.T, now func() time.Time) (stdout string) {
	t.Helper()
	var out bytes.Buffer
	f.publishTraffic(t, f.appCtx, PublishOptions{Now: now, Stdout: &out})
	return out.String()
}

func (f autoTagFixture) change(t *testing.T, content string) {
	t.Helper()
	f.repo.Commit(map[string]string{"a.yml": content})
	f.appCtx.Drivers = drivers.NewFactory()
}

func (f autoTagFixture) versionOn(t *testing.T, tag string) string {
	t.Helper()
	return publishedImage(t, "oci://"+f.registry.Host+"/x/pub", tag).Version
}

func (f autoTagFixture) assertReleased(t *testing.T, version, stdout string) {
	t.Helper()
	if stdout != "pub "+version+"\n" {
		t.Errorf("stdout = %q, want %q", stdout, "pub "+version+"\n")
	}
	released, ok := f.registry.Resolve("x/pub", version)
	if !ok {
		t.Fatalf("no tag %s", version)
	}
	if latest, _ := f.registry.Resolve("x/pub", "latest"); latest != released {
		t.Errorf("latest does not point at %s", version)
	}
	if got := f.versionOn(t, version); got != version {
		t.Errorf("the index under %s records version %q", version, got)
	}
	if !strings.Contains(f.log.String(), `"tag":"`+version+`"`) {
		t.Errorf("the log should name the released version %s: %s", version, f.log)
	}
}

func TestAutoTag_ReleasesTheNextCalverOfTheMonth(t *testing.T) {
	f := newAutoTagFixture(t, "")
	december := on(2026, time.December, 10)

	f.assertReleased(t, "2026.12.100", f.release(t, december))

	f.change(t, "changed")
	f.assertReleased(t, "2026.12.101", f.release(t, december))
}

func TestAutoTag_UnchangedContentPushesAndPrintsNothing(t *testing.T) {
	f := newAutoTagFixture(t, "")
	december := on(2026, time.December, 10)
	f.release(t, december)

	manifestRequests := f.registry.ManifestRequests()
	var out bytes.Buffer
	if f.publishTraffic(t, f.appCtx, PublishOptions{Now: december, Stdout: &out}) {
		t.Error("unchanged content was pushed")
	}
	if requests := f.registry.ManifestRequests() - manifestRequests; requests != 1 {
		t.Errorf("%d manifest requests, want only the one reading latest: no version is computed for unchanged content", requests)
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want nothing for an unchanged publication", out.String())
	}
	if strings.Count(f.log.String(), `"message":"published"`) != 1 {
		t.Error("an unchanged publication was logged as released")
	}
	if !strings.Contains(f.log.String(), "publication unchanged") || !strings.Contains(f.log.String(), `"version":"2026.12.100"`) {
		t.Errorf("the log should say unchanged and name the version on latest: %s", f.log)
	}
}

func TestAutoTag_EveryMonthStartsAt100(t *testing.T) {
	f := newAutoTagFixture(t, "")

	f.assertReleased(t, "2026.9.100", f.release(t, on(2026, time.September, 15)))
	f.change(t, "second")
	f.assertReleased(t, "2026.9.101", f.release(t, on(2026, time.September, 20)))
	f.change(t, "third")
	f.assertReleased(t, "2026.12.100", f.release(t, on(2026, time.December, 1)))
	f.change(t, "fourth")
	f.assertReleased(t, "2027.1.100", f.release(t, on(2027, time.January, 1)))
}

func TestAutoTag_ForeignTagsStartAt100(t *testing.T) {
	for _, tag := range []string{"v1.3.0", "2026.12", "2026.012.100", "2027.1.105", "2026.11.140"} {
		t.Run(tag, func(t *testing.T) {
			f := newAutoTagFixture(t, "")
			f.registry.AddIndex(t, "x/pub", tag, nil)
			f.assertReleased(t, "2026.12.100", f.release(t, on(2026, time.December, 10)))
		})
	}
}

func TestAutoTag_LatestFromAnotherMonthStartsAt100(t *testing.T) {
	f := newAutoTagFixture(t, "")
	f.registry.AddIndex(t, "x/pub", "latest", map[string]string{ocispec.AnnotationVersion: "2027.1.105"})
	f.assertReleased(t, "2026.12.100", f.release(t, on(2026, time.December, 10)))
}

func TestAutoTag_CountsOnFromTheHighestReleaseWhenLatestWasMovedBack(t *testing.T) {
	f := newAutoTagFixture(t, "")
	december := on(2026, time.December, 10)
	f.release(t, december)
	for _, content := range []string{"101", "102", "103"} {
		f.change(t, content)
		f.release(t, december)
	}
	first, _ := f.registry.Resolve("x/pub", "2026.12.100")
	f.registry.Tag("x/pub", "latest", first)

	f.change(t, "after the rollback")
	f.assertReleased(t, "2026.12.104", f.release(t, december))
}

func TestAutoTag_RefusesATagThatAlreadyExists(t *testing.T) {
	f := newAutoTagFixture(t, "")
	december := on(2026, time.December, 10)
	f.release(t, december)
	latest, _ := f.registry.Resolve("x/pub", "latest")
	parallelRelease := f.registry.AddIndex(t, "x/pub", "", nil)
	f.registry.TagAfterListing("x/pub", "2026.12.101", parallelRelease.Digest)
	f.change(t, "changed")

	uploads := f.registry.ManifestUploads() + f.registry.BlobUploads()
	var out bytes.Buffer
	err := Publish(f.appCtx, PublishOptions{Now: december, Stdout: &out})
	if err == nil || !strings.Contains(err.Error(), "2026.12.101 already exists") {
		t.Fatalf("expected the existing tag to be refused, got %v", err)
	}
	if f.registry.ManifestUploads()+f.registry.BlobUploads() != uploads {
		t.Error("something was pushed although the tag exists")
	}
	if d, _ := f.registry.Resolve("x/pub", "latest"); d != latest {
		t.Error("latest moved although the tag exists")
	}
	if _, _, found := f.repo.TagCommit("pub/2026.12.101"); found {
		t.Error("a git tag was set although the image tag exists")
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want nothing", out.String())
	}
}

func TestAutoTag_FailsWhenAParallelRunTookTheTagRightAfterThePush(t *testing.T) {
	for _, tag := range []string{"2026.12.101", "latest"} {
		t.Run(tag, func(t *testing.T) {
			f := newAutoTagFixture(t, "")
			december := on(2026, time.December, 10)
			f.release(t, december)
			parallelRelease := f.registry.AddIndex(t, "x/pub", "", nil)
			f.registry.RetagAfterPut("x/pub", tag, parallelRelease.Digest)
			f.change(t, "changed")

			var out bytes.Buffer
			err := Publish(f.appCtx, PublishOptions{Now: december, Stdout: &out})
			if err == nil || !strings.Contains(err.Error(), ":"+tag+" points at "+parallelRelease.Digest.String()) {
				t.Fatalf("expected the lost race on %s to fail, got %v", tag, err)
			}
			if _, _, found := f.repo.TagCommit("pub/2026.12.101"); found {
				t.Error("a git tag was set for a release whose tags another run took")
			}
			if out.Len() != 0 {
				t.Errorf("stdout = %q, want nothing", out.String())
			}
		})
	}
}

func TestAutoTag_GitTagsTheComputedVersion(t *testing.T) {
	f := newAutoTagFixture(t, "")
	f.release(t, on(2026, time.December, 10))

	if _, _, found := f.repo.TagCommit("pub/2026.12.100"); !found {
		t.Error("the release should be git-tagged pub/2026.12.100")
	}
	if _, _, found := f.repo.TagCommit("pub/latest"); found {
		t.Error("latest must not be git-tagged")
	}
}

func TestAutoTag_ExtraTagsAddToLatest(t *testing.T) {
	f := newAutoTagFixture(t, "    alsoTag: [stable]\n")
	december := on(2026, time.December, 10)
	f.release(t, december)
	for _, tag := range []string{"latest", "stable"} {
		if f.versionOn(t, tag) != "2026.12.100" {
			t.Errorf("%s should point at the release", tag)
		}
	}

	f.change(t, "changed")
	var out bytes.Buffer
	f.publishTraffic(t, f.appCtx, PublishOptions{Now: december, Stdout: &out, AlsoTags: []string{"edge"}})
	for tag, want := range map[string]string{"latest": "2026.12.101", "edge": "2026.12.101", "stable": "2026.12.100"} {
		if got := f.versionOn(t, tag); got != want {
			t.Errorf("--also-tag edge: %s points at %q, want %q", tag, got, want)
		}
	}
}

func TestAutoTag_RefusesOptionsItDecides(t *testing.T) {
	f := newAutoTagFixture(t, "")
	for name, opts := range map[string]PublishOptions{
		"--tag":            {Tag: "1.0"},
		"--since":          {Since: "1.0"},
		"--skip-unchanged": {SkipUnchanged: true},
	} {
		t.Run(name, func(t *testing.T) {
			opts.Id = "pub"
			err := Publish(f.appCtx, opts)
			if err == nil || !strings.Contains(err.Error(), name+" cannot be used with autoTag") {
				t.Fatalf("expected %s to be refused, got %v", name, err)
			}
			if strings.Contains(f.log.String(), `"message":"processing remote"`) {
				t.Error("the source was pulled before the option was refused")
			}
			if f.registry.ManifestUploads()+f.registry.BlobUploads() != 0 {
				t.Error("something was pushed")
			}
		})
	}
}

func TestAutoTag_PublishingAllAppliesTagOptionsToTheOthersOnly(t *testing.T) {
	f := newAutoTagFixture(t, `  - id: plain
    from: configs
    to: oci://`+rt.New(t).Host+`/x/plain
`)
	var out bytes.Buffer
	err := Publish(f.appCtx, PublishOptions{Tag: "1.0", SkipUnchanged: true, Now: on(2026, time.December, 10), Stdout: &out})
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if out.String() != "pub 2026.12.100\nplain 1.0\n" {
		t.Errorf("stdout = %q, want both publications released", out.String())
	}
	if !strings.Contains(f.log.String(), `"publication":"pub","ignored":["--tag","--skip-unchanged"]`) {
		t.Errorf("the log should say which options the autoTag publication ignores: %s", f.log)
	}
}

type brokenStdout struct{}

func (brokenStdout) Write([]byte) (int, error) { return 0, errors.New("stdout closed") }

func TestPublish_AFailedStdoutWriteNeitherFailsNorStopsReleases(t *testing.T) {
	f := newAutoTagFixture(t, `  - id: second
    from: configs
    to: oci://`+rt.New(t).Host+`/x/second
    tag: "1.0"
`)
	if err := Publish(f.appCtx, PublishOptions{Now: on(2026, time.December, 10), Stdout: brokenStdout{}}); err != nil {
		t.Fatalf("a pushed release failed over its stdout line: %v", err)
	}
	if strings.Count(f.log.String(), `"message":"published"`) != 2 {
		t.Error("the publication after the failed write was not published")
	}
	if strings.Count(f.log.String(), `"error":"stdout closed"`) != 2 {
		t.Errorf("each failed write should be logged: %s", f.log)
	}
}

func TestPublish_PrintsTheReleasedVersionOfEveryPushedPublication(t *testing.T) {
	f := newSkipFixture(t)
	appCtx, _ := newAppContext(t, f.config)
	var out bytes.Buffer
	if err := Publish(appCtx, PublishOptions{Stdout: &out}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if out.String() != "pub 1.0\n" {
		t.Errorf("stdout = %q, want %q", out.String(), "pub 1.0\n")
	}
}

func TestAutoTag_DryRunTellsWhatItWouldDoAndPushesNothing(t *testing.T) {
	f := newAutoTagFixture(t, "")
	december := on(2026, time.December, 10)
	dryRun := func() string {
		t.Helper()
		var out bytes.Buffer
		if f.publishTraffic(t, f.appCtx, PublishOptions{DryRun: true, Now: december, Stdout: &out}) {
			t.Error("a dry run pushed")
		}
		return out.String()
	}

	if got := dryRun(); got != "pub push 2026.12.100\n" {
		t.Errorf("first dry run printed %q, want the version it would release", got)
	}
	if _, ok := f.registry.Resolve("x/pub", "latest"); ok {
		t.Error("a dry run set latest")
	}
	if _, _, found := f.repo.TagCommit("pub/2026.12.100"); found {
		t.Error("a dry run set the git tag")
	}

	f.release(t, december)
	if got := dryRun(); got != "pub skip\n" {
		t.Errorf("dry run of unchanged content printed %q, want skip", got)
	}

	f.change(t, "changed")
	if got := dryRun(); got != "pub push 2026.12.101\n" {
		t.Errorf("dry run of changed content printed %q, want the next version", got)
	}
}
