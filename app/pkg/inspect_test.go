package pkg

import (
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/ldproxy/xtralink/lib/drivers"
)

func TestInspect_FetchRespectsPackageFilters(t *testing.T) {
	source := t.TempDir()
	writeFiles(t, source, map[string]string{"a.yml": "a", "b.md": "b"})
	appCtx, _ := newAppContext(t, `
packages:
  - id: files
    type: FS
    url: `+source+`
    exclude: ["*.md"]
`)
	p, _ := appCtx.Settings.GetPackage("files")

	root, cleanup, err := syncPackageToInspectTemp(appCtx, *p)
	if err != nil {
		t.Fatalf("syncPackageToInspectTemp: %v", err)
	}
	defer cleanup()

	manifest, err := drivers.ScanManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rel := range manifest {
		got = append(got, rel)
	}
	sort.Strings(got)
	if strings.Join(got, ",") != "a.yml" {
		t.Errorf("inspected files = %v, want [a.yml]", got)
	}
	if _, err := os.Stat(p.ResolvedManifestPath); !os.IsNotExist(err) {
		t.Errorf("inspect must not record a manifest for the real mirror, stat err = %v", err)
	}
}
