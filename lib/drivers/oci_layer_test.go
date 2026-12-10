package drivers

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func symlink(t *testing.T, target, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

func TestLayer_KeepsSymlinksAsSymlinks(t *testing.T) {
	source := t.TempDir()
	writeTree(t, source, map[string]string{"a.yml": "a", "sub/b.yml": "b"})
	symlink(t, "a.yml", filepath.Join(source, "link.yml"))
	symlink(t, "../a.yml", filepath.Join(source, "sub", "up.yml"))
	symlink(t, "sub", filepath.Join(source, "alias"))

	layer, err := BuildLayer([]ContentSource{{Name: "test", Mirror: source}})
	if err != nil {
		t.Fatalf("BuildLayer: %v", err)
	}
	defer layer.Remove()

	unpacked := t.TempDir()
	if err := extractTarGzip(layer.path, unpacked); err != nil {
		t.Fatalf("extractTarGzip: %v", err)
	}
	for link, want := range map[string]string{"link.yml": "a.yml", "sub/up.yml": "../a.yml", "alias": "sub"} {
		got, err := os.Readlink(filepath.Join(unpacked, filepath.FromSlash(link)))
		if err != nil || got != want {
			t.Errorf("%s -> %q (%v), want a symlink to %q", link, got, err, want)
		}
	}
}

func TestLayer_RefusesSymlinksLeavingTheContent(t *testing.T) {
	for _, target := range []string{"../outside", "sub/../../outside", "/etc/passwd"} {
		source := t.TempDir()
		symlink(t, target, filepath.Join(source, "bad"))
		if layer, err := BuildLayer([]ContentSource{{Name: "test", Mirror: source}}); err == nil {
			layer.Remove()
			t.Errorf("symlink to %q: expected BuildLayer to refuse it", target)
		}
	}
}

func TestExtractTarGzip_RefusesSymlinksLeavingTheDestination(t *testing.T) {
	archive := filepath.Join(t.TempDir(), "layer.tar.gz")
	out, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(out)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "dir/evil", Typeflag: tar.TypeSymlink, Linkname: "../../outside"}); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	gz.Close()
	out.Close()

	err = extractTarGzip(archive, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "outside") {
		t.Errorf("expected an escaping symlink to be refused, got %v", err)
	}
}
