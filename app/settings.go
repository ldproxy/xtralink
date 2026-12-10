package app

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/ldproxy/xtralink/lib/drivers"
	"github.com/ldproxy/xtralink/lib/workflows"
)

// ManifestDir is the directory below TargetDir that holds a manifest per
// package, recording the content of its local mirror (s. drivers.Manifest).
const ManifestDir = ".xtralink/manifests"

type Settings struct {
	Credentials    []Credential         `yaml:"credentials,omitempty"`
	Packages       []Package            `yaml:"packages"`
	Publications   []Publication        `yaml:"publications,omitempty"`
	Workflows      []workflows.Workflow `yaml:"workflows,omitempty"`
	General        GeneralConfig        `yaml:"settings,omitempty"`
	JobDefinitions []JobDefinition      `yaml:"jobs,omitempty"`
}

// GeneralConfig is the `settings:` block: where the local mirrors live,
// plus the job queue backend and the shared Redis/Valkey connection it (and
// the per-workflow-id lock) uses - one block rather than several, mirroring
// xtraplatform's JobsConfiguration/RedisConfiguration.
type GeneralConfig struct {
	// TargetDir is the directory every package's local mirror is created
	// under (s. Package.LocalPath).
	TargetDir string `yaml:"targetDir,omitempty"`
	// Queue is "local" (in-memory, single-node only), "redis" or "rpc"
	// (s. RPC). Default: "local".
	Queue string `yaml:"queue,omitempty"`
	// RPC configures queue "rpc". With URL set, this process owns no queue
	// and works the one served at URL (client mode). Without it, this process
	// owns an in-memory queue and serves it on Listen (server mode).
	RPC RPCConfig `yaml:"rpc,omitempty"`
	// Cluster identifies a group of instances that share state (the job
	// queue, and the workflow lock) through Redis. Only instances with the
	// same configuration should use the same value. If not set, falls back
	// to the hostname.
	Cluster string `yaml:"cluster,omitempty"`
	// MaxConcurrent is the maximum number of partial jobs a Runner processes
	// at once. Default: 1.
	MaxConcurrent int `yaml:"maxConcurrent,omitempty"`
	// Redis is a list of "host:port" entries. A single entry connects to
	// one node; more than one switches to cluster mode.
	Redis []string `yaml:"redis,omitempty"`
}

type RPCConfig struct {
	// Listen is the "host:port" the queue is served on in server mode.
	Listen string `yaml:"listen,omitempty"`
	// URL is the queue endpoint to connect to in client mode.
	URL string `yaml:"url,omitempty"`
}

func (c RPCConfig) IsClient() bool { return c.URL != "" }

// Credential is the login for every URL that Match is a prefix of (s.
// Settings.CredentialFor).
type Credential struct {
	Match    string `yaml:"match"`
	User     string `yaml:"user,omitempty"`
	Password string `yaml:"password,omitempty"`
}

type Package struct {
	Type      string `yaml:"type"`
	Id        string `yaml:"id"`
	URL       string `yaml:"url"`
	Tag       string `yaml:"tag,omitempty"`
	User      string `yaml:"user,omitempty"`
	Password  string `yaml:"password,omitempty"`
	Path      string `yaml:"path,omitempty"`
	LocalPath string `yaml:"localPath,omitempty"`
	// Include and Exclude restrict what lands in the local mirror (s.
	// drivers.Filter).
	Include []string `yaml:"include,omitempty"`
	Exclude []string `yaml:"exclude,omitempty"`

	ResolvedLocalPath string `yaml:"-"`
	// ResolvedManifestPath is where the content of the local mirror is
	// recorded after each pull and push, outside the mirror itself (s.
	// drivers.Manifest).
	ResolvedManifestPath string `yaml:"-"`
}

func (p Package) Filter() drivers.Filter {
	return drivers.Filter{Include: p.Include, Exclude: p.Exclude}
}

