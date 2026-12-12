package redisconn

import (
	"bufio"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/ldproxy/xtralink/lib/check"
)

const service = "redis"

// minVersion is the oldest Redis that has every command xtralink uses:
// sharded pub/sub came with 7.0.
var minVersion = [3]int{7, 0, 0}

var jsonCommands = []string{"JSON.SET", "JSON.GET", "JSON.DEL", "JSON.ARRAPPEND", "JSON.NUMINCRBY"}

// Scope is where xtralink keeps its state: the probe of the access check
// writes below each key prefix and publishes to each channel, so that ACL
// key (~) and channel (&) patterns are tested as they apply.
type Scope struct {
	KeyPrefixes []string
	Channels    []string
}

// Check connects, then checks the server version and modules, the eviction
// policy, and whether the user may run every command xtralink uses on its
// keys and channels. Nothing after a failed connect is run.
func Check(ctx context.Context, client redis.UniversalClient, scope Scope) []check.Result {
	if err := connect(ctx, client); err != nil {
		err = describeConnectError(err, usesTLS(client))
		return []check.Result{
			check.Failed(service, "connect", err),
			check.Skipped(service, "server", "not connected"),
			check.Skipped(service, "access", "not connected"),
		}
	}

	results := []check.Result{check.Passed(service, "connect", "")}
	results = append(results, checkServer(ctx, client)...)
	results = append(results, checkJSON(ctx, client))
	results = append(results, checkEviction(ctx, client))
	results = append(results, checkAccess(ctx, client, scope))
	return results
}

func connect(ctx context.Context, client redis.UniversalClient) error {
	cluster, isCluster := client.(*redis.ClusterClient)
	if !isCluster {
		if err := client.Ping(ctx).Err(); err != nil {
			return err
		}
		return refuseClusterNode(ctx, client)
	}

	info, err := cluster.ClusterInfo(ctx).Result()
	if err != nil {
		return err
	}
	if state := infoField(info, "cluster_state"); state != "ok" {
		return fmt.Errorf("cluster_state is %q, not ok", state)
	}
	return cluster.ForEachShard(ctx, func(ctx context.Context, shard *redis.Client) error {
		if err := shard.Ping(ctx).Err(); err != nil {
			return fmt.Errorf("%s: %w", shard.Options().Addr, err)
		}
		return nil
	})
}

// refuseClusterNode catches a cluster reached through a single address,
// which otherwise only shows as MOVED errors on keys in other slots. A user
// not allowed to run INFO is let through: the access check still fails then.
func refuseClusterNode(ctx context.Context, client redis.UniversalClient) error {
	info, err := client.Info(ctx, "cluster").Result()
	if err == nil && infoField(info, "cluster_enabled") == "1" {
		return errors.New("server is a cluster node, but the client is not in cluster mode: set clusterMode: true or list more than one node")
	}
	return nil
}

// describeConnectError names the likely cause. A TLS mismatch has no error
// of its own: a plaintext server waits for a command line that a TLS
// handshake never sends, and a TLS server hangs up on plaintext.
func describeConnectError(err error, withTLS bool) error {
	message := err.Error()
	switch {
	case strings.Contains(message, "WRONGPASS"), strings.Contains(message, "NOAUTH"):
		return fmt.Errorf("authentication failed: %w", err)
	case errors.As(err, new(x509.HostnameError)):
		return fmt.Errorf("TLS handshake failed: %w (set tls.serverName to a name the certificate is valid for; cluster nodes are reached by the addresses they announce)", err)
	case strings.Contains(message, "x509:"), strings.Contains(message, "tls:"):
		return fmt.Errorf("TLS handshake failed: %w", err)
	case withTLS && (errors.Is(err, context.DeadlineExceeded) || strings.Contains(message, "i/o timeout")):
		return fmt.Errorf("no answer to the TLS handshake - does the server speak TLS? (%w)", err)
	case !withTLS && (errors.Is(err, io.EOF) || strings.Contains(message, "connection reset")):
		return fmt.Errorf("server hung up - does it require TLS? (%w)", err)
	case strings.Contains(message, "connection refused"), strings.Contains(message, "no such host"), errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("unreachable: %w", err)
	}
	return err
}

func usesTLS(client redis.UniversalClient) bool {
	switch c := client.(type) {
	case *redis.Client:
		return c.Options().TLSConfig != nil
	case *redis.ClusterClient:
		return c.Options().TLSConfig != nil
	}
	return false
}

