// Package validate checks a loaded config beyond what loading it checks:
// the workflows against the actions they name, and every service it
// connects to (s. Run).
package validate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/app/pkg"
	"github.com/ldproxy/xtralink/app/workflows"
	"github.com/ldproxy/xtralink/lib/check"
	"github.com/ldproxy/xtralink/lib/drivers"
	"github.com/ldproxy/xtralink/lib/jobs"
	"github.com/ldproxy/xtralink/lib/lock"
	"github.com/ldproxy/xtralink/lib/redisconn"
)

type Options struct {
	// Offline skips every check that connects to something.
	Offline bool
	// Timeout bounds each connecting check on its own.
	Timeout time.Duration
}

// Run returns the results in a stable order - workflows, then the target
// directory, then each service in config order - however the connecting
// checks, which run in parallel, finish.
func Run(ctx context.Context, appCtx *app.AppContext, opts Options) []check.Result {
	results := checkDefinesSomething(appCtx.Settings)
	results = append(results, checkWorkflows(appCtx)...)
	if opts.Offline {
		return append(results, check.Skipped("connections", "all", "--offline"))
	}

	settings := appCtx.Settings
	var checks []func(context.Context) []check.Result
	checks = append(checks, func(context.Context) []check.Result {
		return []check.Result{check.FromError("targetDir", "writable", checkWritable(settings.General.TargetDir))}
	})
	if settings.General.Redis.IsConfigured() {
		checks = append(checks, func(ctx context.Context) []check.Result {
			return checkRedis(ctx, settings)
		})
	}
	if settings.General.Queue == "rpc" && settings.General.RPC.IsClient() {
		checks = append(checks, func(context.Context) []check.Result {
			return []check.Result{check.FromError("rpc "+settings.General.RPC.URL, "reachable", jobs.NewRemoteBackend(settings.General.RPC.URL).Check())}
		})
	}
	for _, p := range settings.Packages {
		checks = append(checks, func(ctx context.Context) []check.Result {
			return []check.Result{check.FromError("package "+p.Id, "reachable", appCtx.Drivers.Check(ctx, pkg.RemoteFor(p)))}
		})
	}
	for _, p := range settings.Publications {
		checks = append(checks, func(ctx context.Context) []check.Result {
			user, password := settings.CredentialFor(p.To)
			target := drivers.Remote{URL: p.To, User: user, Password: password}
			return []check.Result{check.FromError("publication "+p.Id, "push target", appCtx.Drivers.CheckPushTarget(ctx, target))}
		})
	}

	return append(results, runParallel(ctx, checks, opts.Timeout)...)
}

func runParallel(ctx context.Context, checks []func(context.Context) []check.Result, timeout time.Duration) []check.Result {
	perCheck := make([][]check.Result, len(checks))
	var wg sync.WaitGroup
	for i, run := range checks {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			perCheck[i] = run(ctx)
		})
	}
	wg.Wait()

	var results []check.Result
	for _, r := range perCheck {
		results = append(results, r...)
	}
	return results
}

// checkWorkflows runs what a workflow run checks first, which loading the
// config cannot: whether each step's action exists and its params name
// packages of the right type.
// checkDefinesSomething only warns: a config without definitions is valid,
// since commands taking everything from their arguments need none, and
// every command that does need a definition says so when run.
func checkDefinesSomething(settings *app.Settings) []check.Result {
	if len(settings.Packages) > 0 || len(settings.Publications) > 0 ||
		len(settings.Workflows) > 0 || len(settings.JobDefinitions) > 0 {
		return nil
	}
	return []check.Result{check.Warned("config", "definitions", "no packages, publications, workflows or jobs defined")}
}

func checkWorkflows(appCtx *app.AppContext) []check.Result {
	if len(appCtx.Settings.Workflows) == 0 {
		return nil
	}
	registry := workflows.NewRegistry(appCtx)
	var results []check.Result
	for _, wf := range appCtx.Settings.Workflows {
		results = append(results, check.FromError("workflow "+wf.Id, "steps", workflows.Validate(appCtx, wf, registry)))
	}
	return results
}

func checkRedis(ctx context.Context, settings *app.Settings) []check.Result {
	client := settings.General.Redis.NewClient()
	defer client.Close()

	cluster := settings.General.Cluster
	scope := redisconn.Scope{KeyPrefixes: []string{lock.KeyPrefix(cluster)}}
	if settings.General.Queue == "redis" {
		scope.KeyPrefixes = append(scope.KeyPrefixes, jobs.RedisKeyPrefix(cluster))
		scope.Channels = jobs.RedisChannels(cluster)
	}
	return redisconn.Check(ctx, client, scope)
}

// checkWritable tests the nearest directory that exists: pulling creates
// the rest.
func checkWritable(dir string) error {
	existing, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	for {
		info, err := os.Stat(existing)
		if err == nil {
			if !info.IsDir() {
				return fmt.Errorf("%s is not a directory", existing)
			}
			break
		}
		if !errors.Is(err, os.ErrNotExist) || filepath.Dir(existing) == existing {
			return err
		}
		existing = filepath.Dir(existing)
	}

	probe, err := os.CreateTemp(existing, ".xtralink-validate-*")
	if err != nil {
		return fmt.Errorf("%s is not writable: %w", existing, err)
	}
	probe.Close()
	return os.Remove(probe.Name())
}
