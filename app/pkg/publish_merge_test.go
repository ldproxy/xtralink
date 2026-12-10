package pkg

import (
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/ldproxy/xtralink/lib/drivers/gittest"
	rt "github.com/ldproxy/xtralink/lib/drivers/registrytest"
)

// The fixtures of hgdo's merge-nav-wfs task, as `oras pull` + untar,
// `crane export` and a git checkout leave them.
var (
	navWfsBase = map[string]string{
		"opt/xtraserver/projects/AAA-Suite/config/a.yml":          "base a",
		"opt/xtraserver/projects/AAA-Suite/config/shared.yml":     "base shared",
		"opt/xtraserver/projects/AAA-Suite/www/index.html":        "base index",
		"opt/xtraserver/projects/AAA-Suite/www/schema/base.xsd":   "base schema",
		"opt/xtraserver/projects/AAA-Suite/www/schema/config.xsd": "base, replaced by the config repo",
		"opt/xtraserver/projects/AAA-Suite/other/ignored.txt":     "not merged",
		"opt/xtraserver/projects/README":                          "not merged",
	}
	sharedSchema = map[string]string{
		"opt/xtraserver/share/schema/gml.xsd":        "shared gml",
		"opt/xtraserver/share/schema/base.xsd":       "shared, replaces the base",
		"opt/xtraserver/share/schema/sub/nested.xsd": "shared nested",
		"opt/xtraserver/share/other/ignored.txt":     "not merged",
	}
	// What `crane export ... | tar -xf - opt/xtraserver/share/proj` leaves:
	// the image's layers flattened, old.grid deleted by a whiteout.
	exportedProj = map[string]string{
		"opt/xtraserver/share/proj/proj.db": "proj db",
		"opt/xtraserver/share/proj/epsg":    "epsg, upper layer",
	}
	navWfsConfig = map[string]string{
		"config/a.yml":             "config a",
		"custom-config/c.yml":      "custom c",
		"proj/custom.grid":         "custom grid",
		"www/schema/config.xsd":    "config schema",
		"www/schema/own/extra.xsd": "config extra",
		"www/other.html":           "not merged",
		"README.md":                "not merged",
	}
)

const mergeNavWfs = `
cp -r xs-nav-wfs-base/opt/xtraserver/projects/AAA-Suite/config    xs-nav-wfs/
cp -r xs-nav-wfs-base/opt/xtraserver/projects/AAA-Suite/www       xs-nav-wfs/
cp -r xs-base/opt/xtraserver/share/schema                         xs-nav-wfs/www/
cp -r xs-proj/opt/xtraserver/share/proj                           xs-nav-wfs/
cp -r xs-nav-wfs-config/config                                    xs-nav-wfs/
cp -r xs-nav-wfs-config/custom-config                             xs-nav-wfs/
cp -r xs-nav-wfs-config/proj                                      xs-nav-wfs/
cp -r xs-nav-wfs-config/www/schema                                xs-nav-wfs/www/
`

func tarEntries(files map[string]string) []rt.TarEntry {
	var entries []rt.TarEntry
	for _, name := range slices.Sorted(maps.Keys(files)) {
		entries = append(entries, rt.File(name, files[name]))
	}
	return entries
}

// readTree maps every file below root to its content.
func readTree(t *testing.T, root string) map[string]string {
	t.Helper()
	tree := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		tree[filepath.ToSlash(rel)] = string(content)
		return nil
	})
	if err != nil {
		t.Fatalf("read %s: %v", root, err)
	}
	return tree
}

// runReferenceMerge runs the cp sequence being replaced on the fixtures.
func runReferenceMerge(t *testing.T) map[string]string {
	t.Helper()
	work := t.TempDir()
	writeFiles(t, filepath.Join(work, "xs-nav-wfs-base"), navWfsBase)
	writeFiles(t, filepath.Join(work, "xs-base"), sharedSchema)
	writeFiles(t, filepath.Join(work, "xs-proj"), exportedProj)
	writeFiles(t, filepath.Join(work, "xs-nav-wfs-config"), navWfsConfig)
	if err := os.Mkdir(filepath.Join(work, "xs-nav-wfs"), 0o755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("sh", "-e", "-c", mergeNavWfs)
	cmd.Dir = work
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("reference merge: %v\n%s", err, out)
	}
	return readTree(t, filepath.Join(work, "xs-nav-wfs"))
}