// Publication publishes part of a package's local mirror as an OCI image.
type Publication struct {
	Id string `yaml:"id"`
	// From is the id of the package whose mirror is published.
	From string `yaml:"from"`
	// To is the OCI repository the image is pushed to.
	To  string `yaml:"to"`
	Tag string `yaml:"tag,omitempty"`
	// Include and Exclude select the files that go into the image, relative
	// to the mirror (s. drivers.Filter).
	Include []string `yaml:"include,omitempty"`
	Exclude []string `yaml:"exclude,omitempty"`
	// GitTag also tags the published commit of a GIT package as
	// "<Id>/<Tag>" (s. drivers.GitTag).
	GitTag bool `yaml:"gitTag,omitempty"`
}

func (p Publication) Filter() drivers.Filter {
	return drivers.Filter{Include: p.Include, Exclude: p.Exclude}
}

// GitTagName is the git tag a publication with GitTag creates for tag.
func (p Publication) GitTagName(tag string) string {
	return p.Id + "/" + tag
}

func (s *Settings) GetPublication(id string) (*Publication, error) {
	for i := range s.Publications {
		if s.Publications[i].Id == id {
			return &s.Publications[i], nil
		}
	}
	return nil, fmt.Errorf("publication with id %q not found", id)
}

// CredentialFor returns the user and password of the credentials entry
// whose match is the longest prefix of url, comparing host and whole path
// segments and ignoring the scheme - so "ghcr.io/org" matches
// "oci://ghcr.io/org/image" but not "ghcr.io/org-other/image". Without a
// match both are empty.
func (s *Settings) CredentialFor(url string) (user, password string) {
	target := urlSegments(url)
	longest := 0
	for _, c := range s.Credentials {
		match := urlSegments(c.Match)
		if len(match) > longest && hasSegmentPrefix(target, match) {
			longest = len(match)
			user, password = c.User, c.Password
		}
	}
	return user, password
}

func urlSegments(url string) []string {
	rest := strings.TrimSpace(url)
	scheme, afterScheme, hasScheme := strings.Cut(rest, "://")
	if hasScheme {
		rest = afterScheme
	}
	var segments []string
	for _, segment := range strings.Split(rest, "/") {
		if segment != "" {
			segments = append(segments, segment)
		}
	}
	if len(segments) == 0 {
		return nil
	}
	segments[0] = strings.ToLower(segments[0])

	// The host is the only segment that may carry a ":" (its port).
	last := len(segments) - 1
	if (!hasScheme || strings.EqualFold(scheme, "oci")) && last > 0 {
		segments[last] = imageName(segments[last])
	}
	return segments
}

// imageName strips the tag or digest from the last segment of an image
// reference: "image:1.0" and "image@sha256:..." both name "image".
func imageName(segment string) string {
	name, _, _ := strings.Cut(segment, "@")
	name, _, _ = strings.Cut(name, ":")
	return name
}

func hasSegmentPrefix(segments, prefix []string) bool {
	return len(prefix) <= len(segments) && slices.Equal(segments[:len(prefix)], prefix)
}

func (s *Settings) HasPackage(id string) bool {
	for _, r := range s.Packages {
		if r.Id == id {
			return true
		}
	}
	return false
}

func (s *Settings) GetPackage(id string) (*Package, error) {
	for i := range s.Packages {
		if s.Packages[i].Id == id {
			return &s.Packages[i], nil
		}
	}
	return nil, fmt.Errorf("package with id %q not found", id)
}

func (s *Settings) HasWorkflow(id string) bool {
	for _, w := range s.Workflows {
		if w.Id == id {
			return true
		}
	}
	return false
}

func (s *Settings) GetWorkflow(id string) (*workflows.Workflow, error) {
	for i := range s.Workflows {
		if s.Workflows[i].Id == id {
			return &s.Workflows[i], nil
		}
	}
	return nil, fmt.Errorf("workflow with id %q not found", id)
}

