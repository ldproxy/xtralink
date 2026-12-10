package drivers

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/google/uuid"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/rs/zerolog"
	orasfile "oras.land/oras-go/v2/content/file"

	rt "github.com/ldproxy/xtralink/lib/drivers/registrytest"
)

func titled(title string) map[string]string {
	return map[string]string{ocispec.AnnotationTitle: title}
}

func syncFormat(t *testing.T, registry *rt.Registry, repository, format string) (string, error) {
	t.Helper()
	mirror := filepath.Join(t.TempDir(), "mirror")
	err := NewOCIDriver(zerolog.Nop()).Sync(Remote{
		URL:               "oci://" + registry.Host + "/" + repository,
		Tag:               "1",
		Format:            format,
		ResolvedLocalPath: mirror,
	})
	return mirror, err
}

func assertLink(t *testing.T, path, want string) {
	t.Helper()
	if got, err := os.Readlink(path); err != nil || got != want {
		t.Errorf("%s -> %q (%v), want a symlink to %q", path, got, err, want)
	}
}

func TestOCISync_ArtifactUnpacksTarsAndWritesOtherLayersAsFiles(t *testing.T) {
	registry := rt.New(t)
	registry.AddImage(t, "x/artifact", "1", nil,
		rt.Layer{
			MediaType:   "application/vnd.oci.image.layer.v1.tar",
			Annotations: titled("base.tar.gz"),
			Content: rt.TarGz(t,
				rt.File("opt/a.txt", "a"),
				rt.TarEntry{Name: "opt/link.txt", Link: "a.txt"}),
		},
		rt.Layer{
			MediaType:   "application/vnd.oci.image.layer.v1.tar",
			Annotations: titled("README.md"),
			Content:     []byte("readme"),
		},
		rt.Layer{
			MediaType: ocispec.MediaTypeImageLayerGzip,
			Annotations: map[string]string{
				ocispec.AnnotationTitle:   "www",
				orasfile.AnnotationUnpack: "true",
			},
			// As oras-go's tarDirectory packs `oras push repo www/`: every
			// entry named with the directory first.
			Content: rt.TarGz(t,
				rt.TarEntry{Name: "www/", Dir: true},
				rt.File("www/index.html", "html"),
				rt.TarEntry{Name: "www/css/", Dir: true},
				rt.File("www/css/site.css", "css"),
				rt.TarEntry{Name: "www/home.html", HardLink: "www/index.html"},
			),
		},
		rt.Layer{
			MediaType: ocispec.MediaTypeImageLayer,
			Content:   rt.Tar(t, rt.File("untitled/b.txt", "b")),
		},
	)

	mirror, err := syncFormat(t, registry, "x/artifact", OCIFormatArtifact)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	assertFiles(t, mirror, "opt/a.txt", "opt/link.txt", "README.md", "www/index.html", "www/home.html", "www/css/site.css", "untitled/b.txt")
	assertFileContent(t, filepath.Join(mirror, "README.md"), "readme")
	assertLink(t, filepath.Join(mirror, "opt", "link.txt"), "a.txt")
}

func TestOCISync_ArtifactLayerWithoutTitleIsError(t *testing.T) {
	registry := rt.New(t)
	registry.AddImage(t, "x/artifact", "1", nil, rt.Layer{MediaType: "application/json", Content: []byte("{}")})

	_, err := syncFormat(t, registry, "x/artifact", OCIFormatArtifact)
	if err == nil || !strings.Contains(err.Error(), "title") {
		t.Errorf("expected an untitled layer to be refused, got %v", err)
	}
}

