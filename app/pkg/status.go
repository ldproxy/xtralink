package pkg

import (
	"fmt"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/lib/drivers"
)

const (
	StatusUpToDate    = "up-to-date"
	StatusChanged     = "changed"
	StatusNeverPulled = "never-pulled"
	StatusError       = "error"
)

// PackageStatus compares the revision a package was last pulled at with
// its remote's current one.
type PackageStatus struct {
	Id     string `json:"id"`
	Type   string `json:"type"`
	Status string `json:"status"`
	Pulled string `json:"pulled,omitempty"`
	Remote string `json:"remote,omitempty"`
	Error  string `json:"error,omitempty"`
}

// Status reports, for all packages or only pkgId, whether a pull would
// bring new content. A remote that cannot be read is reported as an
// error of its package, the others are still checked.
func Status(appCtx *app.AppContext, pkgId string) ([]PackageStatus, error) {
	if appCtx.Settings == nil {
		return nil, fmt.Errorf("settings is nil")
	}
	if appCtx.Drivers == nil {
		return nil, fmt.Errorf("drivers factory is nil")
	}
	if len(appCtx.Settings.Packages) == 0 {
		return nil, fmt.Errorf("no packages configured")
	}
	if pkgId != "" && !appCtx.Settings.HasPackage(pkgId) {
		return nil, fmt.Errorf("remote with id '%s' not found", pkgId)
	}

	var statuses []PackageStatus
	for _, p := range appCtx.Settings.Packages {
		if pkgId != "" && p.Id != pkgId {
			continue
		}
		statuses = append(statuses, statusOf(appCtx.Drivers, RemoteFor(p)))
	}
	return statuses, nil
}

func statusOf(factory *drivers.Factory, remote drivers.Remote) PackageStatus {
	s := PackageStatus{Id: remote.ID, Type: remote.Type}
	fail := func(err error) PackageStatus {
		s.Status = StatusError
		s.Error = err.Error()
		return s
	}

	pulled, err := drivers.PulledRevision(remote)
	if err != nil {
		return fail(err)
	}
	s.Pulled = pulled
	current, err := factory.Revision(remote)
	if err != nil {
		return fail(err)
	}
	s.Remote = current

	switch {
	case pulled == "":
		s.Status = StatusNeverPulled
	case pulled == current:
		s.Status = StatusUpToDate
	default:
		s.Status = StatusChanged
	}
	return s
}
