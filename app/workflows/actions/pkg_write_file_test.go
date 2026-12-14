package actions

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/lib/workflows"
)

func TestWriteFileAction_WritesContentIntoTheMirror(t *testing.T) {
	targetDir := t.TempDir()
	foo := fsPackage(t, "foo", targetDir)
	seedMirror(t, foo, nil)
	appCtx, _ := newTestAppContext(t, targetDir, foo)

	action := &WriteFileAction{AppCtx: appCtx}
	result, err := action.Run(&workflows.StepContext{Params: map[string]any{
		"pkg": "foo", "path": "manifest.txt", "content": "one\ntwo\n",
	}})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if len(result.Outputs) != 1 || result.Outputs[0]["path"] != "manifest.txt" {
		t.Errorf("outputs = %+v, want path manifest.txt", result.Outputs)
	}
	absLocalPath, _ := result.Outputs[0]["absLocalPath"].(string)
	if !filepath.IsAbs(absLocalPath) {
		t.Errorf("absLocalPath = %q, want an absolute path", absLocalPath)
	}
	assertFileContent(t, absLocalPath, "one\ntwo\n")
}

func TestWriteFileAction_CreatesMissingParentDirectories(t *testing.T) {
	targetDir := t.TempDir()
	foo := fsPackage(t, "foo", targetDir)
	seedMirror(t, foo, nil)
	appCtx, _ := newTestAppContext(t, targetDir, foo)

	action := &WriteFileAction{AppCtx: appCtx}
	if _, err := action.Run(&workflows.StepContext{Params: map[string]any{
		"pkg": "foo", "path": "meta/2026/manifest.txt", "content": "x",
	}}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	assertFileContent(t, filepath.Join(foo.ResolvedLocalPath, "meta", "2026", "manifest.txt"), "x")
}

func TestWriteFileAction_OutputsTheCleanedPackageRelativePath(t *testing.T) {
	targetDir := t.TempDir()
	foo := fsPackage(t, "foo", targetDir)
	seedMirror(t, foo, nil)
	appCtx, _ := newTestAppContext(t, targetDir, foo)

	action := &WriteFileAction{AppCtx: appCtx}
	result, err := action.Run(&workflows.StepContext{Params: map[string]any{
		"pkg": "foo", "path": "./meta//draft/../manifest.txt", "content": "x",
	}})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if len(result.Outputs) != 1 || result.Outputs[0]["path"] != "meta/manifest.txt" {
		t.Errorf("outputs = %+v, want path meta/manifest.txt", result.Outputs)
	}
	assertFileContent(t, filepath.Join(foo.ResolvedLocalPath, "meta", "manifest.txt"), "x")
}

func TestWriteFileAction_OverwritesAnExistingFile(t *testing.T) {
	targetDir := t.TempDir()
	foo := fsPackage(t, "foo", targetDir)
	seedMirror(t, foo, map[string]string{"manifest.txt": "stale"})
	appCtx, _ := newTestAppContext(t, targetDir, foo)

	action := &WriteFileAction{AppCtx: appCtx}
	if _, err := action.Run(&workflows.StepContext{Params: map[string]any{
		"pkg": "foo", "path": "manifest.txt", "content": "fresh",
	}}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	assertFileContent(t, filepath.Join(foo.ResolvedLocalPath, "manifest.txt"), "fresh")
}

func TestWriteFileAction_ContentTypes(t *testing.T) {
	targetDir := t.TempDir()
	foo := fsPackage(t, "foo", targetDir)
	seedMirror(t, foo, nil)
	appCtx, _ := newTestAppContext(t, targetDir, foo)
	action := &WriteFileAction{AppCtx: appCtx}

	accepted := map[string]struct {
		content any
		want    string
	}{
		"text":         {"hello", "hello"},
		"empty string": {"", ""},
		"integer":      {42, "42"},
		"boolean":      {true, "true"},
	}
	for name, c := range accepted {
		t.Run(name, func(t *testing.T) {
			if _, err := action.Run(&workflows.StepContext{Params: map[string]any{
				"pkg": "foo", "path": "out.txt", "content": c.content,
			}}); err != nil {
				t.Fatalf("Run: %v", err)
			}
			assertFileContent(t, filepath.Join(foo.ResolvedLocalPath, "out.txt"), c.want)
		})
	}

	refused := map[string]any{
		"a map":  map[string]any{"a": 1},
		"a list": []any{1, 2},
	}
	for name, content := range refused {
		t.Run(name, func(t *testing.T) {
			_, err := action.Run(&workflows.StepContext{Params: map[string]any{
				"pkg": "foo", "path": "out.txt", "content": content,
			}})
			if err == nil {
				t.Fatal("expected structured content to be refused")
			}
			if !strings.Contains(err.Error(), "content") || !strings.Contains(err.Error(), "format") {
				t.Errorf("error %q should name the content parameter and point at format", err.Error())
			}
		})
	}
}

func TestWriteFileAction_MissingParamsAreErrors(t *testing.T) {
	targetDir := t.TempDir()
	foo := fsPackage(t, "foo", targetDir)
	seedMirror(t, foo, nil)
	appCtx, _ := newTestAppContext(t, targetDir, foo)
	action := &WriteFileAction{AppCtx: appCtx}

	cases := map[string]map[string]any{
		"no pkg":     {"path": "a.txt", "content": "x"},
		"no path":    {"pkg": "foo", "content": "x"},
		"no content": {"pkg": "foo", "path": "a.txt"},
	}
	for name, params := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := action.Run(&workflows.StepContext{Params: params}); err == nil {
				t.Fatal("expected an error for a missing parameter")
			}
		})
	}
}

