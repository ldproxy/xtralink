package drivers

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFilter_Matches(t *testing.T) {
	cases := []struct {
		name   string
		filter Filter
		path   string
		want   bool
	}{
		{"empty include selects everything", Filter{}, "a/b.yml", true},
		{"include selects", Filter{Include: []string{"bplan/**"}}, "bplan/x/a.yml", true},
		{"outside include", Filter{Include: []string{"bplan/**"}}, "other/a.yml", false},
		{"single star stays in one segment", Filter{Include: []string{"*.yml"}}, "sub/a.yml", false},
		{"exclude wins over include", Filter{Include: []string{"bplan/**"}, Exclude: []string{"**/*.md"}}, "bplan/README.md", false},
		{"exclude without include", Filter{Exclude: []string{"drafts/**"}}, "drafts/a.yml", false},
		{".git is always excluded", Filter{}, ".git/HEAD", false},
		{"nested .git is always excluded", Filter{Include: []string{"**"}}, "sub/.git/config", false},
		{".xtralink is always excluded", Filter{}, ".xtralink/manifests/a.json", false},
		{"a name merely starting with .git is content", Filter{}, ".gitignore", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.filter.Matches(c.path); got != c.want {
				t.Errorf("Matches(%q) = %v, want %v", c.path, got, c.want)
			}
		})
	}
}

func TestFilter_ValidateRejectsBrokenPattern(t *testing.T) {
	if err := (Filter{Include: []string{"a/[b"}}).Validate(); err == nil {
		t.Error("expected an error for an unterminated character class")
	}
	if err := (Filter{Include: []string{"**/*.yml"}, Exclude: []string{"{a,b}/*"}}).Validate(); err != nil {
		t.Errorf("valid patterns rejected: %v", err)
	}
}

func TestPruneMirror_KeepsOnlySelectedFiles(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"keep/a.yml":   "a",
		"keep/b.md":    "b",
		"drop/c.yml":   "c",
		".git/HEAD":    "ref",
		"keep/d/e.yml": "e",
		// xtralink's own state, when a mirror holds it
		".xtralink/manifests/x.json": "{}",
	})

	if err := PruneMirror(dir, Filter{Include: []string{"keep/**"}, Exclude: []string{"**/*.md"}}); err != nil {
		t.Fatalf("PruneMirror: %v", err)
	}

	assertFiles(t, dir, "keep/a.yml", "keep/d/e.yml", ".xtralink/manifests/x.json")
	for _, gone := range []string{"drop", ".git"} {
		if _, err := os.Stat(filepath.Join(dir, gone)); !os.IsNotExist(err) {
			t.Errorf("%s should be removed, stat err = %v", gone, err)
		}
	}
}
