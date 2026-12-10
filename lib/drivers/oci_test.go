package drivers

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/rs/zerolog"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/content/memory"

	"github.com/ldproxy/xtralink/lib/drivers/registrytest"
)

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	}
}

func listTree(t *testing.T, root string) []string {
	t.Helper()
	m, err := ScanManifest(root)
	if err != nil {
		t.Fatalf("ScanManifest(%s): %v", root, err)
	}
	var files []string
	for rel := range m {
		files = append(files, rel)
	}
	sort.Strings(files)
	return files
}

func assertFiles(t *testing.T, root string, want ...string) {
	t.Helper()
	got := listTree(t, root)
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("files in %s = %v, want %v", root, got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("files in %s = %v, want %v", root, got, want)
		}
	}
}

func fetchJSON(t *testing.T, store *memory.Store, desc ocispec.Descriptor, v any) {
	t.Helper()
	raw, err := content.FetchAll(context.Background(), store, desc)
	if err != nil {
		t.Fatalf("fetch %s: %v", desc.Digest, err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("decode %s: %v", desc.Digest, err)
	}
}

func TestPushArtifact_IndexOverTwoArchesSharingOneFilteredLayer(t *testing.T) {
	ctx := context.Background()
	source := t.TempDir()
	writeTree(t, source, map[string]string{
		"bplan/a.yml":   "a",
		"bplan/a.md":    "doc",
		"other/b.yml":   "b",
		".git/HEAD":     "ref",
		"bplan/.git/x":  "nested",
		"shared/c.yml":  "c",
		".xtralink/m":   "state",
		"drafts/d.yml":  "d",
		"bplan/sub/e.y": "e",
	})
	filter := Filter{Include: []string{"bplan/**", "shared/**"}, Exclude: []string{"**/*.md"}}

	layer, err := buildLayer(source, filter)
	if err != nil {
		t.Fatalf("buildLayer: %v", err)
	}
	defer layer.remove()

	store := memory.New()
	driver := NewOCIDriver(zerolog.Nop())
	indexDesc, err := driver.pushArtifact(ctx, store, layer, "1.0.0")
	if err != nil {
		t.Fatalf("pushArtifact: %v", err)
	}

	tagged, err := store.Resolve(ctx, "1.0.0")
	if err != nil || tagged.Digest != indexDesc.Digest {
		t.Fatalf("tag 1.0.0 resolves to %v (%v), want the index %s", tagged.Digest, err, indexDesc.Digest)
	}

	var index ocispec.Index
	fetchJSON(t, store, *indexDesc, &index)
	if index.ArtifactType != xtrapkgMediaType || len(index.Manifests) != 2 {
		t.Fatalf("unexpected index: %+v", index)
	}

	for i, arch := range []string{"amd64", "arm64"} {
		desc := index.Manifests[i]
		if desc.Platform == nil || desc.Platform.Architecture != arch {
			t.Fatalf("manifest %d platform = %+v, want %s", i, desc.Platform, arch)
		}
		var manifest ocispec.Manifest
		fetchJSON(t, store, desc, &manifest)
		if manifest.ArtifactType != xtrapkgMediaType || len(manifest.Layers) != 1 {
			t.Fatalf("unexpected manifest: %+v", manifest)
		}
		got := manifest.Layers[0]
		if got.Digest != layer.descriptor.Digest || got.MediaType != ocispec.MediaTypeImageLayerGzip {
			t.Fatalf("layer = %+v, want the shared gzip layer %s", got, layer.descriptor.Digest)
		}
		if got.Annotations[ocispec.AnnotationTitle] != "." {
			t.Errorf("layer title = %q, want %q", got.Annotations[ocispec.AnnotationTitle], ".")
		}
	}

	unpacked := t.TempDir()
	if err := extractTarGzip(layer.path, unpacked); err != nil {
		t.Fatalf("extractTarGzip: %v", err)
	}
	assertFiles(t, unpacked, "bplan/a.yml", "bplan/sub/e.y", "shared/c.yml")
}

func TestOCISync_PullsWhatPushPublished(t *testing.T) {
	registry := registrytest.Start(t)
	source := t.TempDir()
	writeTree(t, source, map[string]string{"a.yml": "a", "sub/b.yml": "b", "c.md": "c", ".git/HEAD": "ref"})
	driver := NewOCIDriver(zerolog.Nop())

	url := "oci://" + registry + "/test/roundtrip"
	if _, err := driver.Push(PushRequest{
		Source:    Remote{ResolvedLocalPath: source},
		Target:    Remote{URL: url},
		TargetTag: "1.0.0",
		Filter:    Filter{Exclude: []string{"*.md"}},
	}); err != nil {
		t.Fatalf("Push: %v", err)
	}

	mirror := filepath.Join(t.TempDir(), "mirror")
	if err := driver.Sync(Remote{URL: url, Tag: "1.0.0", ResolvedLocalPath: mirror}); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	assertFiles(t, mirror, "a.yml", "sub/b.yml")
}

// Images published before Push built tar layers carry a zip as a plain
// manifest; pulling them must keep working.
func TestOCISync_StillPullsZipImages(t *testing.T) {
	ctx := context.Background()
	registry := registrytest.Start(t)
	repo, err := remoteRepository(registry+"/test/zip", "", "")
	if err != nil {
		t.Fatalf("remoteRepository: %v", err)
	}

	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	w, _ := zw.Create("dir/a.txt")
	_, _ = w.Write([]byte("a"))
	if err := zw.Close(); err != nil {
		t.Fatalf("zip: %v", err)
	}
	layer := ocispec.Descriptor{MediaType: "archive/zip", Digest: digest.FromBytes(archive.Bytes()), Size: int64(archive.Len())}
	config := []byte("{}")
	configDesc := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageConfig, Digest: digest.FromBytes(config), Size: int64(len(config))}
	manifest, _ := json.Marshal(ocispec.Manifest{
		Versioned:    specs.Versioned{SchemaVersion: 2},
		MediaType:    ocispec.MediaTypeImageManifest,
		ArtifactType: xtrapkgMediaType,
		Config:       configDesc,
		Layers:       []ocispec.Descriptor{layer},
	})
	manifestDesc := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromBytes(manifest), Size: int64(len(manifest))}

	for _, part := range []struct {
		desc ocispec.Descriptor
		body []byte
	}{{layer, archive.Bytes()}, {configDesc, config}, {manifestDesc, manifest}} {
		if err := repo.Push(ctx, part.desc, bytes.NewReader(part.body)); err != nil {
			t.Fatalf("push %s: %v", part.desc.MediaType, err)
		}
	}
	if err := repo.Tag(ctx, manifestDesc, "old"); err != nil {
		t.Fatalf("tag: %v", err)
	}

	mirror := filepath.Join(t.TempDir(), "mirror")
	driver := NewOCIDriver(zerolog.Nop())
	if err := driver.Sync(Remote{URL: "oci://" + registry + "/test/zip", Tag: "old", ResolvedLocalPath: mirror}); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	assertFiles(t, mirror, "dir/a.txt")
}

