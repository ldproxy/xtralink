package drivers

import (
	"os"
	"path/filepath"
	"testing"

	rt "github.com/ldproxy/xtralink/lib/drivers/registrytest"
)

func TestTarUnpacker_AppliesTheArchivesPermissions(t *testing.T) {
	base := t.TempDir()
	archive := filepath.Join(base, "layer.tar")
	content := rt.Tar(t,
		rt.TarEntry{Name: "bin", Dir: true, Mode: 0o750},
		rt.TarEntry{Name: "bin/tool", Content: "#!/bin/sh", Mode: 0o755},
		rt.TarEntry{Name: "bin/private", Content: "secret", Mode: 0o600},
		rt.TarEntry{Name: "bin/alias", HardLink: "bin/tool"},
	)
	if err := os.WriteFile(archive, content, 0o644); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "root")
	unpacker, err := newTarUnpacker(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := forEachTarEntry(archive, unpacker.unpack); err != nil {
		t.Fatalf("unpack: %v", err)
	}

	for name, want := range map[string]os.FileMode{"bin": 0o750, "bin/tool": 0o755, "bin/private": 0o600, "bin/alias": 0o755} {
		info, err := os.Stat(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s has mode %o, want %o", name, got, want)
		}
	}
}

// Whether an escaping archive is refused or defused, nothing may land next
// to the root it is unpacked into.
func TestTarUnpacker_NeverWritesOutsideRoot(t *testing.T) {
	cases := map[string][]rt.TarEntry{
		"link to a link to root, then up": {
			{Name: "a", Link: "."},
			{Name: "x", Dir: true},
			{Name: "b", Link: "a/x/../.."},
			rt.File("b/evil", "x"),
		},
		"link up through a link to root": {
			{Name: "here", Link: "."},
			{Name: "here/up", Link: "../"},
			rt.File("here/up/evil", "x"),
		},
		"absolute link": {
			{Name: "abs", Link: "/"},
			rt.File("abs/evil", "x"),
		},
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			archive := filepath.Join(base, "layer.tar")
			if err := os.WriteFile(archive, rt.Tar(t, entries...), 0o644); err != nil {
				t.Fatal(err)
			}
			unpacker, err := newTarUnpacker(filepath.Join(base, "root"))
			if err != nil {
				t.Fatal(err)
			}
			_ = forEachTarEntry(archive, unpacker.unpack)

			if _, err := os.Lstat(filepath.Join(base, "evil")); err == nil {
				t.Error("an entry was written outside the root")
			}
		})
	}
}
