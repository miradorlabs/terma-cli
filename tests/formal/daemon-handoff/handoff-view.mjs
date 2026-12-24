export const title = "Relay daemon locking, supersede handoff, routing gate, and shutdown";

const relayStatus = (v) => {
  const active = [];
  const waiting = [];
  const spawning = [];
  const afterUp = [];
  for (const [pid, pc] of Object.entries(v.procPc || {})) {
    const ver = v.procVer?.[pid];
    const tag = ver === 1 ? "pre-routing" : `routing v${ver}`;
    if (pc === "running") active.push(`relay ${pid} (${tag})`);
    else if (pc === "starting" || pc === "locked_dirty") active.push(`relay ${pid} starting`);
    else if (pc.startsWith("shut_") || pc === "unlinked_run") active.push(`relay ${pid} stopping`);
    else if (pc === "follow_wait") waiting.push(`follower ${pid}`);
    else if (pc === "service_wait") waiting.push(`service ${pid}`);
    else if (pc === "init") spawning.push(`relay ${pid} spawning`);
    else if (pc === "after_update") afterUp.push(`relay ${pid} refreshing`);
    else if (pc === "after_supersede") afterUp.push(`relay ${pid} superseding the relay that took over`);
  }
  const parts = [];
  if (active.length > 0) parts.push(active.join(" + "));
  else if (v.lockHolder === -1) parts.push("gate holds lock");
  else parts.push("no relay");
  if (waiting.length > 0) parts.push(`waiting: ${waiting.join(", ")}`);
  if (spawning.length > 0) parts.push(spawning.join(", "));
  if (afterUp.length > 0) parts.push(afterUp.join(", "));
  return parts.join(" | ");
};

const gateLabel = (pc) => {
  switch (pc) {
    case "idle":
      return "";
    case "ensure_check":
    case "ensure_supersede":
    case "ensure_wait1":
      return "gate: ensure routing";
    case "ensure_pid_read":
    case "ensure_pid_settle":
    case "ensure_signal":
    case "ensure_wait2":
      return "gate: fallback SIGTERM";
    case "try_lock":
    case "stop_and_lock":
    case "sal_pid_settle":
    case "sal_signal":
      return "gate: taking lock";
    case "in_gate":
      return "gate: running fn";
    case "unlock_restart":
      return "gate: restarting relay";
    case "done_ok":
      return "gate: done";
    case "done_err":
      return "gate: error";
    default:
      return `gate: ${pc}`;
  }
};

export const state = (v) => {
  const bits = [relayStatus(v)];
  const g = gateLabel(v.gatePc);
  if (g) bits.push(g);
  if (v.handoffPending) bits.push("handoff pending");
  const bad = [];
  if (v.wrongPidSignaled) bad.push("WRONG-PID");
  if (v.postEngineExport) bad.push("POST-ENGINE");
  if (v.droppedNonPolicyHoldOnUpdate) bad.push("DROPPED-HOLD");
  if (v.clobberedExternalBinary) bad.push("CLOBBERED-BIN");
  if (v.sleptUntilGrace) bad.push("SLEPT-GRACE");
  if (bad.length > 0) bits.push(`BAD(${bad.join(",")})`);
  return bits.join(" | ");
};

