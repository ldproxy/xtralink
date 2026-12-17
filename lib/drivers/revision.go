package drivers

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Revision returns remote's current revision, s. SyncDriver.Revision.
func (f *Factory) Revision(remote Remote) (string, error) {
	driver, err := f.For(remote.Type)
	if err != nil {
		return "", err
	}
	return driver.Revision(remote)
}

// revisionPath is where a pull records the revision it synced, next to the
// package's manifest.
func revisionPath(remote Remote) string {
	return filepath.Join(filepath.Dir(remote.ManifestPath), remote.ID+".revision")
}

// RecordRevision stores the revision a pull of remote synced. It does
// nothing for a remote without a ManifestPath.
func RecordRevision(remote Remote, revision string) error {
	if remote.ManifestPath == "" {
		return nil
	}
	path := revisionPath(remote)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(revision), 0o644); err != nil {
		return fmt.Errorf("could not record the pulled revision of package %q: %w", remote.ID, err)
	}
	return nil
}

// PulledRevision is the revision the last pull of remote recorded, "" if
// none was.
func PulledRevision(remote Remote) (string, error) {
	if remote.ManifestPath == "" {
		return "", nil
	}
	raw, err := os.ReadFile(revisionPath(remote))
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("could not read the pulled revision of package %q: %w", remote.ID, err)
	}
	return strings.TrimSpace(string(raw)), nil
}
