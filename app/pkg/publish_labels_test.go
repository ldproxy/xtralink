package pkg

import (
	"maps"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/ldproxy/xtralink/lib/drivers/gittest"
)

func TestImageLabels_GlobalAndPerPublicationWithTheOneGitRevision(t *testing.T) {
	repo := gittest.NewRepo(t)
	commit := repo.Commit(map[string]string{"a.yml": "a"})
	files := t.TempDir()
	writeFiles(t, files, map[string]string{"b.yml": "b"})
	appCtx, _ := newAppContext(t, `  publish:
    vendor: Example GmbH
    licenses: LicenseRef-Proprietary
packages:
  - id: configs
    type: GIT
    url: `+repo.URL+`
  - id: files
    type: FS
    url: `+files+`
publications:
  - id: bplan
    sources:
      - from: configs
      - from: files
    to: oci://localhost/bplan
`)
	if err := Pull(appCtx, "configs"); err != nil {
		t.Fatalf("Pull: %v", err)
	}
	p, _ := appCtx.Settings.GetPublication("bplan")

	want := map[string]string{
		ocispec.AnnotationTitle:    "bplan",
		ocispec.AnnotationVendor:   "Example GmbH",
		ocispec.AnnotationLicenses: "LicenseRef-Proprietary",
		ocispec.AnnotationRevision: commit.String(),
	}
	if got := imageLabels(appCtx, *p); !maps.Equal(got, want) {
		t.Errorf("labels = %v, want %v", got, want)
	}
}

func TestImageLabels_NoRevisionFromTwoRepositories(t *testing.T) {
	first, second := gittest.NewRepo(t), gittest.NewRepo(t)
	first.Commit(map[string]string{"a.yml": "a"})
	second.Commit(map[string]string{"b.yml": "b"})
	appCtx, _ := newAppContext(t, `
packages:
  - id: first
    type: GIT
    url: `+first.URL+`
  - id: second
    type: GIT
    url: `+second.URL+`
publications:
  - id: bplan
    title: Bebauungspläne
    description: Konfiguration der Bebauungspläne
    sources:
      - from: first
      - from: second
    to: oci://localhost/bplan
`)
	for _, id := range []string{"first", "second"} {
		if err := Pull(appCtx, id); err != nil {
			t.Fatalf("Pull: %v", err)
		}
	}
	p, _ := appCtx.Settings.GetPublication("bplan")

	want := map[string]string{
		ocispec.AnnotationTitle:       "Bebauungspläne",
		ocispec.AnnotationDescription: "Konfiguration der Bebauungspläne",
	}
	if got := imageLabels(appCtx, *p); !maps.Equal(got, want) {
		t.Errorf("labels = %v, want %v", got, want)
	}
}
