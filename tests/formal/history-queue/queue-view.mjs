export const title = "History session queue, parent ordering, and crash/resume ledger";

const hasTag = (tags, name) => Array.isArray(tags) && tags.includes(name);

const countDone = (tagsMap) =>
  Object.values(tagsMap).filter((t) => hasTag(t, "done")).length;

const isDisjoint = (tagsMap) =>
  Object.values(tagsMap).every((t) => !Array.isArray(t) || t.length <= 1);

const attemptsOf = (map, k) => (map && map[k]) || 0;

const crashSafe = (v) => {
  const keys = Object.keys(v.sentData);
  for (const k of keys) {
    const dt = v.diskTags[k] || [];
    if (v.sentData[k] && dt.length === 0) return false;
    if (hasTag(v.memTags[k], "done") && !(hasTag(dt, "done") || hasTag(dt, "in_progress"))) {
      return false;
    }
    if (hasTag(v.memTags[k], "in_progress") &&
        (!hasTag(dt, "in_progress") || attemptsOf(v.diskAttempts, k) !== attemptsOf(v.memAttempts, k))) {
      return false;
    }
  }
  if (v.queuePC === "flushed") {
    if (v.unsaved !== 0) return false;
    for (const k of keys) {
      const m = [...(v.memTags[k] || [])].sort().join(",");
      const d = [...(v.diskTags[k] || [])].sort().join(",");
      if (m !== d) return false;
      if (attemptsOf(v.diskAttempts, k) !== attemptsOf(v.memAttempts, k)) return false;
    }
  }
  return true;
};

const attemptsBounded = (v) =>
  Object.keys(v.memTags || {}).every((k) =>
    (hasTag(v.memTags[k], "in_progress") || attemptsOf(v.memAttempts, k) === 0) &&
    (hasTag(v.diskTags[k], "in_progress") || attemptsOf(v.diskAttempts, k) === 0));

const noFalseStrike = (v) =>
  Object.keys(v.sentData || {}).every((k) => {
    const kind = (v.failKind && v.failKind[k]) || "none";
    if (hasTag(v.memTags[k], "failed") && v.sentData[k] && kind === "none") return false;
    if (hasTag(v.memTags[k], "in_progress") && !v.sentData[k] &&
        attemptsOf(v.memAttempts, k) !== attemptsOf(v.runInitAttempts, k)) {
      return false;
    }
    return true;
  });

const poisonQuarantined = (v) =>
  Object.keys(v.failKind || {}).every((k) =>
    v.failKind[k] !== "local" || (hasTag(v.memTags[k], "failed") && hasTag(v.diskTags[k], "failed")));

const strikesBounded = (v) => (v.strikesSinceDone ?? 0) <= 1;

const settledAccurate = (v) => {
  if ((v.queuePC === "dispatchDone" || v.queuePC === "flushed") &&
      (v.resultKind === "ok" || v.resultKind === "stopped")) {
    const keys = Object.keys(v.accounted);
    if (keys.some((k) => v.accounted[k] !== 1)) return false;
    if (v.resultKind === "ok" && keys.some((k) => !v.settled[k])) return false;
  }
  return true;
};

const noWorkerLeaks = (v) => {
  if (v.queuePC === "dispatchDone" || v.queuePC === "flushed") {
    return Object.values(v.wPC).every((p) => p === "done");
  }
  return true;
};

export const state = (v) => {
  const bad = [];
  if (v.badChildBeforeParent) bad.push("child before parent");
  if (!settledAccurate(v)) bad.push("bad settled count");
  if (!isDisjoint(v.memTags) || !isDisjoint(v.diskTags)) bad.push("overlapping RouteState");
  if (!crashSafe(v)) bad.push("crash loses state");
  if (!noWorkerLeaks(v)) bad.push("leaked worker");
  if (!attemptsBounded(v)) bad.push("strike count outside InProgress");
  if (!noFalseStrike(v)) bad.push("strike without a qualifying 5xx failure");
  if (!poisonQuarantined(v)) bad.push("local error left session unfinished");
  if (!strikesBounded(v)) bad.push("two strikes without an upload between");
  const badTag = bad.length > 0 ? ` [VIOLATION: ${bad.join(", ")}]` : "";
  const run = (v.runNum ?? 1) > 1 ? ` (run #${v.runNum})` : "";

  if (v.queuePC === "crashed") {
    return `Crashed (disk preserves resumable state)${badTag}`;
  }
  if (v.queuePC === "flushed") {
    if (v.resultKind === "stopped") return `Finished: route stopped and flushed${run}${badTag}`;
    if (v.resultKind === "error") return `Finished: aborted on error and flushed${run}${badTag}`;
    return `Finished: all sessions done and flushed${run}${badTag}`;
  }
  if (v.queuePC === "dispatchDone") {
    return v.unsaved > 0
      ? `Pool exited (done batch awaiting flush)${badTag}`
      : `Pool exited (disk already synced)${badTag}`;
  }
  if (v.workCtxCancelled) {
    return `Stopping workers after stop or cancel${badTag}`;
  }
  if (countDone(v.memTags) > 0 && v.unsaved > 0) {
    return `Uploading (done buffered before batch flush)${badTag}`;
  }
  if (Object.values(v.wPC).some((p) => p === "waitParent")) {
    return `Uploading (child waiting for parent)${badTag}`;
  }
  return `Uploading sessions${badTag}`;
};

const labels = {
  WorkerTakeJob: "take next session",
  WorkerExit: "worker exits closed queue",
  WorkerWaitParent: "parent finishes; child unblocks",
  WorkerStartUpload: "start session upload",
  WorkerDropCanceled: "drop session on cancel",
  WorkerCancelPreSend: "cancel before send",
  WorkerPreSendSkip: "skip session before send",
  WorkerPreSendStop: "route stops before send",
  WorkerPreSendFatal: "fatal error before send",
  WorkerMarkInProgress: "markInProgress saves to disk",
  WorkerCancelUpload: "cancel in-flight upload",
  WorkerDone: "mark done (batched save)",
  WorkerPostSendSkip: "skip active after send",
  WorkerPermFail: "permanent error marks failed",
  WorkerPostSendStop: "route stops after send",
  WorkerPostSendFatal: "fatal error after send",
  WorkerTransientFail: "all retries got 5xx: strike or set aside",
  WorkerRecord: "record outcome and close finished",
  PoolFinish: "join workers and tally remaining",
  RunFlush: "flush buffered done to disk",
  ExternalCancel: "caller cancels context",
  ProcessCrash: "process crashes (SIGKILL)",
  NextRun: "next history upload run reloads state",
  Terminated: "queue finished",
};

export const step = (action) => labels[action] ?? labels[action.replace(/W$/, "")] ?? action;

export const group = (v) => {
  if (v.queuePC === "crashed") return "crashed";
  if (v.queuePC === "flushed") return "done";
  if (v.queuePC === "dispatchDone") return "flushing";
  if (v.workCtxCancelled) return "stopping";
  return "running";
};

export const colors = {
  running: "blue",
  stopping: "orange",
  flushing: "purple",
  done: "teal",
  crashed: "tan",
};
