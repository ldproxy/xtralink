package cli

import (
	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/app/pkg"
)

type PublishCmd struct {
	Id            string   `arg:"" help:"Publication id (default: all publications)" optional:""`
	Tag           string   `help:"Image tag, instead of the configured one"`
	AlsoTag       []string `help:"Another tag for the image, instead of the configured alsoTag list (repeatable)"`
	NoSync        bool     `short:"n" help:"Publish the existing local mirrors without pulling the source packages first"`
	SkipUnchanged bool     `help:"Push nothing when the content equals what the image under --since was published with"`
	Since         string   `help:"Tag to compare with for --skip-unchanged (default: the tag being published)"`
}

func (c *PublishCmd) Run(appCtx *app.AppContext) error {
	err := pkg.Publish(appCtx, pkg.PublishOptions{
		Id:            c.Id,
		Tag:           c.Tag,
		AlsoTags:      c.AlsoTag,
		NoSync:        c.NoSync,
		SkipUnchanged: c.SkipUnchanged,
		Since:         c.Since,
	})
	if err != nil {
		appCtx.Logger.Error().Err(err).Str("id", c.Id).Str("tag", c.Tag).Msg("publish failed")
		return err
	}
	return nil
}
