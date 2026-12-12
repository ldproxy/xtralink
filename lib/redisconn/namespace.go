package redisconn

import "os"

// Namespace starts every key and channel of cluster, so one ACL pattern
// (~ and &) covers all of them. Without a cluster it falls back to the
// hostname.
//
// The braces are a Redis Cluster hash tag: every key of a cluster lands in
// the same slot, which the job queue's transactions need (a WATCH on a
// PartialJob with an LREM on the taken list, for one) and which lets KEYS
// find them all on one node.
func Namespace(cluster string) string {
	if cluster == "" {
		cluster, _ = os.Hostname()
	}
	if cluster == "" {
		cluster = "default"
	}
	return "xtralink:{" + cluster + "}:"
}
