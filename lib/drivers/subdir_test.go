package drivers

import (
	"path/filepath"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	rt "github.com/ldproxy/xtralink/lib/drivers/registrytest"
)

func TestBuildLayer_PathThroughASymlinkPublishesTheDirectorysFiles(t *testing.T) {
	mirror := t.TempDir()
	writeTree(t, mirror, map[string]string{"real/a.yml": "a", "real/sub/b.yml": "b"})
	symlink(t, "real", filepath.Join(mirror, "alias"))

	unpacked := buildAndUnpack(t, ContentSource{Name: "linked", Mirror: mirror, Path: "alias"})
	assertFiles(t, unpacked, "a.yml", "sub/b.yml")
}

func TestBuildLayer_PathThroughASymlinkLeavingTheMirrorIsError(t *testing.T) {
	mirror, outside := t.TempDir(), t.TempDir()
	writeTree(t, outside, map[string]string{"secret.txt": "not to be published"})
	symlink(t, outside, filepath.Join(mirror, "escape"))
	symlink(t, "../"+filepath.Base(outside), filepath.Join(mirror, "relative-escape"))

	for _, path := range []string{"escape", "relative-escape", "escape/."} {
		layer, err := BuildLayer([]ContentSource{{Name: "escaping", Mirror: mirror, Path: path}})
		if err == nil {
			layer.Remove()
			t.Errorf("path %s: expected the symlink leaving the mirror to be refused", path)
		}
	}
}

func TestOCISync_PathThroughASymlinkMirrorsTheDirectorysFiles(t *testing.T) {
	registry := rt.New(t)
	registry.AddImage(t, "x/image", "1", nil, rt.Layer{MediaType: ocispec.MediaTypeImageLayer, Content: rt.Tar(t,
		rt.File("opt/share/proj/proj.db", "db"),
		rt.TarEntry{Name: "opt/proj", Link: "share/proj"},
	)})

	mirror := filepath.Join(t.TempDir(), "mirror")
	err := newTestOCIDriver().Sync(Remote{
		URL:               "oci://" + registry.Host + "/x/image",
		Tag:               "1",
		Format:            OCIFormatImage,
		Path:              "opt/proj",
		ResolvedLocalPath: mirror,
	})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	assertFiles(t, mirror, "proj.db")
}
