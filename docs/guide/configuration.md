# Configuration

`xtralink` reads `.xtralink.yml` in the working directory, or the file given with `-c`/`--config`.
Every section is optional.

```yaml
settings:
  targetDir: . # optional (default: .)
  queue: local|redis|rpc # optional (default: local), s. Queues
  cluster: "..." # optional, scopes Redis keys (default: hostname)
  maxConcurrent: 1 # optional (default: 1), partial jobs a job runner processes at once
  rpc: # only with queue: rpc; either listen or url
    listen: "host:port" # server mode: serve the queue here
    url: "http://..." # client mode: work the queue served there
    allowPush: false # optional, server mode only: let clients push jobs
  redis: # needed for queue: redis; also enables the workflow lock
    nodes: ["host:6379"] # more than one switches to cluster mode
    clusterMode: false # optional; true for a cluster behind one address
    user: "..." # optional, ACL user; needs password
    password: "..." # optional, e.g. ${REDIS_PASSWORD}
    db: 0 # optional (default: 0), not in cluster mode
    tls: # optional; present (even empty) turns TLS on
      ca: "..." # optional, PEM file; default: system roots
      cert: "..." # optional, client certificate (PEM), with key
      key: "..."
      serverName: "..." # optional
      insecureSkipVerify: false # optional
  # shorthand without auth: redis: ["host:6379"]
  publish: # optional, labels of every published image
    vendor: "..." # optional
    licenses: "..." # optional, SPDX expression, e.g. LicenseRef-Proprietary

credentials:
  - match: "..." # URL prefix the login is used for
    user: "..."
    password: "..."

packages: # sources only
  - type: GIT|OCI|S3|FS
    id: "..."
    url: "..."
    tag: "..." # optional (e.g. branch/tag/ref; GIT default: main)
    user: "..." # optional, overrides credentials
    password: "..." # optional, overrides credentials
    path: "..." # optional, directory subpath only
    localPath: "..." # optional, target path relative to targetDir (default: id)
    include: ["..."] # optional, s. Filters
    exclude: ["..."] # optional, s. Filters
    format: xtrapkg|artifact|image # optional, OCI only (default: xtrapkg), s. OCI

publications:
  - id: "..." # unique, also among package ids
    to: "..." # OCI repository, e.g. oci://ghcr.io/my-org/bplan
    title: "..." # optional (default: id), image label
    description: "..." # optional, image label
    tag: "..." # optional; without it, pub push needs --tag
    autoTag: true # optional, calendar versions; not with tag, skipUnchanged, since
    alsoTag: ["..."] # optional, more tags for the same image
    skipUnchanged: true # optional, like --skip-unchanged
    since: "..." # optional, like --since (needs skipUnchanged)
    gitTag: true # optional, needs at least one GIT source
    # either one package ...
    from: "..." # id of a package
    include: ["..."] # optional, s. Filters
    exclude: ["..."] # optional, s. Filters
    # ... or several, merged in order
    sources:
      - from: "..." # id of a package
        path: "..." # optional, directory of the package's mirror to start at
        include: ["..."] # optional, relative to path
        exclude: ["..."] # optional, relative to path
        into: "..." # optional, directory of the image to put the files in

workflows: # s. Workflows
  - id: "..."
    description: "..." # optional, shown by flow list
    parameters: [] # optional
    defaults: {} # optional, e.g. a retry_policy for every step
    steps: [] # each: action, its params, optional id, if, continue_on_error, retry_policy
    handlers: # optional
      failure: []
      success: []
      always: []

jobs: # s. Jobs
  - kind: "..." # unique
    workflow: "..." # id of a workflow
    parameters: {} # optional, inputs mapped to the workflow's parameters
    outputs: {} # optional
    orphanTimeout: 10m # optional
    exclusive: true # optional
    exclusiveKey: "..." # optional, needs exclusive
    onConflict: queue|skipNew|skipWaiting|fail # optional (default: queue)
    carryOutputs: ["..."] # optional, needs exclusive
```

A key that is not in this schema is an error when the configuration is loaded. Action parameters
of workflow steps are the exception: each action reads its own.

### Important fields

- `targetDir`: Base target directory for all packages.
- `localPath`: Optional target path relative to `targetDir`.
  - Default: the package `id`.
- `path`: optional subdirectory in the remote content.
  - Must point to a **directory** (not a single file).
- `queue`, `cluster`, `rpc` and `redis`: where jobs are queued and how instances share state. See
  [Queues](queues.md).
- `maxConcurrent`: used by `job process` and `flow run --workers`.
- `publish`: labels of every published image, s. [Labels](publish.md#labels).

Further pages for the sections:

- `credentials`: [Credentials](credentials.md)
- `packages`: [Packages](packages.md), `include`/`exclude`: [Filters](filters.md)
- `publications`: [Publishing](publish.md)
- `workflows`: [Workflows](workflows.md)
- `jobs`: [Jobs](jobs.md)

## Environment variables

`${VAR}` in any value of the configuration is replaced by the environment variable `VAR`.
A variable that is not set is an error when the configuration is loaded, naming the variable
and the key. `$$` stands for a literal `$`.

The `workflows` and `jobs` sections are the exception: they use `${...}` for their own
templates, which are resolved when a workflow runs. There, `${env.VAR}` reads the environment
of the process running the workflow (for a job, the processor, not the pusher). An unset
variable is an error, unless it has a default (`${env.VAR ?? 'fallback'}`) or is used as a
condition, where it counts as false.

If a `.env` file exists in the working directory, `xtralink` loads it automatically,
so variables can be defined there without shell `export` commands. Variables already set in
the environment are not overridden.
