import { test } from "node:test";
import assert from "node:assert/strict";
import { JobQueue } from "../node/api.ts";
import type { GenModel } from "../../genffi.config.ts";

// Its own file, so its own process: the JobQueue only starts once.
test("start refuses a Redis TLS file that does not exist", () => {
  const cfg = {
    concurrency: 1,
    executor: "node-test",
    queue: "REDIS",
    redis: ["localhost:6379"],
    redisUser: "xtralink",
    redisPassword: "secret",
    redisTls: { ca: "/does/not/exist.pem" },
  } as unknown as GenModel.Config.QueueConfiguration;

  assert.throws(() => JobQueue.start(cfg), /redis\.tls: ca:/);
});