func TestWriteFileAction_UnpulledPackageIsError(t *testing.T) {
	targetDir := t.TempDir()
	foo := fsPackage(t, "foo", targetDir)
	appCtx, _ := newTestAppContext(t, targetDir, foo)

	action := &WriteFileAction{AppCtx: appCtx}
	_, err := action.Run(&workflows.StepContext{Params: map[string]any{
		"pkg": "foo", "path": "a.txt", "content": "x",
	}})
	if err == nil {
		t.Fatal("expected an error for a package with no local mirror")
	}
	if !strings.Contains(err.Error(), "pkg:pull") {
		t.Errorf("error %q should point at the missing pkg:pull step", err.Error())
	}
}

func TestWriteFileAction_RejectsUnsupportedPackageType(t *testing.T) {
	targetDir := t.TempDir()
	gitPkg := app.Package{Id: "gitpkg", Type: "GIT", URL: "https://example.com/repo.git", ResolvedLocalPath: filepath.Join(targetDir, "gitpkg")}
	seedMirror(t, gitPkg, nil)
	appCtx, _ := newTestAppContext(t, targetDir, gitPkg)

	action := &WriteFileAction{AppCtx: appCtx}
	_, err := action.Run(&workflows.StepContext{Params: map[string]any{
		"pkg": "gitpkg", "path": "a.txt", "content": "x",
	}})
	if err == nil {
		t.Fatal("expected an error for a GIT package")
	}
	if !strings.Contains(err.Error(), "FS/S3") {
		t.Errorf("error %q should be about the unsupported package type", err.Error())
	}
}

func TestWriteFileAction_PathEscapingTheMirrorIsRejected(t *testing.T) {
	targetDir := t.TempDir()
	foo := fsPackage(t, "foo", targetDir)
	seedMirror(t, foo, nil)
	appCtx, _ := newTestAppContext(t, targetDir, foo)

	action := &WriteFileAction{AppCtx: appCtx}
	_, err := action.Run(&workflows.StepContext{Params: map[string]any{
		"pkg": "foo", "path": "../escaped.txt", "content": "x",
	}})
	if err == nil {
		t.Fatal("expected an error for a path outside the mirror")
	}
	if !strings.Contains(err.Error(), "outside the local mirror") {
		t.Errorf("error %q should say the path leaves the mirror", err.Error())
	}
	assertFileMissing(t, filepath.Join(targetDir, "escaped.txt"))
}

// A process's inputs as ${parameters.eingaben} hands them over: an input
// that was not given is simply absent, and the values are of the types the
// job's JSON inputs decode to.
func structuredContent() map[string]any {
	return map[string]any{
		"antragsnummer": "A-1",
		"bemerkung":     nil,
		"zitat":         `er sagte "ja" \ und <&> ging`,
		"flaeche":       float64(1000000),
		"adresse":       map[string]any{"ort": "Bonn", "plz": "53111"},
		"flurstuecke":   []any{"1/2", "3"},
		"eilig":         true,
	}
}

