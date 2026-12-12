package redisconn

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/ldproxy/xtralink/lib/check"
)

func redisAddr(t *testing.T) string {
	t.Helper()
	addr := os.Getenv("REDIS_ADDR")
	if addr == "" {
		addr = "localhost:6379"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	client := redis.NewClient(&redis.Options{Addr: addr})
	defer client.Close()
	if err := client.Ping(ctx).Err(); err != nil {
		if os.Getenv("REQUIRE_REDIS") != "" {
			t.Fatalf("REQUIRE_REDIS is set but redis is not reachable at %s: %v", addr, err)
		}
		t.Skipf("redis not reachable at %s, skipping: %v", addr, err)
	}
	return addr
}

func testScope() Scope {
	prefix := "xtrasync:test-" + uuid.NewString()[:8] + ":"
	return Scope{KeyPrefixes: []string{prefix + "jobs:", prefix + "locks:"}, Channels: []string{prefix + "events:work"}}
}

func resultsByName(results []check.Result) map[string]check.Result {
	byName := map[string]check.Result{}
	for _, r := range results {
		byName[r.Name] = r
	}
	return byName
}

func TestCheck_PassesForTheDefaultUser(t *testing.T) {
	client := redis.NewClient(&redis.Options{Addr: redisAddr(t)})
	defer client.Close()

	byName := resultsByName(Check(context.Background(), client, testScope()))
	for _, name := range []string{"connect", "server", "json", "access"} {
		if byName[name].Status != check.OK {
			t.Errorf("%s: %+v", name, byName[name])
		}
	}
	if _, ok := byName["eviction"]; !ok {
		t.Error("no eviction result")
	}
}

func TestCheck_LeavesNoKeysBehind(t *testing.T) {
	client := redis.NewClient(&redis.Options{Addr: redisAddr(t)})
	defer client.Close()
	scope := testScope()

	Check(context.Background(), client, scope)
	for _, prefix := range scope.KeyPrefixes {
		keys, err := client.Keys(context.Background(), prefix+"*").Result()
		if err != nil {
			t.Fatal(err)
		}
		if len(keys) > 0 {
			t.Errorf("left behind: %v", keys)
		}
	}
}

func TestCheck_ReportsWrongPassword(t *testing.T) {
	user := aclUser(t, "on >right ~* &* +@all")
	client := redis.NewClient(&redis.Options{Addr: redisAddr(t), Username: user, Password: "wrong"})
	defer client.Close()

	byName := resultsByName(Check(context.Background(), client, testScope()))
	if r := byName["connect"]; r.Status != check.Fail || !strings.Contains(r.Detail, "authentication failed") {
		t.Errorf("connect: %+v", r)
	}
	if byName["access"].Status != check.Skip {
		t.Errorf("access: %+v, want skipped", byName["access"])
	}
}

func TestCheck_NamesWhatTheUserMayNotDo(t *testing.T) {
	scope := testScope()
	// Everything on the job keys, nothing on the lock keys, and no JSON.ARRAPPEND.
	user := aclUser(t, "on >secret ~"+scope.KeyPrefixes[0]+"* &* +@all -json.arrappend")
	client := redis.NewClient(&redis.Options{Addr: redisAddr(t), Username: user, Password: "secret"})
	defer client.Close()

	access := resultsByName(Check(context.Background(), client, scope))["access"]
	if access.Status != check.Fail {
		t.Fatalf("access: %+v, want a failure", access)
	}
	for _, want := range []string{"JSON.ARRAPPEND on " + scope.KeyPrefixes[0], "SET on " + scope.KeyPrefixes[1]} {
		if !strings.Contains(access.Detail, want) {
			t.Errorf("detail %q does not name %q", access.Detail, want)
		}
	}
}

func TestCheck_ReportsAnUnreachableServer(t *testing.T) {
	client := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1})
	defer client.Close()

	connect := resultsByName(Check(context.Background(), client, testScope()))["connect"]
	if connect.Status != check.Fail || !strings.Contains(connect.Detail, "unreachable") {
		t.Errorf("connect: %+v", connect)
	}
}

func aclUser(t *testing.T, rules string) string {
	t.Helper()
	admin := redis.NewClient(&redis.Options{Addr: redisAddr(t)})
	t.Cleanup(func() { admin.Close() })
	user := "xtralink-test-" + uuid.NewString()[:8]
	args := []any{"ACL", "SETUSER", user, "reset"}
	for _, rule := range strings.Fields(rules) {
		args = append(args, rule)
	}
	if err := admin.Do(context.Background(), args...).Err(); err != nil {
		t.Fatalf("ACL SETUSER: %v", err)
	}
	t.Cleanup(func() { admin.Do(context.Background(), "ACL", "DELUSER", user) })
	return user
}

func TestParseVersion(t *testing.T) {
	if v, ok := parseVersion("7.4.0"); !ok || v != [3]int{7, 4, 0} {
		t.Errorf("7.4.0 -> %v %v", v, ok)
	}
	if _, ok := parseVersion("7.4"); ok {
		t.Error("7.4 should not parse")
	}
}

func TestCheck_HintsAtTLSAgainstAPlaintextServer(t *testing.T) {
	client := redis.NewClient(&redis.Options{Addr: redisAddr(t), TLSConfig: &tls.Config{}, MaxRetries: -1})
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	connect := resultsByName(Check(ctx, client, testScope()))["connect"]
	if connect.Status != check.Fail || !strings.Contains(connect.Detail, "does the server speak TLS") {
		t.Errorf("connect: %+v", connect)
	}
}

// Needs a cluster node, e.g. REDIS_CLUSTER_NODE=localhost:7001.
func TestCheck_RefusesAClusterNodeOutsideClusterMode(t *testing.T) {
	node := os.Getenv("REDIS_CLUSTER_NODE")
	if node == "" {
		t.Skip("REDIS_CLUSTER_NODE not set")
	}
	for clusterMode, want := range map[bool]check.Status{false: check.Fail, true: check.OK} {
		config := Config{Nodes: []string{node}, ClusterMode: clusterMode}
		if err := config.Normalize("redis"); err != nil {
			t.Fatal(err)
		}
		client := config.NewClient()
		connect := resultsByName(Check(context.Background(), client, testScope()))["connect"]
		client.Close()
		if connect.Status != want || (want == check.Fail && !strings.Contains(connect.Detail, "clusterMode: true")) {
			t.Errorf("clusterMode %v: connect = %+v", clusterMode, connect)
		}
	}
}

func TestDescribeConnectError_HintsAtServerNameOnAHostnameMismatch(t *testing.T) {
	mismatch := fmt.Errorf("tls: failed to verify certificate: %w", x509.HostnameError{Certificate: &x509.Certificate{DNSNames: []string{"valkey-svc"}}, Host: "10.244.4.108"})
	if got := describeConnectError(mismatch, true).Error(); !strings.Contains(got, "tls.serverName") {
		t.Errorf("got %q", got)
	}
}