func TestOCISync_ImageAppliesLayersWithWhiteouts(t *testing.T) {
	registry := rt.New(t)
	lower := rt.Layer{MediaType: ocispec.MediaTypeImageLayerGzip, Content: rt.TarGz(t,
		rt.File("etc/deleted", "x"),
		rt.File("etc/kept", "kept"),
		rt.File("opt/keep/x", "x"),
		rt.File("opt/old/y", "y"),
		rt.File("opt/old/sub/z", "z"),
		rt.File("opt/replaced", "lower"),
	)}
	upper := rt.Layer{MediaType: ocispec.MediaTypeImageLayer, Content: rt.Tar(t,
		rt.File("opt/old/new", "new"), // before the opaque marker, which only hides lower layers
		rt.File("opt/old/.wh..wh..opq", ""),
		rt.File("etc/.wh.deleted", ""),
		rt.File("opt/replaced", "upper"),
		rt.TarEntry{Name: "usr/bin/tool", Link: "/opt/keep/x"},
		rt.TarEntry{Name: "usr/bin/hard", HardLink: "opt/keep/x"},
	)}
	linux := registry.AddImage(t, "x/image", "", &ocispec.Platform{OS: "linux", Architecture: "amd64"}, lower, upper)
	other := registry.AddImage(t, "x/image", "", &ocispec.Platform{OS: "linux", Architecture: "s390x"},
		rt.Layer{MediaType: ocispec.MediaTypeImageLayer, Content: rt.Tar(t, rt.File("wrong", "s390x"))})
	windows := registry.AddImage(t, "x/image", "", &ocispec.Platform{OS: "windows", Architecture: runtime.GOARCH},
		rt.Layer{MediaType: ocispec.MediaTypeImageLayer, Content: rt.Tar(t, rt.File("wrong", "windows"))})
	registry.AddIndex(t, "x/image", "1", nil, windows, other, linux)

	mirror, err := syncFormat(t, registry, "x/image", OCIFormatImage)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	assertFiles(t, mirror, "etc/kept", "opt/keep/x", "opt/old/new", "opt/replaced", "usr/bin/tool", "usr/bin/hard")
	assertFileContent(t, filepath.Join(mirror, "opt", "replaced"), "upper")
	assertFileContent(t, filepath.Join(mirror, "usr", "bin", "hard"), "x")
	// An absolute link means the image's own root.
	assertLink(t, filepath.Join(mirror, "usr", "bin", "tool"), "../../opt/keep/x")
}

func TestOCISync_ImagePrefersThisArchitecture(t *testing.T) {
	if runtime.GOARCH == "amd64" {
		t.Skip("the fallback architecture is this one")
	}
	registry := rt.New(t)
	amd64 := registry.AddImage(t, "x/image", "", &ocispec.Platform{OS: "linux", Architecture: "amd64"},
		rt.Layer{MediaType: ocispec.MediaTypeImageLayer, Content: rt.Tar(t, rt.File("amd64", ""))})
	native := registry.AddImage(t, "x/image", "", &ocispec.Platform{OS: "linux", Architecture: runtime.GOARCH},
		rt.Layer{MediaType: ocispec.MediaTypeImageLayer, Content: rt.Tar(t, rt.File("native", ""))})
	registry.AddIndex(t, "x/image", "1", nil, amd64, native)

	mirror, err := syncFormat(t, registry, "x/image", OCIFormatImage)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	assertFiles(t, mirror, "native")
}

func TestOCISync_ImageRefusesEscapes(t *testing.T) {
	cases := map[string][]rt.TarEntry{
		"entry name":            {rt.File("../evil", "x")},
		"relative symlink":      {rt.TarEntry{Name: "a/link", Link: "../../outside"}},
		"hard link":             {rt.TarEntry{Name: "hard", HardLink: "../outside"}},
		"write through symlink": {rt.TarEntry{Name: "here", Link: "."}, rt.TarEntry{Name: "here/up", Link: "../outside"}},
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			registry := rt.New(t)
			registry.AddImage(t, "x/image", "1", nil, rt.Layer{MediaType: ocispec.MediaTypeImageLayer, Content: rt.Tar(t, entries...)})
			if _, err := syncFormat(t, registry, "x/image", OCIFormatImage); err == nil {
				t.Error("expected the escaping entry to be refused")
			}
		})
	}
}

func TestOCISync_UnpackedImageIsCachedByManifestDigest(t *testing.T) {
	for _, format := range []string{OCIFormatArtifact, OCIFormatImage} {
		t.Run(format, func(t *testing.T) {
			registry := rt.New(t)
			push := func(content string) {
				registry.AddImage(t, "x/cached", "1", nil, rt.Layer{
					MediaType:   ocispec.MediaTypeImageLayerGzip,
					Annotations: titled("content.tar.gz"),
					Content:     rt.TarGz(t, rt.File("a.txt", content)),
				})
			}
			// Unique content: the cache outlives the test run.
			push(uuid.NewString())

			if _, err := syncFormat(t, registry, "x/cached", format); err != nil {
				t.Fatalf("first Sync: %v", err)
			}
			downloaded := registry.BlobDownloads()
			if downloaded == 0 {
				t.Fatal("the first pull should download the layer")
			}

			mirror, err := syncFormat(t, registry, "x/cached", format)
			if err != nil {
				t.Fatalf("second Sync: %v", err)
			}
			if registry.BlobDownloads() != downloaded {
				t.Errorf("an unchanged image was downloaded again")
			}
			assertFiles(t, mirror, "a.txt")

			push("changed " + uuid.NewString())
			mirror, err = syncFormat(t, registry, "x/cached", format)
			if err != nil {
				t.Fatalf("third Sync: %v", err)
			}
			if registry.BlobDownloads() == downloaded {
				t.Errorf("a changed image was not downloaded")
			}
			got, _ := os.ReadFile(filepath.Join(mirror, "a.txt"))
			if !strings.HasPrefix(string(got), "changed ") {
				t.Errorf("mirror holds %q, want the changed content", got)
			}
		})
	}
}

