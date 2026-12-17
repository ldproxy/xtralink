package cli

import (
	"os"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/app/pkg"
)

type Pub struct {
	Push PubPushCmd `cmd:"" help:"Build publications from packages and push them as OCI images"`
}

type PubPushCmd struct {
	Id            string   `arg:"" help:"Publication id (default: all publications)" optional:""`
	Tag           string   `help:"Image tag, instead of the configured one (not with autoTag)"`
	AlsoTag       []string `help:"Another tag for the image, instead of the configured alsoTag list; autoTag keeps latest (repeatable)"`
	NoSync        bool     `short:"n" help:"Publish the existing local mirrors without pulling the source packages first"`
	SkipUnchanged bool     `help:"Push nothing when the content equals what the image under --since was published with (not with autoTag)"`
	Since         string   `help:"Tag to compare with for --skip-unchanged (default: the tag being published; not with autoTag)"`
	DryRun        bool     `help:"Check everything but push nothing; print whether each publication would be pushed or skipped"`
}

func (c *PubPushCmd) Run(appCtx *app.AppContext) error {
	err := pkg.Publish(appCtx, pkg.PublishOptions{
		Id:            c.Id,
		Tag:           c.Tag,
		AlsoTags:      c.AlsoTag,
		NoSync:        c.NoSync,
		SkipUnchanged: c.SkipUnchanged,
		Since:         c.Since,
		DryRun:        c.DryRun,
		Stdout:        os.Stdout,
	})
	if err != nil {
		appCtx.Logger.Error().Err(err).Str("id", c.Id).Str("tag", c.Tag).Msg("pub push failed")
		return err
	}
	return nil
}
