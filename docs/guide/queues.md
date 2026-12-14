# Queues

Jobs wait in a queue until a job runner (`job process`) takes them. `settings.queue` picks where
that queue lives:

- `local` (default): in the memory of one process. Nothing is shared with other processes, and
  nothing survives the process. Fits `flow run --workers` during development, where the workflow
  and the runner are the same process.
- `redis`: in Redis or Valkey. Every instance with the same `settings.redis` and
  `settings.cluster` shares one queue. Use it when several processes or hosts push and process
  jobs.
- `rpc`: in the memory of one `job process`, which serves it over HTTP to other instances. Use it
  for several runners without running Redis. The queue is lost when the serving process ends.

Jobs, job definitions and exclusive jobs: [Jobs](jobs.md).

## Redis

```yaml
settings:
  queue: redis
  cluster: tiles-prod
  redis:
    nodes: ["redis.internal:6379"]
    user: xtralink
    password: ${REDIS_PASSWORD}
    tls: {}
```

- `nodes`: `host:port` entries. More than one switches to cluster mode.
- `clusterMode: true`: cluster mode with a single entry, for a cluster reached through one
  address, such as a Kubernetes service. Without it, connecting to a cluster node through one
  address is refused by `validate`.
- `user` and `password`: the ACL user and its password. `password` alone authenticates as the
  default user. `user` without `password` is an error: for certificate auth leave `user` out,
  the server takes it from the certificate.
- `db`: the database number (default: `0`). A cluster only has `0`.
- `tls`: present, even empty (`tls: {}`), turns TLS on. TLS 1.2 is the minimum.
  - `ca`: PEM file of the certificates the server's is verified against (default: the system
    roots).
  - `cert` and `key`: PEM files of a client certificate, for servers that require one. Set both
    or neither.
  - `serverName`: the name the server certificate is checked against, when it differs from the
    host in `nodes`. Cluster nodes are reached by the addresses they announce, so for a cluster
    behind a service this is the service name.
  - `insecureSkipVerify: true`: do not verify the server certificate.
- The files in `tls` are read when the configuration is loaded: a missing or broken file fails
  every command, not the first connection.
- Shorthand without auth: `redis: ["host:6379"]` is the same as `redis: {nodes: ["host:6379"]}`.
- `settings.redis` is also used with `queue: local` or `rpc`: then only for the
  [workflow lock](#workflow-lock).

### Keys

Every key and channel starts with `xtralink:{<cluster>}:`, with `<cluster>` from
`settings.cluster`:

- `xtralink:{<cluster>}:jobs:...`: the queue.
- `xtralink:{<cluster>}:jobs:events:work`, `...:events:cancel`, `...:events:job`: the queue's
  sharded pub/sub channels.
- `xtralink:{<cluster>}:locks:<workflow id>`: the workflow lock.

The braces are a Redis Cluster hash tag: all keys of one cluster land in the same hash slot, which
the queue's transactions need. One ACL key pattern and one channel pattern cover all of them.

### Requirements

- Redis 7.0 or later (for sharded pub/sub), or Valkey compatible with it.
- JSON support: Redis Stack, Redis 8, or Valkey with valkey-json.
- `maxmemory-policy noeviction`. Under any other policy Redis may drop queued jobs under memory
  pressure, without an error anywhere.

`xtralink validate` checks all three, and the access below (s. [Commands](commands.md#validate)).

### ACL

An ACL user needs, for `<cluster>` as in `settings.cluster`:

```
ACL SETUSER xtralink on >... ~xtralink:{<cluster>}:* &xtralink:{<cluster>}:*
  -@all +@connection
  +set +get +expire +del +json.set +json.get +json.del +json.arrappend
  +json.numincrby +rpush +lpush +lrange +lpos +llen +lrem +zadd +zrevrange
  +sadd +smembers +srem +watch +multi +exec +unwatch +spublish +ssubscribe
  +cluster|slots                          # cluster mode only
  +info +command|info +cluster|info       # validate only
```

## settings.cluster

`settings.cluster` names a group of instances that share the queue and the workflow lock through
Redis. Only instances with the same configuration should use the same value.

Without it, the hostname is used, and xtralink logs a warning at startup. Instances on different
hosts then do not share anything: set `cluster` explicitly as soon as more than one host is
involved.

## RPC

With `queue: rpc`, one process owns the queue and the others work it over HTTP. Set exactly one
of `listen` and `url`.

Server, the process that owns the queue:

```yaml
settings:
  queue: rpc
  rpc:
    listen: "0.0.0.0:7070"
    allowPush: true # optional
```

Client, every other process:

```yaml
settings:
  queue: rpc
  rpc:
    url: "http://queue-host:7070"
```

- Server mode (`listen`): the queue is in memory. `job process` serves it on `listen` while it
  runs, as does `flow run --workers`. Other commands run with this configuration have a queue of
  their own, so inspect the queue from a client.
- Client mode (`url`): every job command works the queue served at `url`. `job process` takes and
  runs jobs from it.
- The endpoint is JSON-RPC 2.0 over HTTP `POST`, without authentication. Expose it only on a
  network you trust.
- A client can do what a runner needs, and read jobs, kinds and run states (`job status`, `job
  get`, `job list`, `job kind get`, `job kind list`, `job state get`). Pushing a job, from
  `job push` or a `job:push` step, needs `allowPush: true` on the server, since a pushed job runs
  a workflow with inputs the client chose. `job state reset` and cancelling are not served: a client fails them at once, naming the
  server as the place to run them.
- `allowPush` only applies to the server.
- `xtralink validate` checks that `url` answers as a jobs RPC endpoint.

## Workflow lock

When `settings.redis` is configured, `flow run` claims a lock on the workflow id before it runs,
whatever `settings.queue` is. A second `flow run` of the same id, on any instance of the same
cluster, fails at once with `workflow "<id>" is already running`. Different workflows run at the
same time.

- The lock is the key `xtralink:{<cluster>}:locks:<workflow id>`, held for 30 seconds and renewed
  every 10 seconds while the workflow runs. If the process dies, the lock expires within 30
  seconds.
- Without `settings.redis` there is no lock.
- Workflows run by `job process` do not take the lock. To keep jobs from running at the same
  time, use exclusive jobs (s. [Jobs](jobs.md)).
