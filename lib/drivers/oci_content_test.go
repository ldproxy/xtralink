package drivers

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Which permission bits a checkout has depends on the umask; only whether
// a file is executable may count.
func TestBuildLayer_PermissionsAreNormalizedLikeGit(t *testing.T) {
	packWithMode := func(mode os.FileMode) (digest string, unpackedMode os.FileMode) {
		mirror := t.TempDir()
		writeTree(t, mirror, map[string]string{"a.sh": "#!/bin/sh"})
		if err := os.Chmod(filepath.Join(mirror, "a.sh"), mode); err != nil {
			t.Fatal(err)
		}
		source := ContentSource{Name: "test", Mirror: mirror}
		info, err := os.Stat(filepath.Join(buildAndUnpack(t, source), "a.sh"))
		if err != nil {
			t.Fatal(err)
		}
		return contentDigest(t, source), info.Mode().Perm()
	}

	for _, group := range []struct {
		modes []os.FileMode
		want  os.FileMode
	}{
		{[]os.FileMode{0o644, 0o664, 0o600, 0o640}, 0o644},
		{[]os.FileMode{0o755, 0o775, 0o700, 0o744}, 0o755},
	} {
		digest, _ := packWithMode(group.modes[0])
		for _, mode := range group.modes {
			got, packed := packWithMode(mode)
			if got != digest {
				t.Errorf("mode %o gives another content digest than %o", mode, group.modes[0])
			}
			if packed != group.want {
				t.Errorf("mode %o is packed as %o, want %o", mode, packed, group.want)
			}
		}
	}
}

func buildAndUnpack(t *testing.T, sources ...ContentSource) string {
	t.Helper()
	layer, err := BuildLayer(sources)
	if err != nil {
		t.Fatalf("BuildLayer: %v", err)
	}
	defer layer.Remove()
	unpacked := t.TempDir()
	if err := extractTarGzip(layer.path, unpacked); err != nil {
		t.Fatalf("extractTarGzip: %v", err)
	}
	return unpacked
}

func contentDigest(t *testing.T, sources ...ContentSource) string {
	t.Helper()
	layer, err := BuildLayer(sources)
	if err != nil {
		t.Fatalf("BuildLayer: %v", err)
	}
	defer layer.Remove()
	return layer.ContentDigest.String()
}

func TestBuildLayer_MergesSourcesInOrderLaterWins(t *testing.T) {
	base, schema, config := t.TempDir(), t.TempDir(), t.TempDir()
	writeTree(t, base, map[string]string{"config/a.yml": "base", "www/x.html": "base", "www/keep.html": "base", ".git/HEAD": "x"})
	writeTree(t, schema, map[string]string{"schema/s.xsd": "schema", "x.html": "schema", "skipped.md": "x"})
	writeTree(t, config, map[string]string{"config/a.yml": "config", ".xtralink/m": "x"})

	unpacked := buildAndUnpack(t,
		ContentSource{Name: "base", Mirror: base},
		ContentSource{Name: "schema", Mirror: schema, Into: "www", Filter: Filter{Exclude: []string{"*.md"}}},
		ContentSource{Name: "config", Mirror: config},
	)

	assertFiles(t, unpacked, "config/a.yml", "www/keep.html", "www/schema/s.xsd", "www/x.html")
	assertFileContent(t, filepath.Join(unpacked, "config", "a.yml"), "config")
	assertFileContent(t, filepath.Join(unpacked, "www", "x.html"), "schema")
}

func TestBuildLayer_FileWhereAnotherSourceHasADirectoryIsError(t *testing.T) {
	file, dir := t.TempDir(), t.TempDir()
	writeTree(t, file, map[string]string{"www": "a file"})
	writeTree(t, dir, map[string]string{"www/index.html": "html"})

	for _, order := range [][]ContentSource{
		{{Name: "file source", Mirror: file}, {Name: "dir source", Mirror: dir}},
		{{Name: "dir source", Mirror: dir}, {Name: "file source", Mirror: file}},
	} {
		layer, err := BuildLayer(order)
		if err == nil {
			layer.Remove()
			t.Fatalf("%s then %s: expected a conflict", order[0].Name, order[1].Name)
		}
		if !strings.Contains(err.Error(), "file source") || !strings.Contains(err.Error(), "dir source") || !strings.Contains(err.Error(), "www") {
			t.Errorf("error %q should name the path and both sources", err)
		}
	}
}

func TestContentDigest_FollowsPathsModesAndContentNotTimestamps(t *testing.T) {
	files := map[string]string{"a.yml": "a", "sub/b.yml": "b"}
	original, copied := t.TempDir(), t.TempDir()
	writeTree(t, original, files)
	writeTree(t, copied, files)
	symlink(t, "a.yml", filepath.Join(original, "link"))
	symlink(t, "a.yml", filepath.Join(copied, "link"))
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(filepath.Join(copied, "a.yml"), old, old); err != nil {
		t.Fatal(err)
	}

	digest := contentDigest(t, ContentSource{Name: "original", Mirror: original})
	if got := contentDigest(t, ContentSource{Name: "copied", Mirror: copied}); got != digest {
		t.Fatalf("the same content with other timestamps has digest %s, want %s", got, digest)
	}

	changes := map[string]func(root string){
		"content": func(root string) { writeTree(t, root, map[string]string{"a.yml": "changed"}) },
		"mode": func(root string) {
			if err := os.Chmod(filepath.Join(root, "a.yml"), 0o755); err != nil {
				t.Fatal(err)
			}
		},
		"symlink target": func(root string) {
			os.Remove(filepath.Join(root, "link"))
			symlink(t, "sub/b.yml", filepath.Join(root, "link"))
		},
		"path": func(root string) {
			if err := os.Rename(filepath.Join(root, "sub"), filepath.Join(root, "moved")); err != nil {
				t.Fatal(err)
			}
		},
		"placement": func(string) {},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			writeTree(t, root, files)
			symlink(t, "a.yml", filepath.Join(root, "link"))
			change(root)
			into := ""
			if name == "placement" {
				into = "elsewhere"
			}
			if got := contentDigest(t, ContentSource{Name: name, Mirror: root, Into: into}); got == digest {
				t.Errorf("changing the %s left the digest unchanged", name)
			}
		})
	}
}

func TestContentDigest_IsTheDigestBuildLayerGives(t *testing.T) {
	mirror := t.TempDir()
	writeTree(t, mirror, map[string]string{"a.yml": "a", "sub/b.yml": "b"})
	sources := []ContentSource{{Name: "test", Mirror: mirror}}

	layer, err := BuildLayer(sources)
	if err != nil {
		t.Fatal(err)
	}
	defer layer.Remove()
	got, err := ContentDigest(sources)
	if err != nil {
		t.Fatal(err)
	}
	if got != layer.ContentDigest {
		t.Errorf("ContentDigest = %s, BuildLayer gives %s", got, layer.ContentDigest)
	}
}
