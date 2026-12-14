# Node binding

The Node binding of the [shared library](library.md).

- Import `ffi/node/api.ts`; it loads and initializes the library once.
- `koffi` must be installed. The pinned Node (26) runs the `.ts` files directly.
- `GENFFI_LIBRARY_XTRALINK` names the library file to load; without it, `libxtralink.dylib`,
  `libxtralink.so` or `xtralink.dll` is left to the dynamic loader's search.
- Listeners and processors are registered with `<Interface>.register(...)`, which returns a
  `Registration`; `close()` it when done. They are always called on the main thread.
- Methods that wait (`stop`, `waitFor`, `waitForPartial`, `delete`, `register`) return promises.
- Worker threads are named `genffi-...`; `GENFFI_THREADS_XTRALINK` sets another prefix.

```ts
import { JobListener, JobProcessor, JobQueue } from "./ffi/node/api.ts";

JobQueue.start({ concurrency: 2, executor: "my-app", queue: "LOCAL", redis: [] } as any);

const processor = JobProcessor.register({
  process: async (partialJob) => {
    // ... do the work ...
    JobQueue.updatePartial(partialJob.id, 1);
    return { status: "SUCCESS", messages: [] } as any;
  },
});
await JobQueue.register("demo", 1, processor);

const progress = { current: 0, total: 0, percent: 0, details: {} };
const listener = JobListener.register({ onProgress: (job) => console.log(job.status) });
const job = JobQueue.push({
  kind: "demo", priority: 1, label: "demo", description: "", inputs: {}, context: {}, progress,
  setup: false, cleanup: false, partials: [], sequential: false, followUps: [],
} as any, listener);
JobQueue.init(job.id, { total: 1, details: {} });
JobQueue.pushPartial({
  kind: "demo", priority: 1, partOf: job.id, progress: { ...progress, total: 1 },
  progressUpdates: [], context: {},
} as any);

console.log((await JobQueue.waitFor(job.id)).status); // SUCCESSFUL

await JobQueue.stop();
await Promise.all([processor.close(), listener.close()]);
```

```bash
GENFFI_LIBRARY_XTRALINK="$PWD/dist/libxtralink.dylib" node app.ts
```
