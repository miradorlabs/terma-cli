export const title = "Bounded parallel discovery scan and cancel/drain";

export const state = (v) => {
  const vals = Object.values(v.resState);
  const buffered = vals.filter((s) => s === "scanned" || s === "skipped" || s === "canceled_read").length;
  const scanning = Object.values(v.wPC).filter((p) => p === "scanning").length;
  const mode = v.workCtxCancelled ? "cancelled" : "running";
  return `${mode} | consumer=${v.consumerPC}(${v.nextGet}) feeder=${v.feederPC} slots=${v.slots} buf=${buffered} scan=${scanning}`;
};

const labels = {
  FeederAcquireSlot: "feeder takes window slot",
  FeederTakeCancel: "feeder sees workCtx cancelled",
  FeederBackfillStep: "feeder backfills canceled result",
  FeederFinish: "feeder closes jobs channel",
  WorkerTakeJob: "worker takes job from channel",
  WorkerFinishScan: "worker finishes file scan",
  WorkerExit: "worker exits closed jobs channel",
  ConsumerGetResult: "merge reads next ordered result",
  ConsumerReleaseSlot: "merge frees window slot",
  ConsumerReleaseSlotEarly: "merge frees slot before reading result",
  ConsumerGetAfterEarlyRelease: "merge reads result after early slot release",
  ConsumerStartEarlyStop: "caller invokes stop()",
  ConsumerFinishStop: "stop() completes wg.Wait()",
  ExternalCtxCancel: "caller cancels ctx",
  Terminated: "discovery finished cleanly",
};

export const step = (action) => labels[action] ?? labels[action.replace(/W$/, "")] ?? action;

export const group = (v) => (v.workCtxCancelled ? "stopping" : "scanning");
export const colors = { scanning: "blue", stopping: "orange" };
