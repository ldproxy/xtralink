package pkg

import (
	"fmt"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/lib/drivers"
)

// Pull processes all configured remotes.
func Pull(appCtx *app.AppContext, pkgId string) error {
	if appCtx.Settings == nil {
		return fmt.Errorf("settings is nil")
	}
	if appCtx.Drivers == nil {
		return fmt.Errorf("drivers factory is nil")
	}
	if len(appCtx.Settings.Packages) == 0 {
		return fmt.Errorf("no packages configured")
	}
	if pkgId != "" && !appCtx.Settings.HasPackage(pkgId) {
		return fmt.Errorf("remote with id '%s' not found", pkgId)
	}

	for i, r := range appCtx.Settings.Packages {
		if pkgId != "" && r.Id != pkgId {
			continue
		}

		appCtx.Logger.Info().
			Int("remote_index", i).
			Str("type", r.Type).
			Str("url", r.URL).
			Str("path", r.Path).
			Str("target", r.ResolvedLocalPath).
			Msg("processing remote")

		driver, err := appCtx.Drivers.For(r.Type)
		if err != nil {
			return fmt.Errorf("remote[%d] driver resolution failed: %w", i, err)
		}

		remote := RemoteFor(r)
		// Read before the sync, so content that lands during it counts
		// as a change next time instead of being taken as pulled.
		revision, err := driver.Revision(remote)
		if err != nil {
			return fmt.Errorf("remote[%d] revision failed: %w", i, err)
		}
		if err := driver.Sync(remote); err != nil {
			return fmt.Errorf("remote[%d] fetch failed: %w", i, err)
		}
		if !remote.Filter.IsEmpty() {
			if err := drivers.PruneMirror(remote.ResolvedLocalPath, remote.Filter); err != nil {
				return fmt.Errorf("remote[%d]: %w", i, err)
			}
		}
		if err := drivers.RecordManifest(remote); err != nil {
			return fmt.Errorf("remote[%d]: %w", i, err)
		}
		if err := drivers.RecordRevision(remote, revision); err != nil {
			return fmt.Errorf("remote[%d]: %w", i, err)
		}
	}

	return nil
}

// RemoteFor builds the lib/drivers.Remote for a configured Package - shared
// by Pull, Push and Publish.
func RemoteFor(p app.Package) drivers.Remote {
	return drivers.Remote{
		Type:              p.Type,
		ID:                p.Id,
		URL:               p.URL,
		Tag:               p.Tag,
		User:              p.User,
		Password:          p.Password,
		Path:              p.Path,
		Format:            p.Format,
		ResolvedLocalPath: p.ResolvedLocalPath,
		ManifestPath:      p.ResolvedManifestPath,
		Filter:            p.Filter(),
	}
}
