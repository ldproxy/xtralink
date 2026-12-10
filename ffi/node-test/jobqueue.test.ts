import { after, before, test } from "node:test";
import assert from "node:assert/strict";
import { JobListener, JobProcessor, JobQueue } from "../node/api.ts";
import type { Registration } from "../node/api.ts";
import type { GenModel } from "../../genffi.config.ts";

type Job = GenModel.Config.Job;
type JobResult = GenModel.Config.JobResult;
type PartialJob = GenModel.Config.PartialJob;

const success = { status: "SUCCESS", messages: [] } as unknown as JobResult;
const noProgress = { current: 0, total: 0, percent: 0, details: {} };
const sleep = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms));

const registrations: Registration<unknown>[] = [];

function processor(process: (partialJob: PartialJob) => Promise<void> | void) {
  const registration = JobProcessor.register({
    process: async (partialJob) => {
      await process(partialJob);
      JobQueue.updatePartial(partialJob.id, 1);
      return success;
    },
  });
  registrations.push(registration);
  return registration;
}

function listener(onProgress: (job: Job) => void) {
  const registration = JobListener.register({ onProgress });
  registrations.push(registration);
  return registration;
}

function pushWithOnePartial(kind: string, onProgress: Registration<JobListener>): Job {
  const configuration = {
    kind, priority: 1, label: kind, description: "", inputs: {}, context: {}, progress: noProgress,
    setup: false, cleanup: false, partials: [], sequential: false, followUps: [],
  } as unknown as GenModel.Config.JobConfiguration;
  const job = JobQueue.push(configuration, onProgress);
  JobQueue.init(job.id, { total: 1, details: {} });
  JobQueue.pushPartial({
    kind, priority: 1, partOf: job.id, progress: { ...noProgress, total: 1 }, progressUpdates: [], context: {},
  } as unknown as GenModel.Config.PartialJobConfiguration);
  return job;
}

const finalized: string[] = [];
const seenStatus: string[] = [];
let slowFinished = false;

before(async () => {
  JobQueue.start({ concurrency: 2, executor: "node-test", queue: "LOCAL", redis: [] } as unknown as GenModel.Config.QueueConfiguration);
  await JobQueue.register("demo", 1, processor(() => sleep(50)));
  await JobQueue.register("demo:finalize", 1, processor((partialJob) => { finalized.push(partialJob.partOf); }));
  await JobQueue.register("slow", 1, processor(async () => { await sleep(1000); slowFinished = true; }));
});

after(async () => {
  await Promise.all(registrations.map((registration) => registration.close()));
});

test("a job processed in JS settles, and its listener sees it", async () => {
  const job = pushWithOnePartial("demo", listener((progress) => seenStatus.push(progress.status)));

  const settled = await JobQueue.waitFor(job.id);

  assert.equal(settled.status, "SUCCESSFUL");
  assert.equal(typeof settled.createdAt, "bigint");
  assert.ok(seenStatus.includes("SUCCESSFUL"), `listener saw ${seenStatus}`);
});

test("delete runs the JS finalize processor without blocking the main thread", async () => {
  const job = pushWithOnePartial("demo", listener(() => {}));
  await JobQueue.waitFor(job.id);

  assert.equal(await JobQueue.delete(job.id), true);
  assert.deepEqual(finalized, [job.id]);
  assert.equal(JobQueue.get(job.id), undefined);
});

test("stop waits for a JS processor that is still running", async () => {
  pushWithOnePartial("slow", listener(() => {}));
  while (JobQueue.taken().partialJobs.length === 0) await sleep(10);

  await JobQueue.stop();

  assert.equal(slowFinished, true);
});
