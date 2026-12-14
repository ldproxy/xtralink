package actions

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/app/pkg"
	"github.com/ldproxy/xtralink/lib/workflows"
)

// WriteFileAction implements "pkg:write_file": writes content to a path in
// a package's local mirror, for the small files a workflow produces itself
// rather than finds - a manifest naming what it just moved, a marker the
// next run looks for, a rendered config.
//
// The package must already have been pulled and, like pkg:mv_file, must be
// FS or S3: writing into a mirror that can never be synced back would be a
// file nobody ever sees. Nothing is synced back here either - a workflow
// adds a pkg:push step for that.
//
// With "format" (json or yaml), content is serialized as a whole, whatever
// its type: that is how a workflow hands structured values - a process's
// inputs, say - to a command, without composing JSON in a template string
// that breaks on the first quote.
//
// The output "path" is the package-relative path written, so it can feed
// the next pkg:* step; "absLocalPath" is the absolute path of the file, for a
// cmd:exec step, which runs in the working directory of the process.
//
// An existing file is overwritten, so a re-run of the same workflow lands
// in the same place rather than piling up variants, and missing parent
// directories are created.
type WriteFileAction struct {
	AppCtx *app.AppContext
}

func (a *WriteFileAction) Type() string { return "pkg:write_file" }

func (a *WriteFileAction) Run(ctx *workflows.StepContext) (workflows.StepResult, error) {
	pkgId, ok := ctx.Params["pkg"].(string)
	if !ok || pkgId == "" {
		return workflows.StepResult{}, fmt.Errorf(`pkg:write_file: "pkg" parameter is required`)
	}
	relPath, ok := ctx.Params["path"].(string)
	if !ok || relPath == "" {
		return workflows.StepResult{}, fmt.Errorf(`pkg:write_file: "path" parameter is required`)
	}
	content, err := fileContent(ctx.Params)
	if err != nil {
		return workflows.StepResult{}, fmt.Errorf("pkg:write_file: %w", err)
	}

	p, err := a.AppCtx.Settings.GetPackage(pkgId)
	if err != nil {
		return workflows.StepResult{}, err
	}
	if !pkg.SupportsSyncBack(p.Type) {
		return workflows.StepResult{}, fmt.Errorf("pkg:write_file only supports FS/S3 packages, got %s(%s)", pkgId, p.Type)
	}
	if err := pkg.RequireLocalMirror(p); err != nil {
		return workflows.StepResult{}, fmt.Errorf("pkg:write_file: %w", err)
	}

	file, err := mirrorPath(p, relPath)
	if err != nil {
		return workflows.StepResult{}, fmt.Errorf("pkg:write_file: path: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return workflows.StepResult{}, fmt.Errorf("pkg:write_file: could not create the directory for %q: %w", relPath, err)
	}
	if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
		return workflows.StepResult{}, fmt.Errorf("pkg:write_file: could not write %q: %w", relPath, err)
	}

	absLocalPath, err := filepath.Abs(file)
	if err != nil {
		return workflows.StepResult{}, fmt.Errorf("pkg:write_file: %w", err)
	}

	ctx.Logger.Debug().Str("pkg", pkgId).Str("path", relPath).Int("bytes", len(content)).Msg("wrote file")

	return workflows.One(map[string]any{"path": path.Clean(relPath), "absLocalPath": absLocalPath}), nil
}

// FileFormats are the values pkg:write_file's "format" accepts.
var FileFormats = []string{"json", "yaml"}

// fileContent reads the "content" parameter, serialized per "format" if
// one is given.
func fileContent(params map[string]any) (string, error) {
	raw, ok := params["content"]
	if !ok {
		return "", fmt.Errorf(`"content" parameter is required`)
	}
	format, ok := params["format"]
	if !ok {
		return plainContent(raw)
	}
	if err := CheckFileFormat(format); err != nil {
		return "", err
	}
	return formattedContent(raw, format.(string))
}

// CheckFileFormat refuses a "format" that is not one of FileFormats.
func CheckFileFormat(format any) error {
	if s, ok := format.(string); ok && slices.Contains(FileFormats, s) {
		return nil
	}
	return fmt.Errorf("format: must be one of %s, got %v", strings.Join(FileFormats, ", "), format)
}

// plainContent takes a string as written, including an empty one - an
// empty file is a legitimate marker. A number or boolean is formatted,
// since a template expression resolving to one is no mistake; anything
// structured is refused, because guessing between JSON and YAML for it
// would be exactly that, a guess.
func plainContent(raw any) (string, error) {
	switch value := raw.(type) {
	case string:
		return value, nil
	case int, int64, float64, bool:
		return fmt.Sprint(value), nil
	default:
		return "", fmt.Errorf("content: must be text, a number or a boolean, got %T; set format to json or yaml to write it structured", raw)
	}
}

// formattedContent serializes content as a whole, so a string becomes a
// quoted string rather than raw text. Map keys come out sorted in both
// formats, so the same content always gives the same file. HTML escaping
// is off because the file is read by a command, not embedded in a page,
// and "\u003c" would only obscure what a reader expects to see as "<".
func formattedContent(content any, format string) (string, error) {
	var buf bytes.Buffer
	switch format {
	case "json":
		encoder := json.NewEncoder(&buf)
		encoder.SetEscapeHTML(false)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(content); err != nil {
			return "", fmt.Errorf("content: %w", err)
		}
	case "yaml":
		encoder := yaml.NewEncoder(&buf)
		encoder.SetIndent(2)
		if err := encoder.Encode(wholeFloatsAsIntegers(content)); err != nil {
			return "", fmt.Errorf("content: %w", err)
		}
		if err := encoder.Close(); err != nil {
			return "", fmt.Errorf("content: %w", err)
		}
	}
	return buf.String(), nil
}

// maxExactInteger is 2^53, the largest magnitude below which every integer
// is exactly representable as a float64.
const maxExactInteger = 1 << 53

// wholeFloatsAsIntegers turns whole float64 values into int64, recursively.
// Numbers from JSON job inputs arrive as float64, and yaml.v3 writes
// 1000000 as 1e+06, which a YAML 1.1 reader takes for a string.
func wholeFloatsAsIntegers(value any) any {
	switch v := value.(type) {
	case float64:
		if v == math.Trunc(v) && math.Abs(v) <= maxExactInteger {
			return int64(v)
		}
		return v
	case map[string]any:
		converted := make(map[string]any, len(v))
		for key, item := range v {
			converted[key] = wholeFloatsAsIntegers(item)
		}
		return converted
	case []any:
		converted := make([]any, len(v))
		for i, item := range v {
			converted[i] = wholeFloatsAsIntegers(item)
		}
		return converted
	default:
		return value
	}
}
