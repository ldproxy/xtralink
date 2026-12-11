package drivers

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/ldproxy/xtralink/lib/drivers/gittest"
	rt "github.com/ldproxy/xtralink/lib/drivers/registrytest"
)

func TestCheck_Git(t *testing.T) {
	repo := gittest.NewRepo(t)
	repo.Commit(map[string]string{"a.yml": "a"})
	repo.Tag("v1")
	factory := NewFactory()

	for _, ref := range []string{"", "main", "v1"} {
		if err := factory.Check(context.Background(), Remote{Type: "GIT", URL: repo.URL, Tag: ref}); err != nil {
			t.Errorf("ref %q: %v", ref, err)
		}
	}

	err := factory.Check(context.Background(), Remote{Type: "GIT", URL: repo.URL, Tag: "missing"})
	if err == nil || !strings.Contains(err.Error(), `"missing"`) {
		t.Errorf("missing ref: got %v, want an error naming the ref", err)
	}

	if err := factory.Check(context.Background(), Remote{Type: "GIT", URL: filepath.Join(t.TempDir(), "nowhere.git")}); err == nil {
		t.Error("missing repository: expected an error")
	}
}

func TestCheck_OCI(t *testing.T) {
	registry := rt.New(t)
	registry.AddImage(t, "x/image", "1", nil, rt.Layer{MediaType: ocispec.MediaTypeImageLayer, Content: rt.Tar(t, rt.File("a", "a"))})
	factory := NewFactory()

	if err := factory.Check(context.Background(), Remote{Type: "OCI", URL: registry.Host + "/x/image", Tag: "1"}); err != nil {
		t.Errorf("existing tag: %v", err)
	}

	err := factory.Check(context.Background(), Remote{Type: "OCI", URL: registry.Host + "/x/image", Tag: "2"})
	if err == nil || !strings.Contains(err.Error(), `tag "2" not found`) {
		t.Errorf("missing tag: got %v, want an error naming the tag", err)
	}
}

func TestCheckPushTarget_PassesForExistingAndNewRepository(t *testing.T) {
	registry := rt.New(t)
	registry.AddImage(t, "x/image", "1", nil)
	factory := NewFactory()

	for _, repository := range []string{"x/image", "x/not-yet-pushed"} {
		if err := factory.CheckPushTarget(context.Background(), Remote{URL: registry.Host + "/" + repository}); err != nil {
			t.Errorf("%s: %v", repository, err)
		}
	}
}

func TestCheck_FS(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	factory := NewFactory()

	if err := factory.Check(context.Background(), Remote{Type: "FS", URL: dir}); err != nil {
		t.Errorf("directory: %v", err)
	}
	if err := factory.Check(context.Background(), Remote{Type: "FS", URL: file}); err == nil {
		t.Error("file: expected an error")
	}
	if err := factory.Check(context.Background(), Remote{Type: "FS", URL: filepath.Join(dir, "missing")}); err == nil {
		t.Error("missing path: expected an error")
	}
}
