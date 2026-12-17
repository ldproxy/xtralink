package drivers

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/ldproxy/xtralink/lib/drivers/gittest"
	"github.com/ldproxy/xtralink/lib/drivers/registrytest"
)

func revision(t *testing.T, remote Remote) string {
	t.Helper()
	got, err := NewFactory().Revision(remote)
	if err != nil {
		t.Fatalf("Revision: %v", err)
	}
	return got
}

func TestRevision_GitIsTheCommitTheBranchPointsTo(t *testing.T) {
	repo := gittest.NewRepo(t)
	remote := Remote{Type: "GIT", URL: repo.URL}

	first := repo.Commit(map[string]string{"a.yml": "a"})
	if got := revision(t, remote); got != first.String() {
		t.Errorf("revision = %s, want %s", got, first)
	}
	second := repo.Commit(map[string]string{"a.yml": "b"})
	if got := revision(t, remote); got != second.String() {
		t.Errorf("revision after a commit = %s, want %s", got, second)
	}
}

func TestRevision_FSChangesWithTheSourceFiles(t *testing.T) {
	source := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(source, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	remote := Remote{Type: "FS", URL: source}

	write("a.yml", "a")
	first := revision(t, remote)
	if again := revision(t, remote); again != first {
		t.Errorf("revision of unchanged source = %s, then %s", first, again)
	}

	write("b.yml", "b")
	added := revision(t, remote)
	if added == first {
		t.Error("revision did not change when a file was added")
	}

	// A different size, so the change shows even within one mtime tick.
	write("a.yml", "longer")
	if modified := revision(t, remote); modified == added {
		t.Error("revision did not change when a file was modified")
	}
}

func TestRevision_OCIIsTheDigestSyncComparesItsCacheWith(t *testing.T) {
	registry := registrytest.New(t)
	layer := func(content string) registrytest.Layer {
		return registrytest.Layer{MediaType: ocispec.MediaTypeImageLayerGzip, Content: []byte(content)}
	}

	registry.AddImage(t, "x/pkg", "1.0", nil, layer("first"))
	xtrapkg := Remote{Type: "OCI", URL: "oci://" + registry.Host + "/x/pkg:1.0"}
	if got, want := revision(t, xtrapkg), digest.FromString("first").String(); got != want {
		t.Errorf("xtrapkg revision = %s, want the first layer's digest %s", got, want)
	}

	manifest := registry.AddImage(t, "x/pkg", "1.0", nil, layer("second"))
	artifact := xtrapkg
	artifact.Format = OCIFormatArtifact
	if got := revision(t, artifact); got != manifest.Digest.String() {
		t.Errorf("artifact revision = %s, want the manifest digest %s", got, manifest.Digest)
	}
}

func TestPulledRevision_IsWhatWasRecorded(t *testing.T) {
	remote := Remote{ID: "pkg", ManifestPath: filepath.Join(t.TempDir(), "manifests", "pkg.json")}

	if got, err := PulledRevision(remote); err != nil || got != "" {
		t.Fatalf("PulledRevision before any pull = %q, %v; want nothing", got, err)
	}
	if err := RecordRevision(remote, "abc"); err != nil {
		t.Fatal(err)
	}
	if got, err := PulledRevision(remote); err != nil || got != "abc" {
		t.Errorf("PulledRevision = %q, %v; want abc", got, err)
	}
}
