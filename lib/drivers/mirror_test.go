package drivers

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSyncPathMirror(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	writeTree(t, src, map[string]string{"same.txt": "same", "changed.txt": "new!", "dir/a.txt": "a"})
	symlink(t, "dir", filepath.Join(src, "alias"))
	writeTree(t, dst, map[string]string{"same.txt": "same", "changed.txt": "old!", "extra.txt": "x", "alias/z.txt": "z"})

	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(dst, "same.txt"), old, old); err != nil {
		t.Fatal(err)
	}

	if err := syncPathMirror(src, dst); err != nil {
		t.Fatalf("syncPathMirror: %v", err)
	}

	assertFiles(t, dst, "same.txt", "changed.txt", "dir/a.txt", "alias")
	if got, _ := os.ReadFile(filepath.Join(dst, "changed.txt")); string(got) != "new!" {
		t.Errorf("changed.txt = %q, want the source's content", got)
	}
	if info, _ := os.Stat(filepath.Join(dst, "same.txt")); !info.ModTime().Equal(old) {
		t.Error("an unchanged file must not be rewritten")
	}
	if link, err := os.Readlink(filepath.Join(dst, "alias")); err != nil || link != "dir" {
		t.Errorf("alias -> %q (%v), want the directory replaced by a symlink to dir", link, err)
	}
}
