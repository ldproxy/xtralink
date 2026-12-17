package drivers

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/rs/zerolog"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/content/memory"
	"oras.land/oras-go/v2/registry/remote/auth"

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

	layer, err := BuildLayer([]ContentSource{{Name: "test", Mirror: source, Filter: filter}})
	if err != nil {
		t.Fatalf("BuildLayer: %v", err)
	}
	defer layer.Remove()

	store := memory.New()
	driver := NewOCIDriver(zerolog.Nop())
	indexDesc, err := driver.pushArtifact(ctx, store, PushRequest{Content: layer, Tag: "1.0.0"})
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
	if version := index.Annotations[ocispec.AnnotationVersion]; version != "1.0.0" {
		t.Errorf("index version annotation = %q, want the tag 1.0.0", version)
	}
	if index.Annotations[ContentDigestAnnotation] != layer.ContentDigest.String() {
		t.Errorf("index content digest annotation = %q, want %s", index.Annotations[ContentDigestAnnotation], layer.ContentDigest)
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

func TestPushArtifact_LabelsGoIntoConfigsAndIndexCreatedOnlyOntoIndex(t *testing.T) {
	ctx := context.Background()
	source := t.TempDir()
	writeTree(t, source, map[string]string{"a.yml": "a"})
	layer, err := BuildLayer([]ContentSource{{Name: "test", Mirror: source}})
	if err != nil {
		t.Fatalf("BuildLayer: %v", err)
	}
	defer layer.Remove()

	labels := map[string]string{
		ocispec.AnnotationTitle:  "Bebauungspläne",
		ocispec.AnnotationVendor: "Example GmbH",
	}
	created := time.Date(2026, 12, 17, 9, 30, 0, 0, time.FixedZone("CET", 3600))
	store := memory.New()
	driver := NewOCIDriver(zerolog.Nop())
	indexDesc, err := driver.pushArtifact(ctx, store, PushRequest{Content: layer, Tag: "1.0.0", Labels: labels, Created: created})
	if err != nil {
		t.Fatalf("pushArtifact: %v", err)
	}

	var index ocispec.Index
	fetchJSON(t, store, *indexDesc, &index)
	for key, want := range labels {
		if got := index.Annotations[key]; got != want {
			t.Errorf("index annotation %s = %q, want %q", key, got, want)
		}
	}
	if got := index.Annotations[ocispec.AnnotationCreated]; got != "2026-12-17T08:30:00Z" {
		t.Errorf("index created = %q, want the push time in UTC", got)
	}
	if index.Annotations[ocispec.AnnotationVersion] != "1.0.0" || index.Annotations[ContentDigestAnnotation] == "" {
		t.Errorf("labels must not replace version and content digest: %v", index.Annotations)
	}

	for _, desc := range index.Manifests {
		var manifest ocispec.Manifest
		fetchJSON(t, store, desc, &manifest)
		var config ocispec.Image
		fetchJSON(t, store, manifest.Config, &config)
		if !maps.Equal(config.Config.Labels, labels) {
			t.Errorf("config labels = %v, want %v", config.Config.Labels, labels)
		}
	}
}

func TestOCISync_PullsWhatPushPublished(t *testing.T) {
	for name, start := range map[string]func(*testing.T) string{
		"plain HTTP":                     registrytest.Start,
		"HTTPS, self-signed on loopback": registrytest.StartTLS,
	} {
		t.Run(name, func(t *testing.T) { roundTrip(t, start(t)) })
	}
}

func TestOCIPublished_ReadsContentDigestAndVersionInOneRequest(t *testing.T) {
	registry := registrytest.New(t)
	registry.AddIndex(t, "x/pub", "latest", map[string]string{
		ContentDigestAnnotation:   "sha256:abc",
		ocispec.AnnotationVersion: "2026.12.100",
	})
	target := Remote{URL: "oci://" + registry.Host + "/x/pub"}

	published, err := NewOCIDriver(zerolog.Nop()).Published(target, "latest")
	if err != nil {
		t.Fatalf("Published: %v", err)
	}
	if published.ContentDigest != "sha256:abc" || published.Version != "2026.12.100" {
		t.Errorf("Published = %+v", published)
	}
	if requests := registry.ManifestRequests(); requests != 1 {
		t.Errorf("%d manifest requests, want 1", requests)
	}

	if missing, err := NewOCIDriver(zerolog.Nop()).Published(target, "never"); err != nil || missing != (PublishedImage{}) {
		t.Errorf("Published of a missing tag = %+v, %v; want nothing", missing, err)
	}
}

func TestOCITagDigest(t *testing.T) {
	registry := registrytest.New(t)
	index := registry.AddIndex(t, "x/pub", "1.0", nil)
	target := Remote{URL: "oci://" + registry.Host + "/x/pub"}
	driver := NewOCIDriver(zerolog.Nop())

	for tag, want := range map[string]digest.Digest{"1.0": index.Digest, "2.0": ""} {
		if got, err := driver.TagDigest(target, tag); err != nil || got != want {
			t.Errorf("TagDigest(%s) = %v, %v; want %q", tag, got, err, want)
		}
	}
}

func TestOCITags(t *testing.T) {
	registry := registrytest.New(t)
	index := registry.AddIndex(t, "x/pub", "1.0", nil)
	registry.Tag("x/pub", "latest", index.Digest)
	registry.AddIndex(t, "x/other", "2.0", nil)

	tags, err := NewOCIDriver(zerolog.Nop()).Tags(Remote{URL: "oci://" + registry.Host + "/x/pub"})
	if err != nil || strings.Join(tags, ",") != "1.0,latest" {
		t.Errorf("Tags = %v, %v; want 1.0 and latest", tags, err)
	}
}

func TestOCITags_RepositoryNotCreatedYet(t *testing.T) {
	registry := registrytest.New(t)

	tags, err := NewOCIDriver(zerolog.Nop()).Tags(Remote{URL: "oci://" + registry.Host + "/x/new"})
	if err != nil || len(tags) != 0 {
		t.Errorf("Tags = %v, %v; want none and no error", tags, err)
	}
}

func TestSpeaksHTTPS(t *testing.T) {
	if !speaksHTTPS(loopbackTransport(), registrytest.StartTLS(t)) {
		t.Error("an HTTPS registry should be spoken to over HTTPS")
	}
	if speaksHTTPS(loopbackTransport(), registrytest.Start(t)) {
		t.Error("a plain HTTP registry should fall back to HTTP")
	}
}

func roundTrip(t *testing.T, registry string) {
	source := t.TempDir()
	writeTree(t, source, map[string]string{"a.yml": "a", "sub/b.yml": "b", "c.md": "c", ".git/HEAD": "ref"})
	symlink(t, "a.yml", filepath.Join(source, "link.yml"))
	symlink(t, "sub", filepath.Join(source, "alias"))
	driver := NewOCIDriver(zerolog.Nop())

	url := "oci://" + registry + "/test/roundtrip"
	layer, err := BuildLayer([]ContentSource{{Name: "test", Mirror: source, Filter: Filter{Exclude: []string{"*.md"}}}})
	if err != nil {
		t.Fatalf("BuildLayer: %v", err)
	}
	defer layer.Remove()
	if _, err := driver.Push(PushRequest{Content: layer, Target: Remote{URL: url}, Tag: "1.0.0"}); err != nil {
		t.Fatalf("Push: %v", err)
	}

	mirror := filepath.Join(t.TempDir(), "mirror")
	if err := driver.Sync(Remote{URL: url, Tag: "1.0.0", ResolvedLocalPath: mirror}); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	assertFiles(t, mirror, "a.yml", "sub/b.yml", "link.yml", "alias")
	for link, want := range map[string]string{"link.yml": "a.yml", "alias": "sub"} {
		if got, err := os.Readlink(filepath.Join(mirror, link)); err != nil || got != want {
			t.Errorf("mirror %s -> %q (%v), want a symlink to %q", link, got, err, want)
		}
	}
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

	cases := []struct {
		name, registry, user, password string
		want                           auth.Credential
	}{
		{"explicit credentials win", "registry.example.com", "u", "p", auth.Credential{Username: "u", Password: "p"}},
		{"falls back to the docker config", "registry.example.com", "", "", auth.Credential{Username: "docker-user", Password: "docker-pass"}},
		{"anonymous for an unknown registry", "other.example.com", "", "", auth.EmptyCredential},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := registryCredential(c.registry, c.user, c.password)(ctx, c.registry)
			if err != nil || got != c.want {
				t.Errorf("got %+v (%v), want %+v", got, err, c.want)
			}
		})
	}
}

// A docker config naming a credential helper that is not installed must
// not stand in the way of pulling public images.
func TestRegistryCredential_MissingCredentialHelperMeansAnonymous(t *testing.T) {
	dockerConfig := t.TempDir()
	writeTree(t, dockerConfig, map[string]string{"config.json": `{"credsStore":"xtralink-test-no-such-helper"}`})
	t.Setenv("DOCKER_CONFIG", dockerConfig)

	got, err := registryCredential("registry.example.com", "", "")(context.Background(), "registry.example.com")
	if err != nil || got != auth.EmptyCredential {
		t.Errorf("got %+v (%v), want anonymous access", got, err)
	}
}
