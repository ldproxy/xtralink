package cli

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/app/pkg"
)

type Pkg struct {
	Pull    PullCmd    `cmd:"" help:"Synchronize packages"`
	Push    PushCmd    `cmd:"" help:"Carry the local changes of an FS/S3 package back to its remote"`
	Inspect InspectCmd `cmd:"" help:"Inspect one package and print analysis as JSON"`
	Status  StatusCmd  `cmd:"" help:"Tell whether a pull would bring new content, without pulling (exit code 2 if so)"`
}

type PullCmd struct {
	Id string `arg:"" help:"Package id" optional:""`
}

func (c *PullCmd) Run(appCtx *app.AppContext) error {
	appCtx.Logger.Info().Msg("starting synchronization")
	if err := pkg.Pull(appCtx, c.Id); err != nil {
		appCtx.Logger.Error().Err(err).Msg("pull failed")
		return err
	}
	return nil
}

type PushCmd struct {
	Id string `arg:"" help:"Package id" required:""`
}

func (c *PushCmd) Run(appCtx *app.AppContext) error {
	if err := pkg.Push(appCtx, c.Id); err != nil {
		appCtx.Logger.Error().Err(err).Str("id", c.Id).Msg("push failed")
		return err
	}
	return nil
}

type InspectCmd struct {
	Id string `arg:"" help:"Package id" required:""`
}

func (c *InspectCmd) Run(appCtx *app.AppContext) error {
	result, err := pkg.Inspect(appCtx, c.Id)
	if err != nil {
		appCtx.Logger.Error().Err(err).Str("id", c.Id).Msg("inspect failed")
		return err
	}

	raw, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return fmt.Errorf("could not encode inspect result as json: %w", err)
	}

	fmt.Println(string(raw))
	return nil
}

type StatusCmd struct {
	Id   string `arg:"" help:"Package id" optional:""`
	JSON bool   `name:"json" help:"Print the result as JSON"`

	out io.Writer
}

func (c *StatusCmd) Run(appCtx *app.AppContext) error {
	statuses, err := pkg.Status(appCtx, c.Id)
	if err != nil {
		return err
	}
	var failed []string
	pullNeeded := false
	for _, s := range statuses {
		switch s.Status {
		case pkg.StatusError:
			failed = append(failed, s.Id+": "+s.Error)
		case pkg.StatusChanged, pkg.StatusNeverPulled:
			pullNeeded = true
		}
	}
	return reportStatus(c.out, c.JSON, statuses, func(out io.Writer) {
		for _, s := range statuses {
			fmt.Fprintf(out, "%s\t%s\t%s\t%s\t%s\n", s.Id, s.Type, s.Status, s.Pulled, s.Remote)
		}
	}, failed, pullNeeded)
}
