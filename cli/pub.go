package cli

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/app/pkg"
)

type Pub struct {
	Push   PubPushCmd   `cmd:"" help:"Build publications from packages and push them as OCI images"`
	Status PubStatusCmd `cmd:"" help:"Tell whether pub push would publish something new, without pulling or pushing (exit code 2 if so)"`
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

type PubStatusCmd struct {
	Id    string `arg:"" help:"Publication id (default: all publications)" optional:""`
	Since string `help:"Tag to compare with (default: the configured since, else tag; latest with autoTag)"`
	JSON  bool   `name:"json" help:"Print the result as JSON"`

	out io.Writer
}

func (c *PubStatusCmd) Run(appCtx *app.AppContext) error {
	statuses, err := pkg.PublicationStatuses(appCtx, c.Id, c.Since)
	if err != nil {
		return err
	}
	var failed []string
	pushNeeded := false
	for _, s := range statuses {
		if s.Status == pkg.StatusError {
			failed = append(failed, s.Id+": "+s.Error)
		}
		pushNeeded = pushNeeded || s.NeedsPush()
	}
	return reportStatus(c.out, c.JSON, statuses, func(out io.Writer) {
		for _, s := range statuses {
			fmt.Fprintf(out, "%s\t%s\t%s\t%s\n", s.Id, s.Status, s.Version, strings.Join(s.OutdatedSources, ","))
		}
	}, failed, pushNeeded)
}