func LoadSettings(path string) (*Settings, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("config path is empty")
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("could not read config (%s): %w", path, err)
	}

	raw, err = withEnvExpanded(raw)
	if err != nil {
		return nil, err
	}

	// KnownFields makes an unrecognized key an error rather than something
	// silently ignored: a misspelled or renamed setting should say so at
	// load, not go quietly missing and surface much later as behaviour
	// nobody asked for. A Step's action parameters still land where they
	// always did - Step.Params is an inline map, which is exactly the
	// catch-all strict decoding leaves room for.
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	decoder.KnownFields(true)

	// An empty file decodes to io.EOF rather than a zero Settings, and
	// "config is empty" is not the complaint to make about it - let
	// validation say which setting is actually missing.
	var settings Settings
	if err := decoder.Decode(&settings); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("could not parse yaml: %w", err)
	}

	if err := validateAndNormalize(&settings); err != nil {
		return nil, err
	}

	return &settings, nil
}

// withEnvExpanded returns the config with its ${VAR} references expanded
// (s. expandEnv). Expansion works on the parsed tree, which then goes back
// to YAML: strict decoding (KnownFields) is only available when decoding
// bytes, not a tree.
func withEnvExpanded(raw []byte) ([]byte, error) {
	var root yaml.Node
	if err := yaml.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("could not parse yaml: %w", err)
	}
	if root.Kind == 0 {
		return raw, nil
	}
	if err := expandEnv(&root); err != nil {
		return nil, fmt.Errorf("could not load config: %w", err)
	}
	return yaml.Marshal(&root)
}

func validateAndNormalize(settings *Settings) error {
	if settings == nil {
		return errors.New("settings is nil")
	}

	if len(settings.Packages) == 0 {
		return errors.New("at least one package is required")
	}

	settings.General.TargetDir = strings.TrimSpace(settings.General.TargetDir)
	if settings.General.TargetDir == "" {
		settings.General.TargetDir = "."
	}

	if err := validateCredentials(settings.Credentials); err != nil {
		return err
	}

	seenPackageIds := map[string]bool{}
	for i := range settings.Packages {
		r := &settings.Packages[i]

		r.Type = strings.ToUpper(strings.TrimSpace(r.Type))
		r.Id = strings.TrimSpace(r.Id)
		r.URL = strings.TrimSpace(r.URL)
		r.Tag = strings.TrimSpace(r.Tag)
		r.User = strings.TrimSpace(r.User)
		r.Password = strings.TrimSpace(r.Password)
		r.Path = strings.TrimSpace(r.Path)
		r.LocalPath = strings.TrimSpace(r.LocalPath)

		if r.Type == "" {
			return fmt.Errorf("packages[%d].type is required", i)
		}
		switch r.Type {
		case "GIT", "OCI", "S3", "FS":
		default:
			return fmt.Errorf("packages[%d].type=%q is invalid (allowed: GIT, OCI, S3, FS)", i, r.Type)
		}

		if r.URL == "" {
			return fmt.Errorf("packages[%d].url is required", i)
		}
		if r.Id == "" {
			return fmt.Errorf("packages[%d].id is required", i)
		}
		if seenPackageIds[r.Id] {
			return fmt.Errorf("packages[%d]: duplicate package id %q", i, r.Id)
		}
		seenPackageIds[r.Id] = true
		if r.LocalPath == "" {
			r.LocalPath = r.Id
		}
		if err := r.Filter().Validate(); err != nil {
			return fmt.Errorf("packages[%d] (%s): %w", i, r.Id, err)
		}

		if r.Type == "GIT" && r.Tag == "" {
			r.Tag = "main"
		}

		if r.User == "" && r.Password == "" {
			r.User, r.Password = settings.CredentialFor(r.URL)
		}

		r.ResolvedLocalPath = filepath.Join(settings.General.TargetDir, r.LocalPath)
		r.ResolvedManifestPath = filepath.Join(settings.General.TargetDir, ManifestDir, r.Id+".json")
	}

	if err := validateFilteredMirrors(settings); err != nil {
		return err
	}

	if err := validateAndNormalizePublications(settings); err != nil {
		return err
	}

	if err := validateWorkflows(settings.Workflows); err != nil {
		return err
	}

	if err := validateAndNormalizeJobQueue(&settings.General); err != nil {
		return err
	}

	if err := validateJobDefinitions(settings); err != nil {
		return err
	}

	return nil
}

