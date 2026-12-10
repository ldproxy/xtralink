package app

import (
	"strings"
	"testing"
)

func TestCredentialFor(t *testing.T) {
	s := &Settings{Credentials: []Credential{
		{Match: "ghcr.io/my-org", User: "org", Password: "org-pw"},
		{Match: "ghcr.io/my-org/team", User: "team", Password: "team-pw"},
		{Match: "https://GitHub.com/my-org", User: "gh", Password: "gh-pw"},
	}}

	cases := []struct {
		url, wantUser string
	}{
		{"oci://ghcr.io/my-org/image", "org"},
		{"oci://ghcr.io/my-org/team/image", "team"},  // longest match wins
		{"oci://ghcr.io/my-org-other/image", ""},     // segment boundary
		{"ghcr.io/my-org", "org"},                    // exact, no scheme
		{"https://github.com/my-org/repo.git", "gh"}, // scheme ignored, host case-insensitive
		{"oci://docker.io/library/x", ""},
		{"oci://ghcr.io/my-org/team:1.0", "team"},        // a tag is no path segment
		{"oci://ghcr.io/my-org/team@sha256:abc", "team"}, // nor is a digest
	}
	for _, c := range cases {
		if user, _ := s.CredentialFor(c.url); user != c.wantUser {
			t.Errorf("CredentialFor(%q) user = %q, want %q", c.url, user, c.wantUser)
		}
	}
}

func TestLoadSettings_PackageCredentialsFromCredentialsList(t *testing.T) {
	path := writeConfig(t, `
credentials:
  - match: github.com/my-org
    user: shared
    password: shared-pw
packages:
  - id: matched
    type: GIT
    url: https://github.com/my-org/a.git
  - id: explicit
    type: GIT
    url: https://github.com/my-org/b.git
    user: own
    password: own-pw
  - id: unmatched
    type: GIT
    url: https://github.com/other/c.git
`)
	settings, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}

	want := map[string][2]string{
		"matched":   {"shared", "shared-pw"},
		"explicit":  {"own", "own-pw"},
		"unmatched": {"", ""},
	}
	for id, creds := range want {
		p, _ := settings.GetPackage(id)
		if p.User != creds[0] || p.Password != creds[1] {
			t.Errorf("%s: got %q/%q, want %q/%q", id, p.User, p.Password, creds[0], creds[1])
		}
	}
}

// USER_<ID>/PASSWORD_<ID> are gone: only credentials and ${VAR} remain.
func TestLoadSettings_IgnoresUserIdEnvVariables(t *testing.T) {
	t.Setenv("USER_FOO", "u")
	t.Setenv("PASSWORD_FOO", "p")
	settings, err := LoadSettings(writeConfig(t, minimalPackage))
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if p := settings.Packages[0]; p.User != "" || p.Password != "" {
		t.Errorf("got %q/%q, want no credentials", p.User, p.Password)
	}
}

func TestLoadSettings_ExpandsEnvVariables(t *testing.T) {
	t.Setenv("XL_TEST_USER", "alice")
	t.Setenv("XL_TEST_HOST", "ghcr.io")
	t.Setenv("XL_TEST_MAX", "4")
	path := writeConfig(t, `
settings:
  maxConcurrent: ${XL_TEST_MAX}
credentials:
  - match: ${XL_TEST_HOST}/org
    user: ${XL_TEST_USER}
    password: pa$$word-${XL_TEST_USER}
packages:
  - id: foo
    type: GIT
    url: https://example.com/foo.git
workflows:
  - id: wf
    steps:
      - action: pkg:find_any
        pkg: ${parameters.pkg}
`)
	settings, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}

	c := settings.Credentials[0]
	if c.Match != "ghcr.io/org" || c.User != "alice" || c.Password != "pa$word-alice" {
		t.Errorf("credentials = %+v", c)
	}
	if settings.General.MaxConcurrent != 4 {
		t.Errorf("maxConcurrent = %d, want 4", settings.General.MaxConcurrent)
	}
	if got := settings.Workflows[0].Steps[0].Params["pkg"]; got != "${parameters.pkg}" {
		t.Errorf("workflow template = %v, want it left for the workflow engine", got)
	}
}