func TestRegistryCredential(t *testing.T) {
	dockerConfig := t.TempDir()
	auths := `{"auths":{"registry.example.com":{"auth":"` + base64.StdEncoding.EncodeToString([]byte("docker-user:docker-pass")) + `"}}}`
	writeTree(t, dockerConfig, map[string]string{"config.json": auths})
	t.Setenv("DOCKER_CONFIG", dockerConfig)
	ctx := context.Background()

	t.Run("explicit credentials win", func(t *testing.T) {
		credential, err := registryCredential("registry.example.com", "u", "p")
		if err != nil {
			t.Fatal(err)
		}
		got, _ := credential(ctx, "registry.example.com")
		if got.Username != "u" || got.Password != "p" {
			t.Errorf("got %+v, want the explicit u/p", got)
		}
	})

	t.Run("falls back to the docker config", func(t *testing.T) {
		credential, err := registryCredential("registry.example.com", "", "")
		if err != nil {
			t.Fatal(err)
		}
		got, _ := credential(ctx, "registry.example.com")
		if got.Username != "docker-user" || got.Password != "docker-pass" {
			t.Errorf("got %+v, want the docker config's credentials", got)
		}
	})

	t.Run("anonymous for an unknown registry", func(t *testing.T) {
		credential, err := registryCredential("other.example.com", "", "")
		if err != nil {
			t.Fatal(err)
		}
		got, _ := credential(ctx, "other.example.com")
		if got.Username != "" || got.Password != "" {
			t.Errorf("got %+v, want no credentials", got)
		}
	})
}