func validateAndNormalizeJobQueue(cfg *GeneralConfig) error {
	cfg.Queue = strings.ToLower(strings.TrimSpace(cfg.Queue))
	if cfg.Queue == "" {
		cfg.Queue = "local"
	}
	cfg.Cluster = strings.TrimSpace(cfg.Cluster)
	switch cfg.Queue {
	case "local", "redis", "rpc":
	default:
		return fmt.Errorf("settings.queue=%q is invalid (allowed: local, redis, rpc)", cfg.Queue)
	}

	if err := validateRPC(cfg); err != nil {
		return err
	}

	if cfg.MaxConcurrent == 0 {
		cfg.MaxConcurrent = 1
	}
	if cfg.MaxConcurrent < 0 {
		return fmt.Errorf("settings.maxConcurrent must be >= 0, got %d", cfg.MaxConcurrent)
	}

	for i, n := range cfg.Redis {
		cfg.Redis[i] = strings.TrimSpace(n)
		if cfg.Redis[i] == "" {
			return fmt.Errorf("settings.redis[%d] is empty", i)
		}
	}
	if cfg.Queue == "redis" && len(cfg.Redis) == 0 {
		return fmt.Errorf("settings.queue=redis requires at least one entry in settings.redis")
	}

	return nil
}

func validateRPC(cfg *GeneralConfig) error {
	cfg.RPC.Listen = strings.TrimSpace(cfg.RPC.Listen)
	cfg.RPC.URL = strings.TrimSpace(cfg.RPC.URL)
	rpcConfigured := cfg.RPC.Listen != "" || cfg.RPC.URL != ""

	switch {
	case cfg.Queue != "rpc" && rpcConfigured:
		return fmt.Errorf("settings.rpc is only used with settings.queue=rpc")
	case cfg.Queue != "rpc":
		return nil
	case cfg.RPC.Listen != "" && cfg.RPC.URL != "":
		return fmt.Errorf("settings.rpc: set either listen (server mode) or url (client mode), not both")
	case cfg.RPC.Listen == "" && cfg.RPC.URL == "":
		return fmt.Errorf("settings.queue=rpc requires settings.rpc.listen (server mode) or settings.rpc.url (client mode)")
	}
	return nil
}

// validateWorkflows checks only what the generic Workflow/Step model itself
// can verify (id uniqueness) - action-aware checks (does this action type
// exist, do its pkg/from/to params reference real packages of the right
// type) need the Action registry, which is only built once app.AppContext
// exists (Drivers/Jobs wiring). Settings is loaded before that, and
// app/workflows can't be imported from here without an import cycle
// (app/workflows needs *app.AppContext). Those checks run instead right
// before a workflow executes, in app/workflows.Validate.
func validateWorkflows(wfs []workflows.Workflow) error {
	seenWorkflowIds := map[string]bool{}

	for wi, wf := range wfs {
		if wf.Id == "" {
			return fmt.Errorf("workflows[%d].id is required", wi)
		}
		if seenWorkflowIds[wf.Id] {
			return fmt.Errorf("workflows[%d]: duplicate workflow id %q", wi, wf.Id)
		}
		seenWorkflowIds[wf.Id] = true

		seenParamNames := map[string]bool{}
		for pi, p := range wf.Parameters {
			if p.Name == "" {
				return fmt.Errorf("workflows[%d] (%s): params[%d].name is required", wi, wf.Id, pi)
			}
			if seenParamNames[p.Name] {
				return fmt.Errorf("workflows[%d] (%s): duplicate param name %q", wi, wf.Id, p.Name)
			}
			seenParamNames[p.Name] = true
		}

		if err := validateStepIds(wf, wi, "steps", wf.Steps); err != nil {
			return err
		}
		if wf.Handlers == nil {
			continue
		}
		// Each handler is its own run with its own outputs tree, so its step
		// ids only have to be unique within it - reusing one from steps: is
		// no conflict.
		for _, handler := range []struct {
			label string
			steps []workflows.Step
		}{
			{"handlers.failure", wf.Handlers.Failure},
			{"handlers.success", wf.Handlers.Success},
			{"handlers.always", wf.Handlers.Always},
		} {
			if err := validateStepIds(wf, wi, handler.label, handler.steps); err != nil {
				return err
			}
		}
	}

	return nil
}