// Whatever the environment holds, a string setting receives it verbatim -
// even when it reads as YAML null, a number or a bool.
func TestLoadSettings_ExpandedValuesStayStrings(t *testing.T) {
	for _, value := range []string{"null", "~", "Null", "123", "true", ""} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("XL_TEST_PASSWORD", value)
			settings, err := LoadSettings(writeConfig(t, minimalPackage+`    password: ${XL_TEST_PASSWORD}
`))
			if err != nil {
				t.Fatalf("LoadSettings: %v", err)
			}
			if got := settings.Packages[0].Password; got != value {
				t.Errorf("password = %q, want %q", got, value)
			}
		})
	}
}

// Expansion must not cost the user the line numbers of their own file.
func TestLoadSettings_ErrorsNameTheLinesOfTheFile(t *testing.T) {
	t.Setenv("XL_TEST_LONG", strings.Repeat("x", 200))
	config := `# a comment the re-encoded YAML would drop

credentials:
  - match: ghcr.io/org
    password: "${XL_TEST_LONG}"


packages:
  - id: foo
    type: FS
    url: /tmp/foo
    localpath: typo
`
	_, err := LoadSettings(writeConfig(t, config))
	if err == nil || !strings.Contains(err.Error(), "line 12") {
		t.Errorf("expected the error to point at line 12, got %v", err)
	}

	_, err = LoadSettings(writeConfig(t, strings.Replace(config, "localpath: typo", "include: notalist", 1)))
	if err == nil || !strings.Contains(err.Error(), "line 12") {
		t.Errorf("expected the type error to point at line 12, got %v", err)
	}
}

func TestLoadSettings_UnsetEnvVariableIsError(t *testing.T) {
	path := writeConfig(t, `
packages:
  - id: foo
    type: GIT
    url: https://example.com/foo.git
    password: ${XL_TEST_SURELY_UNSET}
`)
	_, err := LoadSettings(path)
	if err == nil {
		t.Fatal("expected an error for an unset variable")
	}
	for _, want := range []string{"XL_TEST_SURELY_UNSET", "packages[0].password"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q should name %q", err.Error(), want)
		}
	}
}

func TestLoadSettings_Publications(t *testing.T) {
	path := writeConfig(t, `
packages:
  - id: configs
    type: GIT
    url: https://github.com/my-org/configs.git
    include: ["**/*.yml"]
publications:
  - id: bplan
    from: configs
    include: ["bplan/**"]
    exclude: ["**/*.md"]
    to: oci://ghcr.io/my-org/bplan
    tag: 1.4.0
    gitTag: true
  - id: other
    from: configs
    to: oci://ghcr.io/my-org/other
`)
	settings, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}

	bplan, _ := settings.GetPublication("bplan")
	if len(bplan.Sources) != 1 || bplan.Sources[0].From != "configs" || bplan.Tag != "1.4.0" || !bplan.GitTag || bplan.Sources[0].Exclude[0] != "**/*.md" {
		t.Errorf("bplan = %+v", bplan)
	}
	if other, _ := settings.GetPublication("other"); other.Tag != "" {
		t.Errorf("tag without a configured one = %q, want none: it has to come from --tag", other.Tag)
	}
	if p, _ := settings.GetPackage("configs"); p.Include[0] != "**/*.yml" {
		t.Errorf("package filter = %+v", p.Include)
	}
}

