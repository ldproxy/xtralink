package app

import (
	"reflect"
	"strings"
	"testing"
)

const sourcePackages = `
packages:
  - id: configs
    type: GIT
    url: https://github.com/my-org/configs.git
  - id: base
    type: OCI
    format: artifact
    url: oci://ghcr.io/my-org/base
  - id: plain
    type: OCI
    url: oci://ghcr.io/my-org/plain
`

func TestLoadSettings_PublicationSources(t *testing.T) {
	settings, err := LoadSettings(writeConfig(t, sourcePackages+`
publications:
  - id: merged
    to: oci://ghcr.io/my-org/merged
    tag: next
    alsoTag: [latest, " stable "]
    sources:
      - from: base
        path: ./opt/projects/
        include: [config/**]
      - from: configs
        into: www/schema
`))
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}

	merged, _ := settings.GetPublication("merged")
	want := []PublicationSource{
		{From: "base", Path: "opt/projects", Include: []string{"config/**"}},
		{From: "configs", Into: "www/schema"},
	}
	if !reflect.DeepEqual(merged.Sources, want) {
		t.Errorf("sources = %+v, want %+v", merged.Sources, want)
	}
	if !reflect.DeepEqual(merged.AlsoTag, []string{"latest", "stable"}) {
		t.Errorf("alsoTag = %q", merged.AlsoTag)
	}
}

func TestLoadSettings_FromIsShorthandForOneSource(t *testing.T) {
	settings, err := LoadSettings(writeConfig(t, sourcePackages+`
publications:
  - id: short
    from: configs
    include: ["a/**"]
    exclude: ["**/*.md"]
    to: oci://ghcr.io/my-org/short
  - id: long
    sources:
      - from: configs
        include: ["a/**"]
        exclude: ["**/*.md"]
    to: oci://ghcr.io/my-org/long
`))
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	short, _ := settings.GetPublication("short")
	long, _ := settings.GetPublication("long")
	if !reflect.DeepEqual(short.Sources, long.Sources) {
		t.Errorf("from form gives %+v, sources form %+v", short.Sources, long.Sources)
	}
	if short.From != "" || short.Include != nil || short.Exclude != nil {
		t.Errorf("the shorthand should be folded into sources, left %+v", short)
	}
}

func TestLoadSettings_PackageFormat(t *testing.T) {
	settings, err := LoadSettings(writeConfig(t, sourcePackages))
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	for id, want := range map[string]string{"base": "artifact", "plain": "xtrapkg", "configs": ""} {
		if p, _ := settings.GetPackage(id); p.Format != want {
			t.Errorf("format of %s = %q, want %q", id, p.Format, want)
		}
	}
}

func TestLoadSettings_RejectsInvalidSources(t *testing.T) {
	cases := map[string]struct{ config, wantErr string }{
		"from and sources": {sourcePackages + `
publications:
  - id: a
    from: configs
    sources: [{from: base}]
    to: oci://ghcr.io/x/a
`, "not both"},
		"include beside sources": {sourcePackages + `
publications:
  - id: a
    include: ["*"]
    sources: [{from: base}]
    to: oci://ghcr.io/x/a
`, "not both"},
		"neither from nor sources": {sourcePackages + `
publications:
  - id: a
    to: oci://ghcr.io/x/a
`, "from or sources is required"},
		"unknown package": {sourcePackages + `
publications:
  - id: a
    sources: [{from: base}, {from: nope}]
    to: oci://ghcr.io/x/a
`, `sources[1]: from: package with id "nope" not found`},
		"escaping path": {sourcePackages + `
publications:
  - id: a
    sources: [{from: base, path: "a/../../etc"}]
    to: oci://ghcr.io/x/a
`, "path"},
		"absolute path": {sourcePackages + `
publications:
  - id: a
    sources: [{from: base, path: /etc}]
    to: oci://ghcr.io/x/a
`, "must be relative"},
		"escaping into": {sourcePackages + `
publications:
  - id: a
    sources: [{from: base, into: ".."}]
    to: oci://ghcr.io/x/a
`, "into"},
		"gitTag without a GIT source": {sourcePackages + `
publications:
  - id: a
    sources: [{from: base}, {from: plain}]
    to: oci://ghcr.io/x/a
    tag: "1.0"
    gitTag: true
`, "requires at least one GIT source"},
		"empty alsoTag": {sourcePackages + `
publications:
  - id: a
    from: base
    to: oci://ghcr.io/x/a
    alsoTag: [latest, ""]
`, "alsoTag[1]: tag is empty"},
		"invalid alsoTag": {sourcePackages + `
publications:
  - id: a
    from: base
    to: oci://ghcr.io/x/a
    alsoTag: ["release candidate"]
`, "not a valid image tag"},
		"invalid tag": {sourcePackages + `
publications:
  - id: a
    from: base
    to: oci://ghcr.io/x/a
    tag: -next
`, "tag: \"-next\" is not a valid image tag"},
		"unknown key in a source": {sourcePackages + `
publications:
  - id: a
    sources: [{from: base, intoo: www}]
    to: oci://ghcr.io/x/a
`, "field intoo not found"},
		"unknown format": {`
packages:
  - id: a
    type: OCI
    format: tarball
    url: oci://ghcr.io/x/a
`, `format="tarball" is invalid`},
		"format on a GIT package": {`
packages:
  - id: a
    type: GIT
    format: image
    url: https://github.com/x/a.git
`, "only applies to OCI packages"},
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
