package actions

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"os"
	"unicode/utf8"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/app/pkg"
	"github.com/ldproxy/xtralink/lib/workflows"
)

const defaultMaxReadSize = 1 << 20

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// ReadFileAction implements "pkg:read_file": reads a text file from a path
// in a package's local mirror and returns it as the step's "content"
// output. It is how a file a command produced - a receipt, a report -
// becomes a value a job can hand on, where pkg:read_json would need a JSON
// object and $XTRALINK_OUTPUTS takes only single-line strings.
//
// Any package type will do, since nothing is written. The content ends up
// in job outputs, so a file above "maxSize" is refused before it is read,
// and one that is not UTF-8 is refused too: a binary file as a JSON string
// would arrive corrupted rather than fail.
type ReadFileAction struct {
	AppCtx *app.AppContext
}

func (a *ReadFileAction) Type() string { return "pkg:read_file" }

func (a *ReadFileAction) Run(ctx *workflows.StepContext) (workflows.StepResult, error) {
	pkgId, ok := ctx.Params["pkg"].(string)
	if !ok || pkgId == "" {
		return workflows.StepResult{}, fmt.Errorf(`pkg:read_file: "pkg" parameter is required`)
	}
	relPath, ok := ctx.Params["path"].(string)
	if !ok || relPath == "" {
		return workflows.StepResult{}, fmt.Errorf(`pkg:read_file: "path" parameter is required`)
	}
	maxSize, err := MaxReadSize(ctx.Params)
	if err != nil {
		return workflows.StepResult{}, fmt.Errorf("pkg:read_file: %w", err)
	}

	p, err := a.AppCtx.Settings.GetPackage(pkgId)
	if err != nil {
		return workflows.StepResult{}, err
	}
	if err := pkg.RequireLocalMirror(p); err != nil {
		return workflows.StepResult{}, fmt.Errorf("pkg:read_file: %w", err)
	}

	path, err := mirrorPath(p, relPath)
	if err != nil {
		return workflows.StepResult{}, fmt.Errorf("pkg:read_file: path: %w", err)
	}
	content, err := readLimited(path, maxSize)
	if err != nil {
		return workflows.StepResult{}, fmt.Errorf("pkg:read_file: %q: %w", relPath, err)
	}
	if !utf8.Valid(content) {
		return workflows.StepResult{}, fmt.Errorf("pkg:read_file: %q is not UTF-8 text", relPath)
	}
	content = bytes.TrimPrefix(content, utf8BOM)

	ctx.Logger.Debug().Str("pkg", pkgId).Str("path", relPath).Int("bytes", len(content)).Msg("read file")

	return workflows.One(map[string]any{"content": string(content)}), nil
}

// readLimited reads at most maxSize bytes, also when the file grows after
// the size check, so the limit holds for what ends up in memory.
func readLimited(path string, maxSize int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("could not read: %w", err)
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("could not read: %w", err)
	}
	if info.Size() > maxSize {
		return nil, fmt.Errorf("file is %d bytes, more than maxSize %d", info.Size(), maxSize)
	}

	content, err := io.ReadAll(io.LimitReader(file, maxSize+1))
	if err != nil {
		return nil, fmt.Errorf("could not read: %w", err)
	}
	if int64(len(content)) > maxSize {
		return nil, fmt.Errorf("file grew past maxSize %d while being read", maxSize)
	}
	return content, nil
}

// MaxReadSize reads pkg:read_file's "maxSize", which must be a positive
// integer. A number decoded from JSON or YAML can arrive as a float64, so
// a whole one counts.
func MaxReadSize(params map[string]any) (int64, error) {
	raw, ok := params["maxSize"]
	if !ok {
		return defaultMaxReadSize, nil
	}
	var size int64
	switch value := raw.(type) {
	case int:
		size = int64(value)
	case int64:
		size = value
	case float64:
		if value != math.Trunc(value) || value > math.MaxInt64 {
			return 0, fmt.Errorf("maxSize: must be a positive integer, got %v", raw)
		}
		size = int64(value)
	default:
		return 0, fmt.Errorf("maxSize: must be a positive integer, got %T", raw)
	}
	if size <= 0 {
		return 0, fmt.Errorf("maxSize: must be a positive integer, got %d", size)
	}
	return size, nil
}
