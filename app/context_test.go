package app

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/ldproxy/xtralink/lib/jobs"
	"github.com/ldproxy/xtralink/lib/lock"
	"github.com/ldproxy/xtralink/lib/redisconn"
	"github.com/rs/zerolog"
)

func TestNewJobsBackend_DefaultsToMemory(t *testing.T) {
	if _, ok := newJobsBackend(&Settings{}, nil, zerolog.Nop()).(*jobs.MemoryBackend); !ok {
		t.Errorf("expected a *jobs.MemoryBackend for a zero-value Settings")
	}
	if _, ok := newJobsBackend(nil, nil, zerolog.Nop()).(*jobs.MemoryBackend); !ok {
		t.Errorf("expected a *jobs.MemoryBackend for nil Settings")
	}
}

func TestNewJobsBackend_LocalQueueUsesMemory(t *testing.T) {
	settings := &Settings{General: GeneralConfig{Queue: "local"}}
	if _, ok := newJobsBackend(settings, nil, zerolog.Nop()).(*jobs.MemoryBackend); !ok {
		t.Errorf("expected a *jobs.MemoryBackend for queue=local")
	}
}

func TestNewJobsBackend_RedisQueueUsesRedisBackend(t *testing.T) {
	settings := &Settings{General: GeneralConfig{Queue: "REDIS", Redis: redisconn.Config{Nodes: []string{"localhost:6379"}}}}
	if _, ok := newJobsBackend(settings, settings.General.Redis.NewClient(), zerolog.Nop()).(*jobs.RedisBackend); !ok {
		t.Errorf("expected a *jobs.RedisBackend for queue=REDIS (case-insensitive)")
	}
}

func TestNewLocker_NoRedisClientUsesNoop(t *testing.T) {
	if _, ok := newLocker(&Settings{}, nil).(lock.NoopLocker); !ok {
		t.Errorf("expected a lock.NoopLocker when no settings.redis are configured")
	}
	if _, ok := newLocker(nil, nil).(lock.NoopLocker); !ok {
		t.Errorf("expected a lock.NoopLocker for nil Settings")
	}
}

func TestNewLocker_RedisClientUsesRedisLocker(t *testing.T) {
	settings := &Settings{General: GeneralConfig{Redis: redisconn.Config{Nodes: []string{"localhost:6379"}}}}
	if _, ok := newLocker(settings, settings.General.Redis.NewClient()).(*lock.RedisLocker); !ok {
		t.Errorf("expected a *lock.RedisLocker when settings.redis is configured")
	}
}

// Logs go to stderr: stdout is for command output that scripts read, like
// the versions publish prints.
func TestNewAppContext_LogsToStderr(t *testing.T) {
	for _, version := range []string{"1.0.0", "DEV"} {
		t.Run(version, func(t *testing.T) {
			stdout, stderr := captureStdStreams(t, func() {
				NewAppContext("xtralink", version, 0, &Settings{}).Logger.Info().Msg("a log line")
			})
			if strings.Contains(stdout, "a log line") || !strings.Contains(stderr, "a log line") {
				t.Errorf("stdout %q, stderr %q: the log line belongs on stderr only", stdout, stderr)
			}
		})
	}
}

func captureStdStreams(t *testing.T, run func()) (stdout, stderr string) {
	t.Helper()
	dir := t.TempDir()
	out, err := os.Create(dir + "/stdout")
	if err != nil {
		t.Fatal(err)
	}
	errOut, err := os.Create(dir + "/stderr")
	if err != nil {
		t.Fatal(err)
	}
	realStdout, realStderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = out, errOut
	defer func() { os.Stdout, os.Stderr = realStdout, realStderr }()
	run()
	outBytes, _ := os.ReadFile(out.Name())
	errBytes, _ := os.ReadFile(errOut.Name())
	return string(outBytes), string(errBytes)
}

func TestWarnIfClusterDefaults_NamesTheHostname(t *testing.T) {
	var logged bytes.Buffer
	warnIfClusterDefaults(zerolog.New(&logged), GeneralConfig{})

	want := "settings.cluster is not set, so it defaults to the hostname " + redisconn.DefaultCluster() + "; processes on other hosts won't share jobs or locks"
	if !strings.Contains(logged.String(), want) || !strings.Contains(logged.String(), `"level":"warn"`) {
		t.Errorf("logged %q, want a warning %q", logged.String(), want)
	}
}

func TestWarnIfClusterDefaults_SilentWithACluster(t *testing.T) {
	var logged bytes.Buffer
	warnIfClusterDefaults(zerolog.New(&logged), GeneralConfig{Cluster: "prod"})

	if logged.Len() != 0 {
		t.Errorf("logged %q, want nothing when settings.cluster is set", logged.String())
	}
}
