package main

import (
	"errors"
	"os"

	"github.com/alecthomas/kong"
	"github.com/joho/godotenv"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/cli"
)

const (
	// Name is the name of the application.
	Name = "xtralink"
	// Description is the description of the application.
	Description = "A glue tool for distributed applications"
)

var gitTag string
var gitSha string
var gitBranch = "unknown"

func version() string {
	if len(gitTag) > 0 {
		return gitTag
	} else if len(gitSha) > 0 {
		return gitBranch + "-" + gitSha
	}

	return "DEV"
}

func main() {
	version := version()
	commands := cli.CLI{}

	ctx := kong.Parse(&commands,
		kong.Name(Name),
		kong.Description(Description),
		kong.UsageOnError(),
		kong.ConfigureHelp(kong.HelpOptions{
			Compact:             true,
			FlagsLast:           true,
			NoExpandSubcommands: false,
		}),
		kong.Vars{
			"version": version,
		})

	ctx.Bind(&commands.Globals)

	initialize(ctx, commands.Config, commands.Verbose, version)

	err := ctx.Run()

	var status cli.ExitStatus
	if errors.As(err, &status) {
		os.Exit(int(status))
	}
	ctx.FatalIfErrorf(err)
}

func initialize(ctx *kong.Context, config string, verbosity uint, version string) {
	godotenv.Load()

	load := func() (*app.AppContext, error) {
		settings, err := app.LoadSettings(config)
		if err != nil {
			return nil, err
		}
		return app.NewAppContext(Name, version, verbosity, settings), nil
	}
	ctx.Bind(cli.AppLoader(load))
	if ctx.Command() == "validate" {
		return
	}

	appCtx, err := load()
	ctx.FatalIfErrorf(err)
	ctx.Bind(appCtx)
}