func checkServer(ctx context.Context, client redis.UniversalClient) []check.Result {
	info, err := client.Info(ctx, "server").Result()
	if err != nil {
		return []check.Result{check.Warned(service, "server", "could not read INFO server: "+err.Error())}
	}

	name, version := "Redis", infoField(info, "redis_version")
	if valkey := infoField(info, "valkey_version"); valkey != "" {
		// Valkey also reports the Redis version it is compatible with,
		// which is what the minimum applies to.
		name = "Valkey " + valkey + ", compatible with Redis"
	}
	parsed, ok := parseVersion(version)
	switch {
	case !ok:
		return []check.Result{check.Warned(service, "server", fmt.Sprintf("%s %q: version not understood", name, version))}
	case slices.Compare(parsed[:], minVersion[:]) < 0:
		return []check.Result{check.Failed(service, "server", fmt.Errorf("%s %s is too old, need at least %d.%d.%d", name, version, minVersion[0], minVersion[1], minVersion[2]))}
	}
	return []check.Result{check.Passed(service, "server", name+" "+version)}
}

// checkJSON asks COMMAND INFO rather than MODULE LIST: it is answered for
// modules and for JSON built into the server alike, and an app user's ACL
// is more likely to allow it.
func checkJSON(ctx context.Context, client redis.UniversalClient) check.Result {
	args := []any{"COMMAND", "INFO"}
	for _, name := range jsonCommands {
		args = append(args, name)
	}
	infos, err := client.Do(ctx, args...).Slice()
	if err != nil {
		return check.Warned(service, "json", "could not read COMMAND INFO: "+err.Error())
	}

	var missing []string
	for i, info := range infos {
		if info == nil && i < len(jsonCommands) {
			missing = append(missing, jsonCommands[i])
		}
	}
	if len(missing) > 0 {
		return check.Failed(service, "json", fmt.Errorf("missing %s: the server needs JSON support (Redis Stack, Redis 8 or Valkey with valkey-json)", strings.Join(missing, ", ")))
	}
	return check.Passed(service, "json", "")
}

// checkEviction warns about any policy other than noeviction: an evicted
// queue entry is lost without an error anywhere.
func checkEviction(ctx context.Context, client redis.UniversalClient) check.Result {
	info, err := client.Info(ctx, "memory").Result()
	if err != nil {
		return check.Warned(service, "eviction", "could not read INFO memory: "+err.Error())
	}
	policy := infoField(info, "maxmemory_policy")
	if policy != "noeviction" {
		return check.Warned(service, "eviction", fmt.Sprintf("maxmemory-policy is %q: under memory pressure Redis may drop queued jobs; use noeviction", policy))
	}
	return check.Passed(service, "eviction", policy)
}

// checkAccess runs every command xtralink uses, the way it uses them, on a
// key of its own below each prefix. The keys expire on their own if
// validate dies before deleting them.
func checkAccess(ctx context.Context, client redis.UniversalClient, scope Scope) check.Result {
	var problems []string
	for _, prefix := range scope.KeyPrefixes {
		key := prefix + "validate:" + uuid.NewString()[:8]
		for _, p := range keyProbes {
			if err := p.run(ctx, client, key); err != nil {
				problems = append(problems, describeProbeError(p.commands, key, err))
			}
		}
		client.Del(context.WithoutCancel(ctx), key)
	}
	for _, channel := range scope.Channels {
		for _, p := range channelProbes {
			if err := p.run(ctx, client, channel); err != nil {
				problems = append(problems, describeProbeError(p.commands, channel, err))
			}
		}
	}

	if len(problems) > 0 {
		return check.Failed(service, "access", errors.New(strings.Join(problems, "; ")))
	}
	return check.Passed(service, "access", fmt.Sprintf("%d key prefixes, %d channels", len(scope.KeyPrefixes), len(scope.Channels)))
}

func describeProbeError(commands []string, target string, err error) string {
	message := err.Error()
	switch {
	case strings.HasPrefix(message, "NOPERM"):
		return fmt.Sprintf("%s on %s not permitted", strings.Join(commands, "/"), target)
	case strings.Contains(strings.ToLower(message), "unknown command"):
		return fmt.Sprintf("%s not supported by the server", strings.Join(commands, "/"))
	}
	return fmt.Sprintf("%s on %s: %s", strings.Join(commands, "/"), target, message)
}

type probe struct {
	commands []string
	run      func(ctx context.Context, client redis.UniversalClient, target string) error
}

const probeTTL = time.Minute

