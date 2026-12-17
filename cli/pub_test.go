package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/lib/drivers"
	"github.com/ldproxy/xtralink/lib/drivers/registrytest"
)

func TestPubStatusCmd_PrintsALinePerPublicationAndExitsLikePkgStatus(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "a.yml"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, ".xtralink.yml")
	if err := os.WriteFile(config, []byte(`
settings:
  targetDir: `+filepath.Join(dir, "mirrors")+`
packages:
  - id: files
    type: FS
    url: `+source+`
publications:
  - id: pub
    from: files
    to: oci://`+registrytest.Start(t)+`/x/pub
    tag: "1.0"
`), 0o644); err != nil {
		t.Fatal(err)
	}
	settings, err := app.LoadSettings(config)
	if err != nil {
		t.Fatal(err)
	}
	appCtx := &app.AppContext{Logger: zerolog.Nop(), Settings: settings, Drivers: drivers.NewFactory()}
	status := func() (string, int) {
		t.Helper()
		var out strings.Builder
		err := (&PubStatusCmd{out: &out}).Run(appCtx)
		code := 0
		if err != nil {
			code = 1
			if exit, ok := err.(ExitStatus); ok {
				code = int(exit)
			}
		}
		return out.String(), code
	}

	if out, code := status(); code != 1 || !strings.HasPrefix(out, "pub\terror\t\tfiles\n") {
		t.Errorf("never pulled: %q, exit code %d; want an error line naming files, exit code 1", out, code)
	}

	if err := (&PubPushCmd{}).Run(appCtx); err != nil {
		t.Fatal(err)
	}
	if out, code := status(); code != 0 || out != "pub\tup-to-date\t1.0\t\n" {
		t.Errorf("after pub push: %q, exit code %d; want up-to-date at 1.0, exit code 0", out, code)
	}

	if err := os.WriteFile(filepath.Join(source, "b.yml"), []byte("b"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, code := status(); code != 2 || out != "pub\tup-to-date\t1.0\tfiles\n" {
		t.Errorf("source changed: %q, exit code %d; want files outdated, exit code 2", out, code)
	}
}
