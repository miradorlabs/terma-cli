export const title = "Parallel holdings check, shared 429 pauseGate, and cancel drain";

const errorCauseOk = (v) => {
  if (v.callerPC === "done" && v.anyRealErr && !v.extCancelled) {
    return v.returnedErr === "err_chunk" || v.returnedErr === "err_budget";
  }
  return true;
};

const noWorkerLeaks = (v) => {
  if (v.callerPC === "done") {
    return Object.values(v.wPC).every((p) => p === "done");
  }
  return true;
};

export const state = (v) => {
  const bad = [];
  if (v.badReqWhileGated) bad.push("request while gated");
  if (v.returnedHeldPartial) bad.push("partial HeldSet");
  if (!errorCauseOk(v)) bad.push("lost error cause");
  if (!noWorkerLeaks(v)) bad.push("leaked worker");
  const badTag = bad.length > 0 ? ` [VIOLATION: ${bad.join(", ")}]` : "";

  if (v.callerPC === "done") {
    return v.returnedErr === "none"
      ? `Check succeeded (complete HeldSet)${badTag}`
      : `Check failed (empty HeldSet, error kept)${badTag}`;
  }
  if (v.workCtxCancelled) {
    return `Cancelling workers after error or cancel${badTag}`;
  }
  if (v.now < v.trueGateUntil) {
    return `Rate-limited (shared pauseGate active)${badTag}`;
  }
  if (Object.values(v.wPC).some((p) => p === "inFlight")) {
    return `Fetching holdings chunks in parallel${badTag}`;
  }
  return `Dispatching holdings chunks${badTag}`;
};

const labels = {
  WorkerTakeFilter: "take filter chunk",
  WorkerExit: "worker exits closed jobs",
  GateCheck: "check pauseGate",
  GateSleepWake: "wake from gate.wait sleep",
  GetPage200: "server returns holdings page",
  GetPage429: "server returns 429/503",
  GetPageChunkErr: "server returns chunk error",
  ThrottleSleepWake: "429 sleep ends and calls passed",
  WorkerPropagateErr: "cancel(err) propagates failure",
  CancelActiveWorker: "abort worker on cancel",
  CallerFinish: "join workers and return HeldSet",
  ExternalCancel: "caller cancels context",
  Tick: "clock advances 1 tick",
  Terminated: "holdings check finished",
};

const countPC = (v, name) => Object.values(v.wPC).filter((p) => p === name).length;

export const step = (action, from, to) => {
  const base = action.replace(/W$/, "");
  if (base === "GateCheck" && from && to) {
    if (countPC(to, "gateSleep") > countPC(from, "gateSleep")) return "gate active: worker sleeps";
    if (countPC(to, "cancelling") > countPC(from, "cancelling")) return "cancel before request";
    return "gate clear: send GET";
  }
  if (base === "GetPage429" && from && to) {
    if (countPC(to, "cancelling") > countPC(from, "cancelling")) return "429 exhausts throttle budget";
    return "429 holds shared pauseGate";
  }
  return labels[action] ?? labels[base] ?? action;
};

export const group = (v) => {
  if (v.callerPC === "done") return "done";
  if (v.workCtxCancelled) return "cancelling";
  if (v.now < v.trueGateUntil) return "throttled";
  return "active";
};

export const colors = {
  active: "blue",
  throttled: "orange",
  cancelling: "tan",
  done: "teal",
};