// keyProbes run in order on one key: each finds the key the way the ones
// before it left it.
var keyProbes = []probe{
	{[]string{"SET", "GET"}, func(ctx context.Context, c redis.UniversalClient, key string) error {
		if err := c.SetNX(ctx, key+":lock", "1", probeTTL).Err(); err != nil {
			return err
		}
		return c.Get(ctx, key+":lock").Err()
	}},
	{[]string{"EXPIRE"}, func(ctx context.Context, c redis.UniversalClient, key string) error {
		return c.Expire(ctx, key+":lock", probeTTL).Err()
	}},
	{[]string{"DEL"}, func(ctx context.Context, c redis.UniversalClient, key string) error {
		return c.Del(ctx, key+":lock").Err()
	}},
	{[]string{"JSON.SET"}, func(ctx context.Context, c redis.UniversalClient, key string) error {
		if err := c.JSONSet(ctx, key, "$", `{"n":0,"a":[]}`).Err(); err != nil {
			return err
		}
		c.Expire(ctx, key, probeTTL)
		return c.JSONSetMode(ctx, key, "$.n", 1, "XX").Err()
	}},
	{[]string{"JSON.GET"}, func(ctx context.Context, c redis.UniversalClient, key string) error {
		return c.JSONGet(ctx, key, "$.n").Err()
	}},
	{[]string{"JSON.ARRAPPEND"}, func(ctx context.Context, c redis.UniversalClient, key string) error {
		return c.JSONArrAppend(ctx, key, "$.a", 1).Err()
	}},
	{[]string{"JSON.NUMINCRBY"}, func(ctx context.Context, c redis.UniversalClient, key string) error {
		return c.JSONNumIncrBy(ctx, key, "$.n", 1).Err()
	}},
	{[]string{"JSON.DEL"}, func(ctx context.Context, c redis.UniversalClient, key string) error {
		return c.JSONDel(ctx, key, "$").Err()
	}},
	{[]string{"RPUSH", "LPUSH"}, func(ctx context.Context, c redis.UniversalClient, key string) error {
		if err := c.RPush(ctx, key, "b").Err(); err != nil {
			return err
		}
		c.Expire(ctx, key, probeTTL)
		return c.LPush(ctx, key, "a").Err()
	}},
	{[]string{"LRANGE", "LPOS", "LLEN"}, func(ctx context.Context, c redis.UniversalClient, key string) error {
		if err := c.LRange(ctx, key, 0, -1).Err(); err != nil {
			return err
		}
		if err := c.LPos(ctx, key, "b", redis.LPosArgs{}).Err(); err != nil {
			return err
		}
		return c.LLen(ctx, key).Err()
	}},
	{[]string{"LREM"}, func(ctx context.Context, c redis.UniversalClient, key string) error {
		return c.LRem(ctx, key, 0, "a").Err()
	}},
	{[]string{"ZADD", "ZREVRANGE"}, func(ctx context.Context, c redis.UniversalClient, key string) error {
		zkey := key + ":z"
		if err := c.ZAdd(ctx, zkey, redis.Z{Score: 1, Member: "a"}).Err(); err != nil {
			return err
		}
		defer c.Del(context.WithoutCancel(ctx), zkey)
		return c.ZRevRange(ctx, zkey, 0, -1).Err()
	}},
	{[]string{"WATCH", "MULTI", "EXEC", "UNWATCH"}, func(ctx context.Context, c redis.UniversalClient, key string) error {
		return c.Watch(ctx, func(tx *redis.Tx) error {
			_, err := tx.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
				pipe.LRem(ctx, key, 0, "b")
				return nil
			})
			return err
		}, key)
	}},
	{[]string{"SADD", "SMEMBERS", "SREM"}, func(ctx context.Context, c redis.UniversalClient, key string) error {
		skey := key + ":s"
		if err := c.SAdd(ctx, skey, "a").Err(); err != nil {
			return err
		}
		defer c.Del(context.WithoutCancel(ctx), skey)
		if err := c.SMembers(ctx, skey).Err(); err != nil {
			return err
		}
		return c.SRem(ctx, skey, "a").Err()
	}},
}

// channelProbes publish an empty payload, which every listener of
// xtralink's channels ignores.
var channelProbes = []probe{
	{[]string{"SPUBLISH"}, func(ctx context.Context, c redis.UniversalClient, channel string) error {
		return c.SPublish(ctx, channel, "").Err()
	}},
	{[]string{"SSUBSCRIBE"}, func(ctx context.Context, c redis.UniversalClient, channel string) error {
		pubsub := c.SSubscribe(ctx, channel)
		defer pubsub.Close()
		_, err := pubsub.Receive(ctx)
		return err
	}},
}

// ProbedCommands are the commands the access check runs, lower case as
// go-redis names them - for tests that hold them against the commands the
// job queue and the lock actually send.
func ProbedCommands() []string {
	var names []string
	for _, p := range slices.Concat(keyProbes, channelProbes) {
		for _, command := range p.commands {
			names = append(names, strings.ToLower(command))
		}
	}
	return names
}

func infoField(info, field string) string {
	scanner := bufio.NewScanner(strings.NewReader(info))
	for scanner.Scan() {
		if value, found := strings.CutPrefix(scanner.Text(), field+":"); found {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func parseVersion(version string) ([3]int, bool) {
	var parsed [3]int
	parts := strings.SplitN(version, ".", 3)
	if len(parts) != 3 {
		return parsed, false
	}
	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil {
			return parsed, false
		}
		parsed[i] = n
	}
	return parsed, true
}