func writeStructured(t *testing.T, format string, content any) string {
	t.Helper()
	targetDir := t.TempDir()
	foo := fsPackage(t, "foo", targetDir)
	seedMirror(t, foo, nil)
	appCtx, _ := newTestAppContext(t, targetDir, foo)

	action := &WriteFileAction{AppCtx: appCtx}
	if _, err := action.Run(&workflows.StepContext{Params: map[string]any{
		"pkg": "foo", "path": "eingaben", "format": format, "content": content,
	}}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	written, err := os.ReadFile(filepath.Join(foo.ResolvedLocalPath, "eingaben"))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	return string(written)
}

func TestWriteFileAction_FormatJSONRoundTrips(t *testing.T) {
	written := writeStructured(t, "json", structuredContent())

	var decoded any
	if err := json.Unmarshal([]byte(written), &decoded); err != nil {
		t.Fatalf("Unmarshal: %v\n%s", err, written)
	}
	if !reflect.DeepEqual(decoded, any(structuredContent())) {
		t.Errorf("decoded = %#v, want %#v", decoded, structuredContent())
	}

	for _, want := range []string{
		"{\n  \"adresse\": {\n    \"ort\"",
		`"flaeche": 1000000,`,
		`<&>`,
		"\n}\n",
	} {
		if !strings.Contains(written, want) {
			t.Errorf("written JSON lacks %q:\n%s", want, written)
		}
	}
	if strings.Index(written, `"antragsnummer"`) > strings.Index(written, `"zitat"`) {
		t.Errorf("keys are not sorted:\n%s", written)
	}
}

func TestWriteFileAction_FormatYamlRoundTrips(t *testing.T) {
	written := writeStructured(t, "yaml", structuredContent())

	var decoded map[string]any
	if err := yaml.Unmarshal([]byte(written), &decoded); err != nil {
		t.Fatalf("Unmarshal: %v\n%s", err, written)
	}
	want := structuredContent()
	want["flaeche"] = 1000000
	if !reflect.DeepEqual(decoded, want) {
		t.Errorf("decoded = %#v, want %#v", decoded, want)
	}

	if !strings.Contains(written, "adresse:\n  ort: Bonn\n") {
		t.Errorf("written YAML is not indented by two spaces:\n%s", written)
	}
	if strings.Index(written, "antragsnummer:") > strings.Index(written, "zitat:") {
		t.Errorf("keys are not sorted:\n%s", written)
	}
}

func TestWriteFileAction_FormatWritesAStringAsAString(t *testing.T) {
	if written := writeStructured(t, "json", `say "hi"`); written != "\"say \\\"hi\\\"\"\n" {
		t.Errorf("written = %q, want a JSON string", written)
	}
	if written := writeStructured(t, "json", nil); written != "null\n" {
		t.Errorf("written = %q, want null", written)
	}
}

func TestWriteFileAction_UnknownFormatIsError(t *testing.T) {
	targetDir := t.TempDir()
	foo := fsPackage(t, "foo", targetDir)
	seedMirror(t, foo, nil)
	appCtx, _ := newTestAppContext(t, targetDir, foo)

	action := &WriteFileAction{AppCtx: appCtx}
	_, err := action.Run(&workflows.StepContext{Params: map[string]any{
		"pkg": "foo", "path": "a.xml", "format": "xml", "content": "x",
	}})
	if err == nil || !strings.Contains(err.Error(), "json, yaml") {
		t.Errorf("err = %v, want an error naming the allowed formats", err)
	}
}

func TestWriteFileAction_FormatYamlWritesWholeNumbersAsIntegers(t *testing.T) {
	written := writeStructured(t, "yaml", map[string]any{
		"flaeche": float64(1000000),
		"liste":   []any{float64(2000000)},
		"anteil":  0.5,
	})

	if !strings.Contains(written, "flaeche: 1000000\n") || !strings.Contains(written, "- 2000000\n") {
		t.Errorf("whole numbers are not written as integers:\n%s", written)
	}
	if strings.Contains(written, "e+06") {
		t.Errorf("written YAML uses exponent notation:\n%s", written)
	}
	if !strings.Contains(written, "anteil: 0.5\n") {
		t.Errorf("a fraction should stay as it is:\n%s", written)
	}
}
