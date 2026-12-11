package jobs

import (
	"context"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/redis/go-redis/v9"

	"github.com/ldproxy/xtralink/lib/redisconn"
)

// sentCommands collects every command the Redis tests send, so TestMain can
// hold them against what `xtralink validate` probes: a command the queue
// starts using must be added to the probe, or validate passes a user who
// lacks the right to run it.
var sentCommands = &commandRecorder{names: map[string]bool{}}

// unprobedCommands are sent by the test helpers (ping, scan) or by go-redis
// itself on connecting (hello, client), which the connect check covers.
var unprobedCommands = []string{"ping", "scan", "hello", "client"}

func TestMain(m *testing.M) {
	code := m.Run()
	if code == 0 {
		if missing := sentCommands.notIn(slices.Concat(redisconn.ProbedCommands(), unprobedCommands)); len(missing) > 0 {
			println("commands sent but not probed by redisconn.Check:", strings.Join(missing, ", "))
			code = 1
		}
	}
	os.Exit(code)
}

type commandRecorder struct {
	mu    sync.Mutex
	names map[string]bool
}

func (r *commandRecorder) record(cmds ...redis.Cmder) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, cmd := range cmds {
		r.names[cmd.Name()] = true
	}
}

func (r *commandRecorder) notIn(known []string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var missing []string
	for name := range r.names {
		if !slices.Contains(known, name) {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	return missing
}

func (r *commandRecorder) DialHook(next redis.DialHook) redis.DialHook { return next }

func (r *commandRecorder) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		r.record(cmd)
		return next(ctx, cmd)
	}
}

func (r *commandRecorder) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		r.record(cmds...)
		return next(ctx, cmds)
	}
}

// A queue's transactions span several of its keys, which a Redis Cluster
// only allows within one hash slot: the hash tag must cover the whole
// cluster-specific part of the prefix and nothing that varies per key.
func TestRedisKeyPrefix_HashTagsTheCluster(t *testing.T) {
	if got := RedisKeyPrefix("prod"); got != "xtrasync:jobs:{prod}:" {
		t.Errorf("RedisKeyPrefix(prod) = %q", got)
	}
	b := NewRedisBackend(nil, "prod")
	for _, key := range []string{b.keyPriorities, b.keyQueue, b.keyPartial, b.keyJob, b.keyTaken, b.keyFailed, b.keyFinalized} {
		if !strings.HasPrefix(key, "xtrasync:jobs:{prod}:") {
			t.Errorf("%q is outside the queue's hash slot", key)
		}
	}
}
