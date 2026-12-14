# Shared library

xtralink's job queue is also built as a C shared library, `libxtralink`, with generated bindings
for Node and Java. A host application uses it to push jobs, process them in its own code, and
follow their progress, on the same queue backends as the CLI (s. [Jobs](jobs.md)). The library
exposes only the job queue: packages, publishing and workflows are not part of it.

## Layout

- `genffi.config.ts`: the definition of the API (`GenApi`) and its data types (`GenModel`).
  Everything below is generated from it by genffi, except `ffi/impl/impl.go` and `ffi/clib/init.go`.
- `ffi/api`: the Go interfaces of the API.
- `ffi/impl`: their implementation, on top of `lib/jobs`.
- `ffi/clib`: the CGo wrapper; `ffi/clib/main` is the shared library's `main` package and Makefile.
- `model`: the Go data types.
- `ffi/node`: the Node binding, using koffi.
- `ffi/java`: the Java binding (package `de.ii.xtralink.jobs`, API in
  `de.ii.xtralink.jobs.internal`), using the Foreign Function & Memory API.

## API

One object, `JobQueue`, per process:

- `start(cfg)`: starts the queue and the runner. `cfg.queue` is `LOCAL` (in memory), `REDIS`
  (`redis`, `redisUser`, `redisPassword`, `redisDb`, `redisClusterMode`, `redisTls`, `cluster`) or
  `RPC` (`rpcUrl`). `concurrency` is how many partial jobs run at once, `executor` names this
  process. A second `start` does nothing. A bad Redis setting (e.g. a missing TLS file) fails
  `start`; an unreachable RPC endpoint does not.
- `stop()`: stops taking partial jobs and waits for the running ones. Registrations are kept, so a
  later `start` resumes with them.
- `register(kind, priority, processor)`: processes partial jobs of `kind` in host code. Works
  before or after `start`.
- `push(job, listener)`: pushes a job; `listener.onProgress` is called with the job as it changes.
  A push that fails returns the job as `FAILED` with the error in `errors`.
- `pushPartial(partialJob)`, `repushPartial(id)`: push a partial job, or push one again.
- `init(id, progress)`, `updatePartial(id, delta)`, `outputs(id, outputs)`: set a job's total,
  advance a partial job's progress, set a job's outputs.
- `waitFor(id)`, `waitForPartial(id)`: wait until the job or partial job has settled.
- `get(id)`, `getPartial(id)`, `list()`, `taken()`, `failed()`: read jobs and partial jobs.
- `cancel(id)`: dismisses a job: queued partial jobs are dropped, running ones finish. The cancel
  listener of every started queue on the same backend is called.
- `onCancel(listener)`: sets the cancel listener.
- `delete(id)`: removes a settled job before its TTL and runs its finalize processor. Any other job
  is left alone and `false` is returned.
- `rpc(request)`: answers one JSON-RPC request against a started `LOCAL` queue, so that xtralink
  processes with `queue: rpc` can work it. Any other queue answers with an error.

## Build

```bash
mise run build-lib   # -> dist/libxtralink.dylib (macOS) or dist/libxtralink.so, plus dist/libxtralink.h
mise run test-node   # builds the library, then runs ffi/node-test with Node
mise run genffi      # regenerates the bindings after a change to genffi.config.ts
```

`build-lib` runs `make shared OUT=../../../dist/` in `ffi/clib/main`, i.e.
`go build -buildmode=c-shared`. The file name must stay as built: both bindings look it up by
name. `genffi` needs the genffi package from `package.json` installed.

## Bindings

- [Node](node-binding.md)
- [Java](java-binding.md)
