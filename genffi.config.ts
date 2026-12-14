import type { Config } from "genffi";

export default {
  outDir: ".",
  verbose: true,

  go: {
    path: ".",
    module: "github.com/ldproxy/xtralink",
    api: {
      pkg: "ffi/api",
    },
    cgo: {
      pkg: "ffi/clib",
      init: true,
    },
    impl: {
      pkg: "ffi/impl",
    },
    model: {
      pkg: "model",
    },
  },

  //schema: { label: "Example JSON Schema" },

  ts: {
    path: "ffi/node",
    api: {},
  },

  java: {
    path: "ffi/java/src/main/java",
    pkg: "de.ii.xtralink.jobs",
    api: {
      pkg: "de.ii.xtralink.jobs.internal",
    },
  },
} satisfies Config;

export namespace GenModel {
  export namespace Enums {
    export enum Status {
      ACCEPTED = "ACCEPTED",
      RUNNING = "RUNNING",
      SUCCESSFUL = "SUCCESSFUL",
      FAILED = "FAILED",
      DISMISSED = "DISMISSED",
    }

    export enum ProgressOperation {
      ADD = "ADD",
      SUBTRACT = "SUBTRACT",
    }

    export enum Result {
      SUCCESS = "SUCCESS",
      FAILURE = "FAILURE",
      RETRY = "RETRY",
      ONHOLD = "ONHOLD",
    }

    export enum Queue {
      LOCAL = "LOCAL",
      REDIS = "REDIS",
      RPC = "RPC",
    }

    export enum OnConflict {
      QUEUE = "queue",
      SKIP_NEW = "skipNew",
      SKIP_WAITING = "skipWaiting",
      FAIL = "fail",
    }
  }

  export namespace Config {
    export type JobProgress = {
      /** @TJS-type integer */
      current: number;
      /** @TJS-type integer */
      total: number;
      /** @TJS-type integer */
      percent: number;
      details: { [key: string]: any };
    };
    export type InitProgress = {
      /** @TJS-type integer */
      total: number;
      details: { [key: string]: any };
    };
    export type SetOutputs = {
      outputs: { [key: string]: any };
    };
    export type JobSequence = {
      /** @TJS-type integer */
      current: number;
      /** @TJS-type integer */
      remaining: number;
    };
    export type OutputValue = {
      value: any;
      href: string;
      kind: string;
    };
    export type ProgressUpdate = {
      path: string;
      operation: Enums.ProgressOperation;
    };
    export type QueueConfiguration = {
      /** @TJS-type integer */
      concurrency: number;
      executor: string;
      queue: Enums.Queue;
      /** @optional */
      cluster?: string;
      /** host:port entries; more than one switches to cluster mode */
      redis: string[];
      /**
       * For a cluster reached through a single address.
       * @default false
       */
      redisClusterMode?: boolean;
      /** @optional */
      redisUser?: string;
      /** @optional */
      redisPassword?: string;
      /**
       * @default 0
       * @TJS-type integer
       */
      redisDb?: number;
      /**
       * Present, even empty, turns TLS on.
       * @optional
       */
      redisTls?: RedisTls;
      /**
       * JSON-RPC endpoint of a remote queue, required for queue RPC (s. lib/jobs/rpc.go).
       * @optional
       */
      rpcUrl?: string;
    };
    export type RedisTls = {
      /** PEM file the server certificate is verified against, instead of the system roots. @optional */
      ca?: string;
      /** PEM file of a client certificate, with key. @optional */
      cert?: string;
      /** @optional */
      key?: string;
      /** @optional */
      serverName?: string;
      /** @optional */
      insecureSkipVerify?: boolean;
    };

    export type BaseJob = {
      id: string;
      kind: string;
      createdAt: bigint;
      startedAt: bigint;
      updatedAt: bigint;
      finishedAt: bigint;
      /** @TJS-type integer */
      priority: number;
      progress: JobProgress;
      status: Enums.Status;
      errors: string[];
      context: { [key: string]: any };
    };

    export type PartialJob = BaseJob & {
      partOf: string;
      executor: string;
      onHold: boolean;
      progressUpdates: ProgressUpdate[];
      /**
       * @TJS-type integer
       * @optional
       */
      sequence: number;
    };

    export type Job = BaseJob & {
      label: string;
      description: string;
      inputs: { [key: string]: any };
      outputs: { [key: string]: any };
      /** @optional */
      setup: PartialJob;
      /** @optional */
      cleanup: PartialJob;
      partials: string[];
      followUps: Job[];
      /** @optional */
      sequence: JobSequence;
      /**
       * @TJS-type integer
       * @optional
       */
      ttlSeconds: number;
      /**
       * At most one Job of this kind is active at a time, per cluster.
       * @optional
       */
      exclusive: boolean;
      /**
       * Which waiting Job of an exclusive kind runs next. Unset means queue;
       * fail rejects the Job with 409 when its slot is taken.
       * @optional
       */
      onConflict: Enums.OnConflict;
      /**
       * Output keys handed to the next Job of this kind as inputs._previous.
       * Requires exclusive.
       * @optional
       */
      carryOutputs: string[];
      /**
       * The resolved exclusive key: Jobs with the same key share one slot,
       * across kinds.
       * @optional
       */
      exclusiveKey: string;
    };

