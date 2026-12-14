package actions

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/lib/workflows"
)

func readFile(t *testing.T, files map[string]string, params map[string]any) (map[string]any, error) {
	t.Helper()
	targetDir := t.TempDir()
	foo := fsPackage(t, "foo", targetDir)
	seedMirror(t, foo, files)
	appCtx, _ := newTestAppContext(t, targetDir, foo)

	params["pkg"] = "foo"
	result, err := (&ReadFileAction{AppCtx: appCtx}).Run(&workflows.StepContext{Params: params})
	if err != nil {
		return nil, err
	}
	if len(result.Outputs) != 1 {
		t.Fatalf("outputs = %+v, want exactly one output set", result.Outputs)
	}
	return result.Outputs[0], nil
}

func TestReadFileAction_ReturnsTheContent(t *testing.T) {
	xml := "<?xml version=\"1.0\"?>\r\n<ergebnis ok=\"true\">Grüße</ergebnis>\r\n"
	out, err := readFile(t, map[string]string{"ausgang/ergebnis.xml": xml}, map[string]any{"path": "ausgang/ergebnis.xml"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if out["content"] != xml {
		t.Errorf("content = %q, want %q with its line endings kept", out["content"], xml)
	}
}

func TestReadFileAction_DropsALeadingBOM(t *testing.T) {
	out, err := readFile(t, map[string]string{"a.txt": "\xEF\xBB\xBFtext"}, map[string]any{"path": "a.txt"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if out["content"] != "text" {
		t.Errorf("content = %q, want the BOM dropped", out["content"])
	}
}

func TestReadFileAction_RefusesAFileOverMaxSize(t *testing.T) {
	_, err := readFile(t, map[string]string{"a.txt": "0123456789"}, map[string]any{"path": "a.txt", "maxSize": 9})
	if err == nil || !strings.Contains(err.Error(), "10 bytes") || !strings.Contains(err.Error(), "maxSize 9") {
		t.Errorf("err = %v, want one naming the size and the limit", err)
	}

	if _, err := readFile(t, map[string]string{"a.txt": "0123456789"}, map[string]any{"path": "a.txt", "maxSize": float64(10)}); err != nil {
		t.Errorf("a file of exactly maxSize: %v", err)
	}
}

func TestReadFileAction_RefusesInvalidUTF8(t *testing.T) {
	_, err := readFile(t, map[string]string{"a.bin": "ok\xff\xfe"}, map[string]any{"path": "a.bin"})
	if err == nil || !strings.Contains(err.Error(), "not UTF-8") {
		t.Errorf("err = %v, want a not-UTF-8 error", err)
	}
}

func TestReadFileAction_MissingFile(t *testing.T) {
	_, err := readFile(t, nil, map[string]any{"path": "missing.txt"})
	if err == nil || !strings.Contains(err.Error(), "could not read") {
		t.Errorf("err = %v, want a could-not-read error", err)
	}
}

func TestReadFileAction_RefusesAPathOutsideTheMirror(t *testing.T) {
	_, err := readFile(t, nil, map[string]any{"path": "../escape.txt"})
	if err == nil || !strings.Contains(err.Error(), "outside the local mirror") {
		t.Errorf("err = %v, want an outside-the-mirror error", err)
	}
}

func TestReadFileAction_RefusesABadMaxSize(t *testing.T) {
	for name, maxSize := range map[string]any{
		"zero":     0,
		"negative": -1,
		"fraction": 1.5,
		"text":     "1000",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := readFile(t, map[string]string{"a.txt": "x"}, map[string]any{"path": "a.txt", "maxSize": maxSize})
			if err == nil || !strings.Contains(err.Error(), "maxSize: must be a positive integer") {
				t.Errorf("err = %v, want a maxSize error", err)
			}
		})
	}
}

func TestReadFileAction_ReadsFromAnyPackageType(t *testing.T) {
	targetDir := t.TempDir()
	gitPkg := app.Package{Id: "gitpkg", Type: "GIT", URL: "https://example.com/repo.git", ResolvedLocalPath: filepath.Join(targetDir, "gitpkg")}
	ociPkg := app.Package{Id: "ocipkg", Type: "OCI", URL: "oci://example.com/repo", ResolvedLocalPath: filepath.Join(targetDir, "ocipkg")}
	seedMirror(t, gitPkg, map[string]string{"a.txt": "from git"})
	seedMirror(t, ociPkg, map[string]string{"a.txt": "from oci"})
	appCtx, _ := newTestAppContext(t, targetDir, gitPkg, ociPkg)
	action := &ReadFileAction{AppCtx: appCtx}

	for pkgId, want := range map[string]string{"gitpkg": "from git", "ocipkg": "from oci"} {
		result, err := action.Run(&workflows.StepContext{Params: map[string]any{"pkg": pkgId, "path": "a.txt"}})
		if err != nil {
			t.Fatalf("%s: Run: %v", pkgId, err)
		}
		if got := result.Outputs[0]["content"]; got != want {
			t.Errorf("%s: content = %q, want %q", pkgId, got, want)
		}
	}
}