func TestPublish_MergeNavWfsEqualsTheCopySequence(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the reference merge is a POSIX shell script")
	}
	want := runReferenceMerge(t)

	registry := rt.New(t)
	registry.AddImage(t, "aaa-suite-cloud/aaa-suite-alkis-vereinf", "latest", nil, rt.Layer{
		MediaType:   "application/vnd.oci.image.layer.v1.tar",
		Annotations: map[string]string{ocispec.AnnotationTitle: "aaa-suite-alkis-vereinf.tar.gz"},
		Content:     rt.TarGz(t, tarEntries(navWfsBase)...),
	})
	registry.AddImage(t, "xtraserver-cloud/xtraserver-shared-schema", "latest", nil, rt.Layer{
		MediaType:   "application/vnd.oci.image.layer.v1.tar",
		Annotations: map[string]string{ocispec.AnnotationTitle: "schema.tar.gz"},
		Content:     rt.TarGz(t, tarEntries(sharedSchema)...),
	})
	xtraserver := registry.AddImage(t, "xtraserver-cloud/xtraserver", "", &ocispec.Platform{OS: "linux", Architecture: "amd64"},
		rt.Layer{MediaType: ocispec.MediaTypeImageLayerGzip, Content: rt.TarGz(t,
			rt.File("usr/bin/xtraserver", "binary"),
			rt.File("opt/xtraserver/share/proj/proj.db", "proj db"),
			rt.File("opt/xtraserver/share/proj/old.grid", "deleted above"),
			rt.File("opt/xtraserver/share/proj/epsg", "epsg, lower layer"),
		)},
		rt.Layer{MediaType: ocispec.MediaTypeImageLayerGzip, Content: rt.TarGz(t,
			rt.File("opt/xtraserver/share/proj/.wh.old.grid", ""),
			rt.File("opt/xtraserver/share/proj/epsg", "epsg, upper layer"),
		)},
	)
	registry.AddIndex(t, "xtraserver-cloud/xtraserver", "latest", nil, xtraserver)

	config := gittest.NewRepo(t)
	config.Commit(navWfsConfig)

	appCtx, _ := newAppContext(t, `
packages:
  - id: xs-nav-wfs-base
    type: OCI
    format: artifact
    url: oci://`+registry.Host+`/aaa-suite-cloud/aaa-suite-alkis-vereinf
    tag: latest
  - id: xs-base
    type: OCI
    format: artifact
    url: oci://`+registry.Host+`/xtraserver-cloud/xtraserver-shared-schema
    tag: latest
  - id: xs-proj
    type: OCI
    format: image
    url: oci://`+registry.Host+`/xtraserver-cloud/xtraserver
    tag: latest
    path: opt/xtraserver/share/proj
  - id: xs-nav-wfs-config
    type: GIT
    url: `+config.URL+`
  - id: published
    type: OCI
    url: oci://`+registry.Host+`/hgdo/config/xs-nav-wfs
    tag: next
publications:
  - id: xs-nav-wfs
    to: oci://`+registry.Host+`/hgdo/config/xs-nav-wfs
    tag: next
    alsoTag: [latest]
    sources:
      - from: xs-nav-wfs-base
        path: opt/xtraserver/projects/AAA-Suite
        include: [config/**, www/**]
      - from: xs-base
        path: opt/xtraserver/share
        include: [schema/**]
        into: www
      - from: xs-proj
        into: proj
      - from: xs-nav-wfs-config
        include: [config/**, custom-config/**, proj/**, www/schema/**]
`)

	if err := Publish(appCtx, PublishOptions{}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if err := Pull(appCtx, "published"); err != nil {
		t.Fatalf("Pull: %v", err)
	}

	got := readTree(t, mustPackage(t, appCtx, "published").ResolvedLocalPath)
	if !maps.Equal(got, want) {
		for _, name := range slices.Sorted(maps.Keys(want)) {
			if got[name] != want[name] {
				t.Errorf("%s: published %q, cp gives %q", name, got[name], want[name])
			}
		}
		for _, name := range slices.Sorted(maps.Keys(got)) {
			if _, ok := want[name]; !ok {
				t.Errorf("%s: published, but not in what cp gives", name)
			}
		}
	}
}