    export type JobConfiguration = {
      kind: string;
      /** @TJS-type integer */
      priority: number;
      label: string;
      description: string;
      inputs: { [key: string]: any };
      context: { [key: string]: any };
      progress: JobProgress;
      setup: boolean;
      cleanup: boolean;
      partials: string[];
      sequential: boolean;
      followUps: JobConfiguration[];
      /**
       * @TJS-type integer
       * @optional
       */
      ttlSeconds: number;
      /**
       * At most one Job of this kind is active at a time, per cluster.
       * @optional
       */
      exclusive: boolean;
      /**
       * Which waiting Job of an exclusive kind runs next. Unset means queue;
       * fail rejects the Job with 409 when its slot is taken.
       * @optional
       */
      onConflict: Enums.OnConflict;
      /**
       * Output keys handed to the next Job of this kind as inputs._previous.
       * Requires exclusive.
       * @optional
       */
      carryOutputs: string[];
      /**
       * A template over inputs (e.g. nba-${inputs.id}), resolved on push:
       * Jobs with the same key share one slot, across kinds. Requires
       * exclusive.
       * @optional
       */
      exclusiveKey: string;
    };

    export type PartialJobConfiguration = {
      kind: string;
      /** @TJS-type integer */
      priority: number;
      partOf: string;
      progress: JobProgress;
      progressUpdates: ProgressUpdate[];
      /**
       * @TJS-type integer
       * @optional
       */
      sequence: number;
      context: { [key: string]: any };
    };

    export type RunState = {
      jobId: string;
      finishedAt: bigint;
      outputs: { [key: string]: any };
    };

    export type JobResult = {
      status: Enums.Result;
      messages: string[];
    };

    export type JobList = {
      jobs: Job[];
    };

    export type PartialJobList = {
      partialJobs: PartialJob[];
    };
  }
}

export namespace GenApi {
  export type int = number & { readonly __int: unique symbol };

  /**
   * @listener
   */
  export interface JobListener {
    onProgress: (job: GenModel.Config.Job) => void;
  }

  /**
   * @listener
   */
  export interface CancelListener {
    onCancel: (jobId: string) => void;
  }

  /**
   * @listener
   */
  export interface JobProcessor {
    /**
     * @throws
     */
    process: (
      partialJob: GenModel.Config.PartialJob,
      job: GenModel.Config.Job,
    ) => GenModel.Config.JobResult;
  }

  /**
   * The one globally reachable object. `InitLibrary()` creates it by calling
   * `clib.NewInit()`, which you have to write by hand — it is the single obligation
   * genffi places on the implementation side.
   * @singleton
   */
  export interface JobQueue {
    /**
     * @throws
     */
    start: (cfg: GenModel.Config.QueueConfiguration) => void;

    stop: () => Promise<void>;

    push: (
      job: GenModel.Config.JobConfiguration,
      onProgress: JobListener,
    ) => GenModel.Config.Job;

    pushPartial: (
      partialJob: GenModel.Config.PartialJobConfiguration,
    ) => GenModel.Config.PartialJob;

    repushPartial: (id: string) => GenModel.Config.PartialJob;

    waitFor: (id: string) => Promise<GenModel.Config.Job>;

    waitForPartial: (id: string) => Promise<GenModel.Config.PartialJob>;

    init(id: string, progress: GenModel.Config.InitProgress): void;

    updatePartial(id: string, delta: int): void;

    outputs(id: string, outputs: GenModel.Config.SetOutputs): void;

    cancel(id: string): boolean;

    delete(id: string): Promise<boolean>;

    /**
     * @optional
     */
    get: (id: string) => GenModel.Config.Job;

    /**
     * @optional
     */
    getPartial: (id: string) => GenModel.Config.PartialJob;

    list: () => GenModel.Config.JobList;

    taken: () => GenModel.Config.PartialJobList;

    failed: () => GenModel.Config.PartialJobList;

    /**
     * Handles one JSON-RPC 2.0 request against this queue (s.
     * lib/jobs/rpc.go) and returns the response. Only a started LOCAL queue
     * is served; any other answers with a JSON-RPC error.
     */
    rpc: (request: string) => string;

    /**
     * @throws
     */
    register: (jobType: string, priority: int, processor: JobProcessor) => void;

    onCancel: (listener: CancelListener) => void;
  }
}