func TestLoadSettings_RejectsInvalidPublications(t *testing.T) {
	const packages = `
packages:
  - id: configs
    type: GIT
    url: https://github.com/my-org/configs.git
  - id: files
    type: FS
    url: /tmp/files
`
	cases := map[string]struct{ config, wantErr string }{
		"unknown from": {packages + `
publications:
  - id: a
    from: nope
    to: oci://ghcr.io/x/a
`, `"nope" not found`},
		"duplicate publication id": {packages + `
publications:
  - id: a
    from: configs
    to: oci://ghcr.io/x/a
  - id: a
    from: configs
    to: oci://ghcr.io/x/b
`, "duplicate publication id"},
		"publication id of a package": {packages + `
publications:
  - id: files
    from: configs
    to: oci://ghcr.io/x/a
`, "already the id of a package"},
		"gitTag on a non-GIT package": {packages + `
publications:
  - id: a
    from: files
    to: oci://ghcr.io/x/a
    tag: "1.0"
    gitTag: true
`, "requires at least one GIT source"},
		"gitTag with explicit latest": {packages + `
publications:
  - id: a
    from: configs
    to: oci://ghcr.io/x/a
    tag: latest
    gitTag: true
`, `"latest"`},
		"since without skipUnchanged": {packages + `
publications:
  - id: a
    from: configs
    to: oci://ghcr.io/x/a
    since: latest
`, "since only applies with skipUnchanged"},
		"tag with autoTag": {packages + `
publications:
  - id: a
    from: configs
    to: oci://ghcr.io/x/a
    autoTag: true
    tag: "1.0"
`, "tag cannot be set with autoTag"},
		"skipUnchanged with autoTag": {packages + `
publications:
  - id: a
    from: configs
    to: oci://ghcr.io/x/a
    autoTag: true
    skipUnchanged: true
`, "skipUnchanged cannot be set with autoTag"},
		"since with autoTag": {packages + `
publications:
  - id: a
    from: configs
    to: oci://ghcr.io/x/a
    autoTag: true
    since: latest
`, "since cannot be set with autoTag"},
		"missing to": {packages + `
publications:
  - id: a
    from: configs
`, "to is required"},
		"invalid glob": {packages + `
publications:
  - id: a
    from: configs
    to: oci://ghcr.io/x/a
    include: ["a/[b"]
`, "invalid glob"},
		"duplicate package id": {packages + `
  - id: files
    type: FS
    url: /tmp/other
`, "duplicate package id"},
		"filtered mirror is the target dir": {packages + `
  - id: everything
    type: FS
    url: /tmp/all
    localPath: .
    include: ["*.yml"]
`, "xtralink's state"},
		"filtered mirror holds another mirror": {packages + `
  - id: outer
    type: FS
    url: /tmp/outer
    localPath: nested
    exclude: ["*.md"]
  - id: inner
    type: FS
    url: /tmp/inner
    localPath: nested/inner
`, `mirror of package "inner"`},
		"credentials without match": {packages + `
credentials:
  - user: u
`, "match is required"},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := LoadSettings(writeConfig(t, c.config))
			if err == nil {
				t.Fatal("expected an error")
			}
			if !strings.Contains(err.Error(), c.wantErr) {
				t.Errorf("error %q should contain %q", err.Error(), c.wantErr)
			}
		})
	}
}

func TestLoadSettings_AutoTagImpliesLatestAndSkipUnchanged(t *testing.T) {
	settings, err := LoadSettings(writeConfig(t, `
packages:
  - id: configs
    type: GIT
    url: https://github.com/my-org/configs.git
publications:
  - id: plain
    from: configs
    to: oci://ghcr.io/x/plain
    autoTag: true
  - id: extra
    from: configs
    to: oci://ghcr.io/x/extra
    autoTag: true
    alsoTag: [stable, latest]
    gitTag: true
`))
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	for id, wantAlsoTag := range map[string]string{"plain": "latest", "extra": "latest,stable"} {
		p, _ := settings.GetPublication(id)
		if got := strings.Join(p.AlsoTag, ","); got != wantAlsoTag {
			t.Errorf("%s: alsoTag = %q, want %q", id, got, wantAlsoTag)
		}
		if !p.SkipUnchanged || p.Since != "latest" {
			t.Errorf("%s: skipUnchanged %v since %q, want true and latest", id, p.SkipUnchanged, p.Since)
		}
	}
}
