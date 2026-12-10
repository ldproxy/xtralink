package pkg

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/lib/drivers"
	"github.com/ldproxy/xtralink/lib/drivers/gittest"
	rt "github.com/ldproxy/xtralink/lib/drivers/registrytest"
)

func publishedImage(t *testing.T, url, tag string) drivers.PublishedImage {
	t.Helper()
	published, err := drivers.NewOCIDriver(zerolog.Nop()).Published(drivers.Remote{URL: url}, tag)
	if err != nil {
		t.Fatalf("Published: %v", err)
	}
	return published
}

func publishedContentDigest(t *testing.T, url, tag string) string {
	t.Helper()
	return publishedImage(t, url, tag).ContentDigest.String()
}

func TestPublish_MergesSourcesWithPathAndInto(t *testing.T) {
	base, schema := t.TempDir(), t.TempDir()
	writeFiles(t, base, map[string]string{
		"opt/projects/config/a.yml": "base",
		"opt/projects/www/x.html":   "base",
		"opt/projects/other.txt":    "excluded",
	})
	writeFiles(t, schema, map[string]string{"share/schema/s.xsd": "schema", "share/x.html": "schema"})
	registry := rt.New(t)
	appCtx, _ := newAppContext(t, `
packages:
  - id: base
    type: FS
    url: `+base+`
  - id: schema
    type: FS
    url: `+schema+`
  - id: pulled
    type: OCI
    url: oci://`+registry.Host+`/x/merged
    tag: "1.0"
publications:
  - id: merged
    to: oci://`+registry.Host+`/x/merged
    tag: "1.0"
    sources:
      - from: base
        path: opt/projects
        include: [config/**, www/**]
      - from: schema
        path: share
        into: www
`)

	if err := Publish(appCtx, PublishOptions{Id: "merged"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if err := Pull(appCtx, "pulled"); err != nil {
		t.Fatalf("Pull: %v", err)
	}
	assertMirror(t, appCtx, "pulled", "config/a.yml", "www/x.html", "www/schema/s.xsd")
	pulled, _ := appCtx.Settings.GetPackage("pulled")
	assertFileContent(t, filepath.Join(pulled.ResolvedLocalPath, "www", "x.html"), "schema")
}

func TestPublish_FromShorthandPublishesWhatOneSourceDoes(t *testing.T) {
	source := t.TempDir()
	writeFiles(t, source, map[string]string{"a/x.yml": "x", "a/y.md": "y", "b/z.yml": "z"})
	registry := rt.New(t)
	appCtx, _ := newAppContext(t, `
packages:
  - id: files
    type: FS
    url: `+source+`
publications:
  - id: short
    from: files
    include: ["a/**"]
    exclude: ["**/*.md"]
    to: oci://`+registry.Host+`/x/short
  - id: long
    sources:
      - from: files
        include: ["a/**"]
        exclude: ["**/*.md"]
    to: oci://`+registry.Host+`/x/long
`)
	if err := Publish(appCtx, PublishOptions{Tag: "latest"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	short := publishedContentDigest(t, "oci://"+registry.Host+"/x/short", "latest")
	long := publishedContentDigest(t, "oci://"+registry.Host+"/x/long", "latest")
	if short == "" || short != long {
		t.Errorf("content digests differ: from %q, sources %q", short, long)
	}
}

func TestPublish_PullsEachPackageOnceAcrossSourcesAndPublications(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	writeFiles(t, a, map[string]string{"x/a.yml": "a", "y/a.yml": "a"})
	writeFiles(t, b, map[string]string{"b.yml": "b"})
	registry := rt.New(t)
	appCtx, log := newAppContext(t, `
packages:
  - id: a
    type: FS
    url: `+a+`
  - id: b
    type: FS
    url: `+b+`
publications:
  - id: one
    to: oci://`+registry.Host+`/x/one
    sources:
      - from: a
        path: x
      - from: b
      - from: a
        path: y
        into: y
  - id: two
    to: oci://`+registry.Host+`/x/two
    sources:
      - from: b
      - from: a
`)
	if err := Publish(appCtx, PublishOptions{Tag: "latest"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if pulls := strings.Count(log.String(), `"message":"processing remote"`); pulls != 2 {
		t.Errorf("%d pulls, want one per package (2)", pulls)
	}
}

func TestPublish_GitTagsEveryGitSourceOnItsOwnCommit(t *testing.T) {
	first, second := gittest.NewRepo(t), gittest.NewRepo(t)
	firstCommit := first.Commit(map[string]string{"config/a.yml": "a"})
	secondCommit := second.Commit(map[string]string{"proj/b.yml": "b"})
	files := t.TempDir()
	writeFiles(t, files, map[string]string{"www/c.html": "c"})
	registry := rt.New(t)
	config := `
packages:
  - id: first
    type: GIT
    url: ` + first.URL + `
  - id: second
    type: GIT
    url: ` + second.URL + `
  - id: files
    type: FS
    url: ` + files + `
publications:
  - id: merged
    to: oci://` + registry.Host + `/x/merged
    tag: "1.0"
    alsoTag: [latest]
    gitTag: true
    sources:
      - from: first
      - from: files
      - from: second
`
	appCtx, _ := newAppContext(t, config)
	if err := Publish(appCtx, PublishOptions{}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	for _, c := range []struct {
		repo *gittest.Repo
		want string
	}{{first, firstCommit.String()}, {second, secondCommit.String()}} {
		commit, message, found := c.repo.TagCommit("merged/1.0")
		if !found || commit.String() != c.want {
			t.Errorf("merged/1.0 in %s points at %s (found %v), want %s", c.repo.URL, commit, found, c.want)
		}
		if !strings.Contains(message, "sha256:") {
			t.Errorf("tag message %q should carry the image digest", message)
		}
		if _, _, found := c.repo.TagCommit("merged/latest"); found {
			t.Error("gitTag must only use the main tag, not alsoTag")
		}
	}

	// One source already tagged elsewhere: nothing is pushed, no tag set.
	second.Commit(map[string]string{"proj/b.yml": "changed"})
	appCtx, _ = newAppContext(t, config)
	uploads := registry.ManifestUploads()
	err := Publish(appCtx, PublishOptions{})
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("expected the tag conflict in the second repository, got %v", err)
	}
	if registry.ManifestUploads() != uploads {
		t.Error("the image was pushed despite the git tag conflict")
	}
}

func TestPublish_AlsoTagsTagTheOneUpload(t *testing.T) {
	source := t.TempDir()
	writeFiles(t, source, map[string]string{"a.yml": "a"})
	registry := rt.New(t)
	appCtx, log := newAppContext(t, `
packages:
  - id: files
    type: FS
    url: `+source+`
publications:
  - id: pub
    from: files
    to: oci://`+registry.Host+`/x/pub
    tag: "1.0"
    alsoTag: [latest, stable]
`)
	if err := Publish(appCtx, PublishOptions{}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	main, _ := registry.Resolve("x/pub", "1.0")
	for _, tag := range []string{"latest", "stable"} {
		if d, ok := registry.Resolve("x/pub", tag); !ok || d != main {
			t.Errorf("%s resolves to %s (%v), want the index %s", tag, d, ok, main)
		}
	}
	// The layer and the configs of the amd64 and the arm64 image.
	if uploads := registry.BlobUploads(); uploads != 3 {
		t.Errorf("%d blobs uploaded, want 3: the extra tags must not upload anything", uploads)
	}
	if !strings.Contains(log.String(), `"also_tags":["latest","stable"]`) {
		t.Errorf("the log should name the extra tags: %s", log)
	}

	if err := Publish(appCtx, PublishOptions{Tag: "2.0", AlsoTags: []string{"edge"}}); err != nil {
		t.Fatalf("Publish --also-tag: %v", err)
	}
	second, ok := registry.Resolve("x/pub", "2.0")
	if !ok || second == main {
		t.Error("--tag 2.0 should tag an index of its own: it records its version")
	}
	if d, _ := registry.Resolve("x/pub", "edge"); d != second {
		t.Error("--also-tag edge should tag the published index")
	}
	if registry.BlobUploads() != 3 {
		t.Error("republishing the same content uploaded blobs again")
	}
	if !strings.Contains(log.String(), `"also_tags":["edge"]`) {
		t.Errorf("--also-tag should replace the configured alsoTag list: %s", log)
	}
}

func TestPublish_IndexRecordsTheMainTagAsItsVersion(t *testing.T) {
	source := t.TempDir()
	writeFiles(t, source, map[string]string{"a.yml": "a"})
	registry := rt.New(t)
	appCtx, _ := newAppContext(t, `
packages:
  - id: files
    type: FS
    url: `+source+`
publications:
  - id: pub
    from: files
    to: oci://`+registry.Host+`/x/pub
    tag: "1.0"
    alsoTag: [latest]
`)
	if err := Publish(appCtx, PublishOptions{}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if err := Publish(appCtx, PublishOptions{Tag: "1.1"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	for tag, want := range map[string]string{"1.0": "1.0", "1.1": "1.1", "latest": "1.1"} {
		if got := publishedImage(t, "oci://"+registry.Host+"/x/pub", tag).Version; got != want {
			t.Errorf("version recorded by the index under %s = %q, want %q", tag, got, want)
		}
	}
}

// skipFixture is a GIT source published with gitTag, and the registry it is
// published to.
type skipFixture struct {
	repo     *gittest.Repo
	registry *rt.Registry
	config   string
}

func newSkipFixture(t *testing.T) skipFixture {
	repo := gittest.NewRepo(t)
	repo.Commit(map[string]string{"a.yml": "a", "sub/b.yml": "b"})
	registry := rt.New(t)
	return skipFixture{repo: repo, registry: registry, config: `
packages:
  - id: configs
    type: GIT
    url: ` + repo.URL + `
publications:
  - id: pub
    from: configs
    to: oci://` + registry.Host + `/x/pub
    tag: "1.0"
    alsoTag: [latest]
    gitTag: true
`}
}

// publishTraffic publishes and reports whether anything was put into the
// registry.
func (f skipFixture) publishTraffic(t *testing.T, appCtx *app.AppContext, opts PublishOptions) (pushed bool) {
	t.Helper()
	before := f.registry.ManifestUploads() + f.registry.BlobUploads()
	if err := Publish(appCtx, opts); err != nil {
		t.Fatalf("Publish %+v: %v", opts, err)
	}
	return f.registry.ManifestUploads()+f.registry.BlobUploads() != before
}

func TestPublish_SkipUnchangedPushesNothingForTheSameContent(t *testing.T) {
	f := newSkipFixture(t)
	appCtx, log := newAppContext(t, f.config)
	f.publishTraffic(t, appCtx, PublishOptions{})
	latest, _ := f.registry.Resolve("x/pub", "latest")

	if f.publishTraffic(t, appCtx, PublishOptions{Tag: "1.1", AlsoTags: []string{"latest", "next"}, SkipUnchanged: true, Since: "latest"}) {
		t.Error("unchanged content was pushed")
	}
	for _, tag := range []string{"1.1", "next"} {
		if _, ok := f.registry.Resolve("x/pub", tag); ok {
			t.Errorf("tag %s was set for unchanged content", tag)
		}
	}
	if d, _ := f.registry.Resolve("x/pub", "latest"); d != latest {
		t.Error("latest moved for unchanged content")
	}
	if _, _, found := f.repo.TagCommit("pub/1.1"); found {
		t.Error("a git tag was set for unchanged content")
	}
	if !strings.Contains(log.String(), "publication unchanged") || !strings.Contains(log.String(), "/x/pub:latest") {
		t.Errorf("the log should say the publication is unchanged and what it was compared with: %s", log)
	}

	// Without --since, the main tag is compared with.
	if f.publishTraffic(t, appCtx, PublishOptions{SkipUnchanged: true}) {
		t.Error("republishing 1.0 unchanged pushed something")
	}
}

func TestPublish_SkipUnchangedPushesChangedContent(t *testing.T) {
	f := newSkipFixture(t)
	appCtx, _ := newAppContext(t, f.config)
	f.publishTraffic(t, appCtx, PublishOptions{})

	f.repo.Commit(map[string]string{"a.yml": "changed"})
	appCtx.Drivers = drivers.NewFactory()
	if !f.publishTraffic(t, appCtx, PublishOptions{Tag: "1.1", SkipUnchanged: true, Since: "latest"}) {
		t.Fatal("changed content was not pushed")
	}
	if _, ok := f.registry.Resolve("x/pub", "1.1"); !ok {
		t.Error("changed content should be tagged 1.1")
	}
	if _, _, found := f.repo.TagCommit("pub/1.1"); !found {
		t.Error("changed content should be git-tagged pub/1.1")
	}
}

func TestPublish_SkipUnchangedTreatsMissingTagOrAnnotationAsChanged(t *testing.T) {
	f := newSkipFixture(t)
	appCtx, _ := newAppContext(t, f.config)
	f.publishTraffic(t, appCtx, PublishOptions{})

	if !f.publishTraffic(t, appCtx, PublishOptions{Tag: "1.1", SkipUnchanged: true, Since: "never-published"}) {
		t.Error("a missing --since tag should count as changed")
	}

	f.registry.AddIndex(t, "x/pub", "unannotated", nil)
	if !f.publishTraffic(t, appCtx, PublishOptions{Tag: "1.2", SkipUnchanged: true, Since: "unannotated"}) {
		t.Error("an image without the content digest annotation should count as changed")
	}
}

func TestPublish_ContentDigestIsStableAcrossAFreshClone(t *testing.T) {
	f := newSkipFixture(t)
	appCtx, _ := newAppContext(t, f.config)
	f.publishTraffic(t, appCtx, PublishOptions{})
	digest := publishedContentDigest(t, "oci://"+f.registry.Host+"/x/pub", "1.0")

	fresh, _ := newAppContext(t, f.config)
	if err := Pull(fresh, "configs"); err != nil {
		t.Fatalf("Pull: %v", err)
	}
	clone, _ := fresh.Settings.GetPackage("configs")
	if clone.ResolvedLocalPath == mustPackage(t, appCtx, "configs").ResolvedLocalPath {
		t.Fatal("the second context should clone anew")
	}
	past := time.Now().Add(-72 * time.Hour)
	for _, file := range []string{"a.yml", "sub/b.yml"} {
		if err := os.Chtimes(filepath.Join(clone.ResolvedLocalPath, filepath.FromSlash(file)), past, past); err != nil {
			t.Fatal(err)
		}
	}

	if f.publishTraffic(t, fresh, PublishOptions{Tag: "1.1", NoSync: true, SkipUnchanged: true, Since: "1.0"}) {
		t.Errorf("a fresh clone of the same commit was taken for changed content (published digest %s)", digest)
	}
}

// Two packages from one repository share one git tag name.
func TestPublish_GitTagOfTwoPackagesFromOneRepository(t *testing.T) {
	repo := gittest.NewRepo(t)
	first := repo.Commit(map[string]string{"config/a.yml": "a", "www/b.html": "b"})
	registry := rt.New(t)
	config := `
packages:
  - id: whole
    type: GIT
    url: ` + repo.URL + `
  - id: www
    type: GIT
    url: ` + repo.URL + `/
    path: www
publications:
  - id: pub
    to: oci://` + registry.Host + `/x/pub
    tag: "1.0"
    gitTag: true
    sources:
      - from: whole
        include: [config/**]
      - from: www
        into: www
`

	t.Run("pulled at the same commit: tagged once", func(t *testing.T) {
		appCtx, _ := newAppContext(t, config)
		if err := Publish(appCtx, PublishOptions{}); err != nil {
			t.Fatalf("Publish: %v", err)
		}
		if commit, _, found := repo.TagCommit("pub/1.0"); !found || commit != first {
			t.Errorf("pub/1.0 points at %s (found %v), want %s", commit, found, first)
		}
	})

	t.Run("pulled at different commits: refused before pushing", func(t *testing.T) {
		appCtx, _ := newAppContext(t, config)
		if err := Pull(appCtx, "whole"); err != nil {
			t.Fatalf("Pull: %v", err)
		}
		repo.Commit(map[string]string{"www/b.html": "changed"})
		appCtx.Drivers = drivers.NewFactory()
		if err := Pull(appCtx, "www"); err != nil {
			t.Fatalf("Pull: %v", err)
		}

		uploads := registry.ManifestUploads() + registry.BlobUploads()
		err := Publish(appCtx, PublishOptions{Tag: "2.0", NoSync: true})
		if err == nil || !strings.Contains(err.Error(), `"whole"`) || !strings.Contains(err.Error(), `"www"`) {
			t.Fatalf("expected an error naming both packages, got %v", err)
		}
		if registry.ManifestUploads()+registry.BlobUploads() != uploads {
			t.Error("the image was pushed although the git tag could not be set")
		}
		if _, _, found := repo.TagCommit("pub/2.0"); found {
			t.Error("pub/2.0 was tagged")
		}
	})
}

func TestPublish_BadTagFlagsFailBeforeAnythingHappens(t *testing.T) {
	source := t.TempDir()
	writeFiles(t, source, map[string]string{"a.yml": "a"})
	registry := rt.New(t)
	appCtx, log := newAppContext(t, `
packages:
  - id: files
    type: FS
    url: `+source+`
publications:
  - id: pub
    from: files
    to: oci://`+registry.Host+`/x/pub
    tag: "1.0"
`)

	for name, opts := range map[string]PublishOptions{
		"empty --also-tag":   {AlsoTags: []string{"latest", "  "}},
		"invalid --also-tag": {AlsoTags: []string{"release candidate"}},
		"invalid --tag":      {Tag: ".hidden"},
	} {
		t.Run(name, func(t *testing.T) {
			err := Publish(appCtx, opts)
			if err == nil {
				t.Fatal("expected the tag to be refused")
			}
			if strings.Contains(log.String(), `"message":"processing remote"`) {
				t.Error("the source was pulled before the tag was checked")
			}
			if registry.ManifestUploads()+registry.BlobUploads() != 0 {
				t.Error("something was pushed before the tag was checked")
			}
		})
	}

	if err := Publish(appCtx, PublishOptions{AlsoTags: []string{" latest "}}); err != nil {
		t.Fatalf("a tag with surrounding spaces should be trimmed: %v", err)
	}
	if _, ok := registry.Resolve("x/pub", "latest"); !ok {
		t.Error("the trimmed --also-tag should tag the image")
	}
}

func TestPublish_SinceRequiresSkipUnchanged(t *testing.T) {
	appCtx, _ := newAppContext(t, `
packages:
  - id: files
    type: FS
    url: /tmp/files
publications:
  - id: pub
    from: files
    to: oci://127.0.0.1:1/x/pub
`)
	err := Publish(appCtx, PublishOptions{Tag: "latest", Since: "latest", NoSync: true})
	if err == nil || !strings.Contains(err.Error(), "--skip-unchanged") {
		t.Errorf("expected --since alone to be refused, got %v", err)
	}
}

func mustPackage(t *testing.T, appCtx *app.AppContext, id string) *app.Package {
	t.Helper()
	p, err := appCtx.Settings.GetPackage(id)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// The release setup: no tag in the config, so every run names one, and
// skipUnchanged against latest configured instead of passed each time.
func TestPublish_ConfiguredSkipUnchangedWithoutTag(t *testing.T) {
	repo := gittest.NewRepo(t)
	repo.Commit(map[string]string{"a.yml": "a"})
	registry := rt.New(t)
	f := skipFixture{repo: repo, registry: registry}
	appCtx, _ := newAppContext(t, `
packages:
  - id: configs
    type: GIT
    url: `+repo.URL+`
publications:
  - id: pub
    from: configs
    to: oci://`+registry.Host+`/x/pub
    alsoTag: [latest]
    skipUnchanged: true
    since: latest
`)

	if err := Publish(appCtx, PublishOptions{}); err == nil || !strings.Contains(err.Error(), "no tag") {
		t.Fatalf("publishing without any tag should be refused, got %v", err)
	}
	if registry.ManifestUploads()+registry.BlobUploads() != 0 {
		t.Fatal("a refused publish pushed something")
	}

	if !f.publishTraffic(t, appCtx, PublishOptions{Tag: "1.0"}) {
		t.Fatal("the first release was not pushed")
	}
	if f.publishTraffic(t, appCtx, PublishOptions{Tag: "1.1"}) {
		t.Error("unchanged content was pushed although skipUnchanged is configured")
	}
	if _, ok := registry.Resolve("x/pub", "1.1"); ok {
		t.Error("tag 1.1 was set for unchanged content")
	}

	repo.Commit(map[string]string{"a.yml": "changed"})
	appCtx.Drivers = drivers.NewFactory()
	if !f.publishTraffic(t, appCtx, PublishOptions{Tag: "1.1", Since: "1.0"}) {
		t.Error("changed content was not pushed; --since should work with a configured skipUnchanged")
	}
}