func newTestOCIDriver() *ociDriver { return NewOCIDriver(zerolog.Nop()) }

func TestOCISync_ExecutablesStayExecutable(t *testing.T) {
	for _, format := range []string{OCIFormatArtifact, OCIFormatImage} {
		t.Run(format, func(t *testing.T) {
			registry := rt.New(t)
			push := func(mode int64) {
				registry.AddImage(t, "x/tools", "1", nil, rt.Layer{
					MediaType:   ocispec.MediaTypeImageLayerGzip,
					Annotations: titled("tools.tar.gz"),
					Content: rt.TarGz(t,
						rt.TarEntry{Name: "bin/tool", Content: "#!/bin/sh", Mode: mode},
						rt.TarEntry{Name: "bin/data", Content: "data", Mode: 0o644},
					),
				})
			}
			push(0o755)
			mirror := filepath.Join(t.TempDir(), "mirror")
			sync := func() {
				t.Helper()
				err := newTestOCIDriver().Sync(Remote{URL: "oci://" + registry.Host + "/x/tools", Tag: "1", Format: format, ResolvedLocalPath: mirror})
				if err != nil {
					t.Fatalf("Sync: %v", err)
				}
			}
			assertMode := func(name string, want os.FileMode) {
				t.Helper()
				info, err := os.Stat(filepath.Join(mirror, filepath.FromSlash(name)))
				if err != nil {
					t.Fatal(err)
				}
				if got := info.Mode().Perm(); got != want {
					t.Errorf("%s has mode %o, want %o", name, got, want)
				}
			}

			sync()
			assertMode("bin/tool", 0o755)
			assertMode("bin/data", 0o644)

			// Only the mode changed: the mirror's unchanged file follows it.
			push(0o700)
			sync()
			assertMode("bin/tool", 0o700)
		})
	}
}

func TestOCISync_ArtifactDirectoryEntryOutsideItsTitleIsError(t *testing.T) {
	for name, entry := range map[string]rt.TarEntry{
		"beside":  rt.File("other/index.html", "x"),
		"symlink": {Name: "www/up", Link: "../other"},
	} {
		t.Run(name, func(t *testing.T) {
			registry := rt.New(t)
			registry.AddImage(t, "x/artifact", "1", nil, rt.Layer{
				MediaType:   ocispec.MediaTypeImageLayerGzip,
				Annotations: map[string]string{ocispec.AnnotationTitle: "www", orasfile.AnnotationUnpack: "true"},
				Content:     rt.TarGz(t, rt.File("www/index.html", "html"), entry),
			})
			if _, err := syncFormat(t, registry, "x/artifact", OCIFormatArtifact); err == nil {
				t.Error("expected an entry leaving the pushed directory to be refused")
			}
		})
	}
}

// xtralink publishes its content as a directory titled ".".
func TestOCISync_ArtifactPullsWhatPublishPushed(t *testing.T) {
	registry := rt.New(t)
	source := t.TempDir()
	writeTree(t, source, map[string]string{"a.yml": "a", "sub/b.yml": "b"})
	layer, err := BuildLayer([]ContentSource{{Name: "test", Mirror: source}})
	if err != nil {
		t.Fatalf("BuildLayer: %v", err)
	}
	defer layer.Remove()
	if _, err := newTestOCIDriver().Push(PushRequest{Content: layer, Target: Remote{URL: "oci://" + registry.Host + "/x/artifact"}, Tag: "1"}); err != nil {
		t.Fatalf("Push: %v", err)
	}

	mirror, err := syncFormat(t, registry, "x/artifact", OCIFormatArtifact)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	assertFiles(t, mirror, "a.yml", "sub/b.yml")
}

func TestOCISync_ImageWhiteoutInAMissingDirectoryCreatesNothing(t *testing.T) {
	registry := rt.New(t)
	registry.AddImage(t, "x/image", "1", nil,
		rt.Layer{MediaType: ocispec.MediaTypeImageLayer, Content: rt.Tar(t, rt.File("kept", "k"))},
		rt.Layer{MediaType: ocispec.MediaTypeImageLayer, Content: rt.Tar(t,
			rt.File("nowhere/.wh.gone", ""),
			rt.File("empty/.wh..wh..opq", ""),
		)},
	)

	mirror, err := syncFormat(t, registry, "x/image", OCIFormatImage)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	for _, dir := range []string{"nowhere", "empty"} {
		if _, err := os.Lstat(filepath.Join(mirror, dir)); err == nil {
			t.Errorf("a whiteout created the directory %s", dir)
		}
	}
	assertFiles(t, mirror, "kept")
}
