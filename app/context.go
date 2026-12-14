package app

import (
	"io"
	"os"
	"strings"
	"time"

	"github.com/ldproxy/xtralink/lib/drivers"
	"github.com/ldproxy/xtralink/lib/jobs"
	"github.com/ldproxy/xtralink/lib/lock"
	"github.com/ldproxy/xtralink/lib/redisconn"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
)

// AppContext will hold all dependencies for your application.
type AppContext struct {
	zerolog.Logger

	Version  string
	Dev      bool
	Settings *Settings

	Drivers *drivers.Factory
	Jobs    jobs.Backend
	Locks   lock.Locker
}

// NewAppContext returns an initialized context.
func NewAppContext(name string, version string, verbosity uint, settings *Settings) *AppContext {
	isDev := version == "DEV"

	logLevel := zerolog.InfoLevel
	if isDev || verbosity == 1 {
		logLevel = zerolog.DebugLevel
	}
	if verbosity >= 2 {
		logLevel = zerolog.TraceLevel
	}
	if raw := strings.TrimSpace(os.Getenv("LOG_LEVEL")); raw != "" {
		if parsed, err := zerolog.ParseLevel(strings.ToLower(raw)); err == nil {
			logLevel = parsed
		}
	}

	var logger zerolog.Logger
	var out io.Writer = zerolog.ConsoleWriter{Out: os.Stderr, TimeFormat: time.RFC3339}

	if isDev {
		logger = zerolog.New(out).Level(logLevel).With().Timestamp().Caller().Logger()
	} else {
		zerolog.TimeFieldFormat = zerolog.TimeFormatUnixMs
		logger = zerolog.New(os.Stderr).Level(logLevel).With().Timestamp().Logger()
	}

	c := AppContext{
		Logger:   logger,
		Version:  version,
		Dev:      isDev,
		Settings: settings,
		Drivers:  drivers.NewFactoryWithLogger(logger),
	}
	var redisClient redis.UniversalClient
	if settings != nil && settings.General.Redis.IsConfigured() {
		redisClient = settings.General.Redis.NewClient()
		warnIfClusterDefaults(logger, settings.General)
	}
	c.Jobs = newJobsBackend(settings, redisClient, logger.With().Str("component", "jobs").Logger())
	c.Locks = newLocker(settings, redisClient)

	return &c
}

// warnIfClusterDefaults says when the cluster falls back to the hostname,
// since processes on different hosts then silently stop sharing state.
func warnIfClusterDefaults(logger zerolog.Logger, general GeneralConfig) {
	if general.Cluster != "" {
		return
	}
	cluster := redisconn.DefaultCluster()
	logger.Warn().Str("cluster", cluster).Msgf("settings.cluster is not set, so it defaults to the hostname %s; processes on other hosts won't share jobs or locks", cluster)
}

// newJobsBackend picks the job queue backend from Settings.General.Queue -
// "redis" works through redisClient, built from Settings.General.Redis and
// shared with the lock, "rpc" in client mode connects to
// Settings.General.RPC.URL, anything else (including a zero-value Settings
// that never went through LoadSettings, e.g. in tests) defaults to the
// in-memory backend, matching JobsConfiguration's own "LOCAL" default.
func newJobsBackend(settings *Settings, redisClient redis.UniversalClient, logger zerolog.Logger) jobs.Backend {
	if settings != nil && settings.General.Queue == "rpc" && settings.General.RPC.IsClient() {
		return jobs.NewRemoteBackend(settings.General.RPC.URL)
	}
	if settings != nil && strings.EqualFold(settings.General.Queue, "redis") {
		backend := jobs.NewRedisBackend(redisClient, settings.General.Cluster)
		backend.Logger = logger
		return backend
	}
	backend := jobs.NewMemoryBackend()
	backend.Logger = logger
	return backend
}

// newLocker only returns a real distributed lock if Redis is actually
// configured - without it, there is by definition only one process to
// coordinate, so a NoopLocker is both correct and avoids depending on a
// Redis that was never set up.
func newLocker(settings *Settings, redisClient redis.UniversalClient) lock.Locker {
	if redisClient != nil {
		return lock.NewRedisLocker(redisClient, settings.General.Cluster)
	}
	return lock.NoopLocker{}
}