func validateStepIds(wf workflows.Workflow, wi int, label string, steps []workflows.Step) error {
	seenStepIds := map[string]bool{}

	for si, step := range steps {
		id := step.EffectiveId(si)
		if seenStepIds[id] {
			return fmt.Errorf("workflows[%d] (%s): duplicate %s id %q", wi, wf.Id, label, id)
		}
		seenStepIds[id] = true

		if step.Action == "" {
			return fmt.Errorf("workflows[%d].%s[%d].action is required", wi, label, si)
		}
	}
	return nil
}

func validateCredentials(credentials []Credential) error {
	for i := range credentials {
		c := &credentials[i]
		c.Match = strings.TrimSpace(c.Match)
		if c.Match == "" {
			return fmt.Errorf("credentials[%d].match is required", i)
		}
	}
	return nil
}

// validateFilteredMirrors keeps a filter from deleting what is not its
// package's: pulling a filtered package removes everything in its mirror
// the filter does not select, so that mirror must not hold xtralink's state
// or another package's mirror.
func validateFilteredMirrors(settings *Settings) error {
	stateDir := absPath(filepath.Join(settings.General.TargetDir, ".xtralink"))

	for i, p := range settings.Packages {
		if p.Filter().IsEmpty() {
			continue
		}
		mirror := absPath(p.ResolvedLocalPath)
		if isWithin(stateDir, mirror) {
			return fmt.Errorf("packages[%d] (%s): a filtered package's mirror must not hold xtralink's state at %s - choose another localPath", i, p.Id, stateDir)
		}
		for _, other := range settings.Packages {
			if other.Id != p.Id && isWithin(absPath(other.ResolvedLocalPath), mirror) {
				return fmt.Errorf("packages[%d] (%s): a filtered package's mirror must not hold the mirror of package %q - choose another localPath", i, p.Id, other.Id)
			}
		}
	}
	return nil
}

// isWithin reports whether path is dir or lies below it.
func isWithin(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func absPath(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return filepath.Clean(path)
}

func validateAndNormalizePublications(settings *Settings) error {
	seenIds := map[string]bool{}

	for i := range settings.Publications {
		p := &settings.Publications[i]
		p.Id = strings.TrimSpace(p.Id)
		p.From = strings.TrimSpace(p.From)
		p.To = strings.TrimSpace(p.To)
		p.Tag = strings.TrimSpace(p.Tag)
		if p.Tag == "" {
			p.Tag = "latest"
		}

		if p.Id == "" {
			return fmt.Errorf("publications[%d].id is required", i)
		}
		if seenIds[p.Id] {
			return fmt.Errorf("publications[%d]: duplicate publication id %q", i, p.Id)
		}
		if settings.HasPackage(p.Id) {
			return fmt.Errorf("publications[%d]: id %q is already the id of a package", i, p.Id)
		}
		seenIds[p.Id] = true

		if p.To == "" {
			return fmt.Errorf("publications[%d] (%s): to is required", i, p.Id)
		}
		if err := p.Filter().Validate(); err != nil {
			return fmt.Errorf("publications[%d] (%s): %w", i, p.Id, err)
		}

		source, err := settings.GetPackage(p.From)
		if err != nil {
			return fmt.Errorf("publications[%d] (%s): from: %w", i, p.Id, err)
		}
		if p.GitTag {
			if source.Type != "GIT" {
				return fmt.Errorf("publications[%d] (%s): gitTag requires a GIT package, but %q is %s", i, p.Id, source.Id, source.Type)
			}
			if err := CheckGitTaggable(p.Tag); err != nil {
				return fmt.Errorf("publications[%d] (%s): %w", i, p.Id, err)
			}
		}
	}
	return nil
}

// CheckGitTaggable refuses tags that move: a git tag is set once and never
// moved, so it cannot follow one like "latest".
func CheckGitTaggable(tag string) error {
	if tag == "latest" {
		return fmt.Errorf("gitTag cannot tag %q: it moves with every publish, a git tag never does", tag)
	}
	return nil
}
