package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"text/tabwriter"
	"time"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/app/validate"
	"github.com/ldproxy/xtralink/lib/check"
)

// AppLoader loads the config and builds the AppContext from it. Every other
// command gets the AppContext ready-made; validate loads it itself, so that
// a config that does not load is reported like any other failed check.
type AppLoader func() (*app.AppContext, error)

type ValidateCmd struct {
	Offline bool          `help:"Only check the config itself, connect to nothing"`
	Timeout time.Duration `default:"10s" help:"Time each connection check may take"`
	JSON    bool          `name:"json" help:"Print the results as JSON"`
	Strict  bool          `help:"Fail on warnings too"`
}

func (c *ValidateCmd) Run(globals *Globals, load AppLoader) error {
	results := []check.Result{}
	appCtx, err := load()
	if err != nil {
		results = append(results, check.Failed("config", "load", err))
	} else {
		results = append(results, check.Passed("config", "load", globals.Config))
		results = append(results, validate.Run(context.Background(), appCtx, validate.Options{Offline: c.Offline, Timeout: c.Timeout})...)
	}

	if c.JSON {
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(results); err != nil {
			return err
		}
	} else {
		printResults(results)
	}

	failed, warned := count(results)
	switch {
	case failed > 0:
		return fmt.Errorf("validation failed: %d failed, %d warnings", failed, warned)
	case c.Strict && warned > 0:
		return fmt.Errorf("validation failed: %d warnings (--strict)", warned)
	}
	return nil
}

var marks = map[check.Status]string{check.OK: "✓", check.Warn: "!", check.Fail: "✗", check.Skip: "–"}

func printResults(results []check.Result) {
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	defer w.Flush()
	previousService := ""
	for _, r := range results {
		service := r.Service
		if service == previousService {
			service = ""
		}
		previousService = r.Service
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", marks[r.Status], service, r.Name, r.Detail)
	}
}

func count(results []check.Result) (failed, warned int) {
	for _, r := range results {
		switch r.Status {
		case check.Fail:
			failed++
		case check.Warn:
			warned++
		}
	}
	return failed, warned
}
