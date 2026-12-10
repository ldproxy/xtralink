package drivers

import (
	"os"
	"path/filepath"
	"testing"

	rt "github.com/ldproxy/xtralink/lib/drivers/registrytest"
)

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
