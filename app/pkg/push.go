package pkg

import (
	"fmt"
	"os"
	"strings"

	"github.com/ldproxy/xtralink/app"
)

// Push carries a package's local changes back to its own remote in place
// (SyncBack) - only FS/S3 support it. It is both the CLI's "pkg push" and
// the workflow action "pkg:push".
//
// What changed is decided against the manifest recorded by the last pull or
// push (s. drivers.Manifest): new and modified files are uploaded, and only
// files that were pulled and have since been removed locally are deleted.
// Whatever reached the remote after the pull is left alone, and a local
// copy that was never pulled only adds its files.
//
// The local copy must exist, though: a push of a package that was never
// pulled or filled is a mistake.
func Push(appCtx *app.AppContext, pkgId string) error {
	p, err := appCtx.Settings.GetPackage(pkgId)
	if err != nil {
		return err
	}
	if !SupportsSyncBack(p.Type) {
		return fmt.Errorf("pkg:push only supports FS/S3 packages, got %s(%s)", pkgId, p.Type)
	}
	if err := RequireLocalMirror(p); err != nil {
		return fmt.Errorf("pkg:push: %w", err)
	}

	driver, err := appCtx.Drivers.SyncBackFor(p.Type)
	if err != nil {
		return err
	}
	if err := driver.SyncBack(RemoteFor(*p)); err != nil {
		return fmt.Errorf("pkg:push: could not sync %q back: %w", pkgId, err)
	}
	return nil
}

// SupportsSyncBack reports whether pkgType may be used as a package that is
// synced back to its remote (pkg:mv_file's from/to, pkg:push's pkg) - only
// FS and S3 have a SyncBack implementation; GIT and OCI are a deliberate
// non-goal, not a gap (s. lib/drivers/driver.go's SyncBackDriver doc
// comment). Exported so app/workflows.Validate can reject a GIT/OCI
// reference before a workflow ever runs, not just when the action itself
// hits it.
func SupportsSyncBack(pkgType string) bool {
	switch strings.ToUpper(strings.TrimSpace(pkgType)) {
	case "FS", "S3":
		return true
	default:
		return false
	}
}

// RequireLocalMirror insists that p's local mirror already exists, i.e.
// that the workflow pulled the package in an earlier step.
//
// No action pulls implicitly - a workflow says what it does - and that
// makes an absent mirror something to refuse rather than work around. A
// find over a directory that was never pulled would report zero matches
// and halt the workflow as a success, and a push from one would mirror
// nothing back over a populated remote. Both are worse than stopping here
// with an error that names the missing step.
//
// Call it after any check on the package's configuration (s.
// SupportsSyncBack): a package that could never work belongs in an error
// about the workflow, not one about how far it got.
func RequireLocalMirror(p *app.Package) error {
	info, err := os.Stat(p.ResolvedLocalPath)
	if os.IsNotExist(err) {
		return fmt.Errorf("package %q has no local mirror at %s yet - pull it first (pkg:pull in a workflow, pkg pull on the command line)",
			p.Id, p.ResolvedLocalPath)
	}
	if err != nil {
		return fmt.Errorf("could not read the local mirror of package %q: %w", p.Id, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("the local mirror of package %q is not a directory: %s", p.Id, p.ResolvedLocalPath)
	}

	return nil
}