const labels = {
  RelayInitCheck: "relay checks locks on start",
  RelayWaitAcquireLock: "waiting relay acquires lock",
  RelayFollowTimeout: "stale --follow times out and exits",
  RelayWaitSigterm: "waiting relay stops on SIGTERM",
  RelayClearStaleRunFile: "relay clears stale daemon.json and listens",
  RelayWriteRunFile: "relay writes daemon.json and serves",
  RunFileLost: "daemon.json is emptied or removed under a running relay",
  RelayRestoreRunFile: "relay writes its daemon.json back",
  RelayCrash: "relay crashes leaving stale daemon.json",
  RelayWatchSetupGone: "relay stops (setup removed)",
  RelayWatchSigterm: "relay receives SIGTERM",
  RelayWatchStopFile: "relay reads stop file",
  RelayWatchReplaceFile: "relay reads replace file",
  RelayWatchReceiveUpdate: "relay receives update pass",
  RelayWatchUpdateQuiesce: "relay quiesces for self-update",
  RelayWatchReplaceExit: "relay steps aside for newer release",
  RelayWatchServeFailed: "listener fails unexpectedly",
  RelayFastUnlinkRunFile: "relay removes daemon.json",
  ShutCloseListener: "close listener and drain Serve",
  ShutAwaitFresh: "wait for accepted fresh conns",
  ShutHttpTimeout: "HTTP shutdown timeout forces Close",
  ShutCancelBeforeOpenWait: "cancel engine before open.Wait",
  ShutOpenDone: "all HTTP conns closed, cancel engine",
  EngineShutdownStart: "sweep, drop held parts, close stopping",
  SenderWakeOnStop: "sleeping sender wakes on stopping",
  SenderCheckExit: "sender sees stopping and exits",
  SenderStartPost: "sender starts upstream POST",
  SenderPostFinish: "upstream POST finishes",
  EngineGraceTimeout: "grace timeout cancels sendCtx",
  SenderCancelOnSendCtx: "sender exits on sendCtx cancel",
  EngineFinish: "all senders done, engine exits",
  ShutEngineDone: "engine exited, wait for workers",
  ShutWorkersDone: "workers done, remove daemon.json",
  RelayUnlockAndExit: "relay unlocks daemon.lock and exits",
  RelayAfterUpdateSpawn: "afterRelay calls RespawnFrom",
  RelayAfterSupersede: "afterRelay supersedes the relay that took over",
  HttpFreshEnterHandler: "fresh conn enters export handler",
  HttpAcceptNew: "new HTTP export arrives",
  HttpFinishExport: "HTTP export finishes",
  HttpCloseConn: "HTTP connection closes",
  RelaySweepRegularHold: "sweep drains regular held parts",
  RelayUpdateTimerPass: "update quiet/pause timer advances",
  UpdaterAcquireLock: "updater checks lock and begins install",
  UpdaterFinishApply: "updater finishes installing binary",
  UpdaterSendPass: "updater sends pass to watch()",
  UpdaterExitOnCancel: "updater exits on engine cancel",
  ExtInstallReplaceBinary: "external install replaces binary on disk",
  SupervisorStartChild: "supervisor starts service relay",
  SupervisorObserveExit: "supervisor sees service exit",
  HookStart: "hook starts SpawnFrom",
  HookTryLock: "hook checks daemon.lock",
  HookSupersedeRead: "hook reads RunningRelay",
  HookSupersedeAct: "hook writes replace file and calls follow()",
  StopStart: "Stop(dir) starts",
  StopPidRead: "Stop reads daemon.json PID",
  StopPidSettle: "Stop finishes 25ms settle check",
  StopSendSignal: "Stop signals target PID",
  StopWaitFinish: "Stop finishes waiting",
  GateStart: "routing gate starts",
  GateEnsureCheck: "EnsureRoutingRelay checks pre-routing status",
  GateEnsureSupersede: "EnsureRoutingRelay supersedes pre-routing relay",
  GateEnsureWait1Ok: "pre-routing relay is gone",
  GateEnsureWait1Timeout: "awaitPreRoutingGone times out",
  GateEnsurePidRead: "EnsureRoutingRelay reads relayPID",
  GateEnsurePidSettle: "EnsureRoutingRelay finishes settle",
  GateEnsureSignal: "EnsureRoutingRelay sends SIGTERM",
  GateEnsureWait2: "EnsureRoutingRelay confirms pre-routing gone",
  GateTryLock: "WithRoutingRelayGate tries daemon.lock",
  GateStopAndLockTry: "stopAndLock polls daemon.lock",
  GateStopAndLockSettle: "stopAndLock finishes settle",
  GateStopAndLockSignal: "stopAndLock signals lock holder",
  GateFinishAndUnlock: "gate finishes fn() and unlocks",
  GateRestartRelay: "gate restarts stopped relay",
  SetupRemoved: "setup token removed",
  Done: "quiescent",
};

export const step = (action) => {
  const base = action.replace(/[PHCS]$/, "");
  return labels[action] ?? labels[base] ?? action;
};

export const group = (v) => {
  if (
    v.wrongPidSignaled ||
    v.postEngineExport ||
    v.droppedNonPolicyHoldOnUpdate ||
    v.clobberedExternalBinary ||
    v.sleptUntilGrace
  ) {
    return "violation";
  }
  if (v.gatePc === "in_gate") return "gated";
  if (v.handoffPending) return "handoff";
  return "normal";
};

export const colors = {
  normal: "blue",
  gated: "purple",
  handoff: "orange",
  violation: "pink",
};
