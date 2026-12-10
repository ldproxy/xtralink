package pkg

import "testing"

func TestSupportsSyncBack(t *testing.T) {
	cases := map[string]bool{"FS": true, "S3": true, "fs": true, "GIT": false, "OCI": false, "": false}
	for typ, want := range cases {
		if got := SupportsSyncBack(typ); got != want {
			t.Errorf("SupportsSyncBack(%q) = %v, want %v", typ, got, want)
		}
	}
}
