package cli

import (
	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/app/pkg"
)

type PublishCmd struct {
	Id     string `arg:"" help:"Publication id (default: all publications)" optional:""`
	Tag    string `help:"Image tag, instead of the configured one"`
	NoSync bool   `short:"n" help:"Publish the existing local mirrors without pulling the source packages first"`
}

func (c *PublishCmd) Run(appCtx *app.AppContext) error {
	if err := pkg.Publish(appCtx, c.Id, c.Tag, c.NoSync); err != nil {
		appCtx.Logger.Error().Err(err).Str("id", c.Id).Str("tag", c.Tag).Msg("publish failed")
		return err
	}
	return nil
}
