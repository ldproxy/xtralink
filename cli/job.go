package cli

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/app/jobs"
	"github.com/ldproxy/xtralink/model"
)

type Job struct {
	Push    JobPushCmd    `cmd:"" help:"Create a new job"`
	Status  JobStatusCmd  `cmd:"" help:"Print status/progress of a job"`
	Get     JobGetCmd     `cmd:"" help:"Print full details of a job as JSON"`
	List    JobListCmd    `cmd:"" help:"List all jobs"`
	Process JobProcessCmd `cmd:"" help:"Run the job runner for one PartialJob kind (or \"*\" for all) until stopped"`
	State   JobStateCmd   `cmd:"" help:"Show or reset what an exclusive kind carries from one job to the next"`
	Kind    JobKindCmd    `cmd:"" help:"Show what the processors of a kind registered in the queue"`
}

type JobPushCmd struct {
	Kind     string `arg:"" help:"Job kind"`
	Inputs   string `help:"Inputs as JSON" default:""`
	Label    string `help:"Human readable label"`
	Priority int    `help:"Priority, higher runs first" default:"1000"`
}

func (c *JobPushCmd) Run(appCtx *app.AppContext) error {
	if err := queueOutlivesProcess(appCtx.Settings); err != nil {
		appCtx.Logger.Error().Err(err).Str("kind", c.Kind).Msg("push failed")
		return err
	}

	inputs, err := jobs.ParseInputs(c.Inputs)
	if err != nil {
		appCtx.Logger.Error().Err(err).Str("kind", c.Kind).Msg("invalid --inputs")
		return err
	}

	job, err := jobs.Push(appCtx, jobs.PushRequest{
		JobConfiguration: model.JobConfiguration{
			Kind:     c.Kind,
			Label:    c.Label,
			Priority: c.Priority,
			Inputs:   inputs,
		},
	})
	if err != nil {
		appCtx.Logger.Error().Err(err).Str("kind", c.Kind).Msg("push failed")
		return err
	}

	fmt.Printf("%s\t%s\n", job.Id, job.Status)
	return nil
}

// queueOutlivesProcess refuses a queue this process owns in memory: a Job
// pushed onto it would vanish when the command exits, before anything
// could take it.
func queueOutlivesProcess(settings *app.Settings) error {
	if settings == nil || settings.General.Queue == "" || settings.General.Queue == "local" {
		return errors.New("job push: jobs can only be pushed to a redis or rpc queue; a local queue lives only inside one process")
	}
	if settings.General.Queue == "rpc" && !settings.General.RPC.IsClient() {
		return errors.New("job push: settings.rpc.url is required; without it this process would own the rpc queue itself, and it lives only inside one process")
	}
	return nil
}

type JobStatusCmd struct {
	Id string `arg:"" help:"Job id"`
}

func (c *JobStatusCmd) Run(appCtx *app.AppContext) error {
	status, err := jobs.Status(appCtx, c.Id)
	if err != nil {
		appCtx.Logger.Error().Err(err).Str("id", c.Id).Msg("status failed")
		return err
	}

	fmt.Printf("%s\t%d%%\t%s\n", status.Status, status.Percent, status.Message)
	return nil
}

type JobGetCmd struct {
	Id string `arg:"" help:"Job id"`
}

func (c *JobGetCmd) Run(appCtx *app.AppContext) error {
	job, err := jobs.Get(appCtx, c.Id)
	if err != nil {
		appCtx.Logger.Error().Err(err).Str("id", c.Id).Msg("get failed")
		return err
	}

	raw, err := json.MarshalIndent(job, "", "  ")
	if err != nil {
		return fmt.Errorf("could not encode job as json: %w", err)
	}

	fmt.Println(string(raw))
	return nil
}

type JobListCmd struct{}

func (c *JobListCmd) Run(appCtx *app.AppContext) error {
	views, err := jobs.List(appCtx)
	if err != nil {
		appCtx.Logger.Error().Err(err).Msg("list failed")
		return err
	}

	for _, v := range views {
		fmt.Printf("%s\t%s\t%s\t%d%%\n", v.ID, v.Type, v.Status, v.Percent)
	}
	return nil
}

type JobStateCmd struct {
	Get   JobStateGetCmd   `cmd:"" help:"Print the run state of an exclusive kind as JSON (null if there is none)"`
	Reset JobStateResetCmd `cmd:"" help:"Forget the run state of an exclusive kind"`
}

type JobStateGetCmd struct {
	Kind string `arg:"" help:"Job kind"`
}

func (c *JobStateGetCmd) Run(appCtx *app.AppContext) error {
	state, err := jobs.GetState(appCtx, c.Kind)
	if err != nil {
		appCtx.Logger.Error().Err(err).Str("kind", c.Kind).Msg("state get failed")
		return err
	}

	raw, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return fmt.Errorf("could not encode run state as json: %w", err)
	}

	fmt.Println(string(raw))
	return nil
}

type JobStateResetCmd struct {
	Kind string `arg:"" help:"Job kind"`
}

func (c *JobStateResetCmd) Run(appCtx *app.AppContext) error {
	if err := jobs.ResetState(appCtx, c.Kind); err != nil {
		appCtx.Logger.Error().Err(err).Str("kind", c.Kind).Msg("state reset failed")
		return err
	}
	return nil
}

type JobKindCmd struct {
	Get  JobKindGetCmd  `cmd:"" help:"Print the registered defaults of a kind as JSON (null if no processor has registered it)"`
	List JobKindListCmd `cmd:"" help:"List every registered kind: partials, exclusive, onConflict, carryOutputs, exclusiveKey"`
}

type JobKindListCmd struct{}

func (c *JobKindListCmd) Run(appCtx *app.AppContext) error {
	views, err := jobs.ListKinds(appCtx)
	if err != nil {
		appCtx.Logger.Error().Err(err).Msg("kind list failed")
		return err
	}

	for _, v := range views {
		fmt.Printf("%s\t%s\t%s\t%s\t%s\t%s\n", v.Kind, v.Partials, v.Exclusive, v.OnConflict, v.CarryOutputs, v.ExclusiveKey)
	}
	return nil
}

type JobKindGetCmd struct {
	Kind string `arg:"" help:"Job kind"`
}

func (c *JobKindGetCmd) Run(appCtx *app.AppContext) error {
	defaults, err := jobs.GetKind(appCtx, c.Kind)
	if err != nil {
		appCtx.Logger.Error().Err(err).Str("kind", c.Kind).Msg("kind get failed")
		return err
	}

	raw, err := json.MarshalIndent(defaults, "", "  ")
	if err != nil {
		return fmt.Errorf("could not encode registered defaults as json: %w", err)
	}

	fmt.Println(string(raw))
	return nil
}
