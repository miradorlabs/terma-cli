--------------------------- MODULE DaemonHandoff ---------------------------
(***************************************************************************)
(* Relay daemon singleton locking, supersede / --follow handoff,           *)
(* WithRoutingRelayGate / EnsureRoutingRelay, service supervision,         *)
(* self-update quiesce (Quiesce / QuiesceDroppingPolicyWaits), and         *)
(* graceful shutdown (listener -> fresh conns -> HTTP -> open.Wait ->      *)
(* engine / outbox senders -> workers.Wait) in terma-cli.                  *)
(*                                                                         *)
(* Sync commit: b0533ad9 (F1, F2, F4 fixed) + F3 fix + lost-record fix    *)
(*                                                                         *)
(* Code map:                                                               *)
(*   RelayInitCheck             internal/relay/daemon/run.go:63-86         *)
(*                              internal/relay/daemon/follow.go:31-39      *)
(*                              internal/relay/daemon/lock.go:23-37        *)
(*   RelayWaitAcquireLock       internal/relay/daemon/lock.go:32-44        *)
(*                              internal/relay/daemon/follow.go:41-50      *)
(*   RelayFollowTimeout         internal/relay/daemon/follow.go:38,51-66   *)
(*                              internal/relay/daemon/lock.go:39-40        *)
(*   RelayWaitSigterm           internal/relay/daemon/lock.go:39-40        *)
(*                              internal/relay/daemon/follow.go:41-44,52-54*)
(*   RelayClearStaleRunFile     internal/relay/daemon/run.go:91-115        *)
(*   RelayWriteRunFile          internal/relay/daemon/run.go:121-125       *)
(*   RelayRestoreRunFile        internal/relay/daemon/run.go:347           *)
(*   RoutingLockHeld            internal/relay/daemon/run.go:95-108,346    *)
(*   PreRoutingGone             internal/relay/daemon/lifecycle.go:241-249 *)
(*                              internal/cli/hook.go:170-173               *)
(*   RelayWatch*                internal/relay/daemon/run.go:289-354       *)
(*                              internal/relay/run.go:135-170              *)
(*   RelayUnlinkRunFile         internal/relay/daemon/run.go:125           *)
(*   RelayUnlockAndExit         internal/relay/daemon/run.go:60-62,90      *)
(*                              internal/cli/relay_run.go:108-127          *)
(*   RelayAfterUpdateSpawn      internal/cli/relay_run.go:116-118          *)
(*                              internal/relay/daemon/lifecycle.go:331-341 *)
(*   RelayAfterSupersede        internal/relay/daemon/lifecycle.go:122-143 *)
(*   HookStart / HookTryLock    internal/relay/daemon/lifecycle.go:95-110  *)
(*   HookSupersedeRead / Act    internal/relay/daemon/lifecycle.go:122-143 *)
(*                              internal/relay/daemon/lifecycle.go:260-275 *)
(*   SupervisorStart / Restart  internal/relay/daemon/supervise.go:19-71   *)
(*                              internal/cli/relay_supervise.go:53-70      *)
(*   StopStart / PidRead /      internal/relay/daemon/lifecycle.go:25-91   *)
(*     PidSettle / Signal / Wait                                           *)
(*   GateStart / Ensure*        internal/relay/daemon/lifecycle.go:149-176 *)
(*                              internal/relay/daemon/lifecycle.go:241-260 *)
(*   GateTryLock / StopAndLock* internal/relay/daemon/lifecycle.go:178-239 *)
(*   GateExit / UnlockRestart   internal/relay/daemon/lifecycle.go:209-219 *)
(*   ShutCloseListener / Fresh  internal/relay/daemon/run.go:166-170       *)
(*                              internal/relay/daemon/accept.go:18-71      *)
(*   ShutHttp* / OpenDone       internal/relay/daemon/run.go:129-143,171-177*)
(*                              internal/relay/relay.go:202-229            *)
(*   EngineShutdown* / Grace    internal/relay/run.go:27-41                *)
(*   Sender*                    internal/relay/forward.go:106-261          *)
(*                              internal/relay/projectsender.go:158-277    *)
(*   Updater* / ExtUpdate*      internal/relay/daemon/update.go:28-69      *)
(*                              internal/cli/relay_run.go:136-154          *)
(*                              internal/selfupdate/auto.go:12-18,50-143   *)
(*                              internal/selfupdate/attempt.go:22-79       *)
(*                              internal/selfupdate/selfupdate.go:223-229  *)
(***************************************************************************)
EXTENDS Integers, FiniteSets, TLC

CONSTANTS
    MaxProcs,                 \* bound on relay process PIDs (1..MaxProcs)
    InitRelayKind,            \* "none" | "hook" | "service"
    InitRelayVer,             \* 0 (none) | 1 (pre-routing) | 2..4 (routing)
    InitHolding,              \* TRUE if initial relay may hold parts
    GateMode,                 \* "none" | "ensure_only" | "gate"
    GateVer,                  \* version used by EnsureRoutingRelay / WithRoutingRelayGate
    EnableStop,               \* TRUE to allow Stop(dir) actor
    Hook1Ver,                 \* 0 (disabled) or version 2..4 for hook spawner 1
    Hook2Ver,                 \* 0 (disabled) or version 2..4 for hook spawner 2
    Hook3Ver,                 \* 0 (disabled) or version 2..4 for hook spawner 3
    EnableService,            \* TRUE if service supervisor is installed (serviceRunsThis)
    EnableUpdate,             \* TRUE to enable Updater.Run + selfupdate.auto
    EnableExtUpdate,          \* TRUE to allow concurrent external installer replacing exe
    EnableShutdownDetail,     \* TRUE to expand full graceful shutdown + senders + HTTP
    AllowCrash,               \* TRUE to allow SIGKILL crash leaving stale RunFile
    AllowSetupGone,           \* TRUE to allow setup removal (stopSetupGone)
    AllowRecordLoss,          \* TRUE to let daemon.json be emptied or removed under a running relay
    Break                     \* "none" or vacuity break name (see ASSUME)

ASSUME MaxProcs \in Nat \ {0}
ASSUME InitRelayKind \in {"none", "hook", "service"}
ASSUME InitRelayVer \in 0..4
ASSUME InitHolding \in BOOLEAN
ASSUME GateMode \in {"none", "ensure_only", "gate"}
ASSUME GateVer \in 2..4
ASSUME EnableStop \in BOOLEAN
ASSUME Hook1Ver \in 0..4
ASSUME Hook2Ver \in 0..4
ASSUME Hook3Ver \in 0..4
ASSUME EnableService \in BOOLEAN
ASSUME EnableUpdate \in BOOLEAN
ASSUME EnableExtUpdate \in BOOLEAN
ASSUME EnableShutdownDetail \in BOOLEAN
ASSUME AllowCrash \in BOOLEAN
ASSUME AllowSetupGone \in BOOLEAN
ASSUME AllowRecordLoss \in BOOLEAN
ASSUME Break \in {
    "none",
    "noRelayLock",
    "gateSkipsLock",
    "noSettleCheck",
    "noRequestedPidCheck",
    "gateKeepsStaleRunFile",
    "ensureSignalsAnyRelay",
    "noRecordRestore",
    "noRoutingLock",
    "lostRecordReadsAsRouting",
    "noFollowOnSupersede",
    "staleFollowerBlocks",
    "noServiceRestartOnReplaced",
    "noAfterRelaySpawn",
    "afterRelaySpawnFrom",
    "noSrvCloseOnTimeout",
    "noGraceCancel",
    "noStopChanWake",
    "updaterBlockingSend",
    "cancelBeforeOpenWait",
    "quiesceDropsRegularHold",
    "noReplacedCheck"
}

Procs == 1..MaxProcs
NoLock == 0
GateLock == -1
Hooks == {1, 2, 3}
Conns == {1, 2}
Senders == {"idle", "keyless", "backoff"}

ProcKinds == {"none", "hook", "follow", "service"}
ProcPCs == {
    "unspawned", "init", "follow_wait", "service_wait",
    "locked_dirty", "starting", "running",
    "shut_ln", "shut_await_fresh", "shut_http", "shut_engine", "shut_workers",
    "unlinked_run", "after_update", "after_supersede", "exited"
}
StopWhys == {
    "none", "asked", "idle", "replaced", "updated", "updated_other",
    "setup_gone", "serve_failed", "crashed", "already_running", "follow_timeout"
}
GatePCs == {
    "idle", "ensure_check", "ensure_supersede", "ensure_wait1",
    "ensure_pid_read", "ensure_pid_settle", "ensure_signal", "ensure_wait2",
    "try_lock", "stop_and_lock", "sal_pid_settle", "sal_signal",
    "in_gate", "unlock_restart", "done_ok", "done_err"
}
StopPCs == {"idle", "pid_read", "pid_settle", "signal", "wait", "done"}
HookPCs == {"idle", "try_lock", "supersede_read", "supersede_act", "done"}
SvcStates == {"off", "running", "backoff", "done"}
ConnStates == {"closed", "fresh", "inflight", "idle_keepalive"}
SenderPCs == {"sleep_idle", "sleep_keyless", "sleep_backoff", "check_idle", "check_keyless", "posting", "exited"}
UpdaterPCs == {"idle", "wait_tick", "auto_locked", "applying", "sending_pass", "done"}
ExtUpdatePCs == {"idle", "locked", "done"}
CacheStates == {"empty", "begun", "installed", "failed", "stopped"}

NoRunFile == [present |-> FALSE, pid |-> 0, ver |-> 0, routing |-> FALSE, isService |-> FALSE]

VARIABLES
    \* Shared OS / filesystem state
    setupPresent,        \* Token(stateDir) succeeds
    lockHolder,          \* NoLock (0) | p \in Procs | GateLock (-1) (daemon.lock)
    followLockHolder,    \* NoLock (0) | p \in Procs (follower.lock)
    serviceWaitHolder,   \* NoLock (0) | p \in Procs (service-wait.lock)
    runFile,             \* daemon.json record
    replaceFile,         \* 0 or PID written in replace
    stopFile,            \* 0 or PID written in stop
    diskBinaryVer,       \* binary version currently on disk at exe
    updateLockHolder,    \* "none" | "relay" | "external" (update/run.lock)
    updateCache,         \* CacheStates (selfupdate/attempt.go)

    \* Relay processes (slot index == OS PID)
    procKind,            \* [Procs -> ProcKinds]
    procVer,             \* [Procs -> 0..4]
    procPc,              \* [Procs -> ProcPCs]
    procSigterm,         \* [Procs -> BOOLEAN]
    procReplacing,       \* [Procs -> BOOLEAN]
    procUpgraded,        \* [Procs -> BOOLEAN]
    procUpdatedByOther,  \* [Procs -> BOOLEAN]
    procHolding,         \* [Procs -> BOOLEAN]
    procStopWhy,         \* [Procs -> StopWhys]
    procExitRestart,     \* [Procs -> BOOLEAN]
    procFollowTarget,    \* [Procs -> 0..MaxProcs]

    \* Service supervisor (supervise.go / launchd / systemd)
    svcState,            \* SvcStates
    svcChild,            \* 0..MaxProcs (current supervised child PID)

    \* WithRoutingRelayGate / EnsureRoutingRelay actor
    gatePc,              \* GatePCs
    gateRound,           \* 0..2 (outer for range 2 in WithRoutingRelayGate)
    gateStoppedRelay,    \* stoppedRelay bool (lifecycle.go:182, 197)
    gateTargetPid,       \* 0..MaxProcs
    gateSignaled,        \* 0..MaxProcs (signaled in stopAndLock)

    \* Stop(dir) actor
    stopPc,              \* StopPCs
    stopTargetPid,       \* 0..MaxProcs

    \* Hook SpawnFrom / supersede actors
    hookPc,              \* [Hooks -> HookPCs]
    hookObsPid,          \* [Hooks -> 0..MaxProcs]
    hookObsSvc,          \* [Hooks -> BOOLEAN]

    \* Detailed shutdown, HTTP, held parts, outbox senders, self-update
    lnOpen,              \* net.Listener open
    servedDone,          \* srv.Serve(ln) returned
    connState,           \* [Conns -> ConnStates]
    remExports,          \* 0..2 bounded incoming exports in detail mode
    srvShuttingDown,     \* srv.Shutdown called
    srvClosed,           \* srv.Close called on timeout
    heldRegular,         \* 0..1 non-policy held parts
    heldPolicyWait,      \* 0..1 policy-wait held parts (!awaitingPolicy.IsZero())
    quietReached,        \* now - lastSeen >= updateQuiet
    updatePaused,        \* time.Since(upgraded) >= updatePauseWait
    refusing,            \* r.refusing
    engineCtxCanceled,   \* cancel() called (run.go:190)
    stoppingClosed,      \* close(r.stopping) called (relay/run.go:30)
    graceExpired,        \* time.After(r.opts.Grace) fired
    sendCtxCanceled,     \* r.cancelSend() called
    engineDone,          \* close(engine)
    senderPc,            \* [Senders -> SenderPCs]
    updaterPc,           \* UpdaterPCs
    updaterPass,         \* "empty" | "installed" | "replaced"
    updaterLastVer,      \* relayInstalls.last (cli/relay_run.go:157-172)
    updatedChan,         \* "empty" | "installed" | "replaced" (size-1 buffer)
    relayBinaryVer,      \* c.Binary version adopted by running relay
    extUpdatePc,         \* ExtUpdatePCs
    crashUsed,           \* BOOLEAN (at most 1 crash)

    \* Audit / ghost flags for invariants & liveness
    handoffPending,              \* TRUE after stopReplaced/stopUpdated until a relay runs
    wrongPidSignaled,            \* TRUE if Stop/stopAndLock/Ensure/requested killed wrong PID
    postEngineExport,            \* TRUE if HTTP export ran after engineCtxCanceled
    droppedNonPolicyHoldOnUpdate,\* TRUE if Quiesce dropped heldRegular > 0
    clobberedExternalBinary,     \* TRUE if selfupdate overwrote externally replaced exe
    sleptUntilGrace              \* TRUE if sleeping/keyless/backoff sender waited for Grace

vars == <<
    setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
    runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
    procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded,
    procUpdatedByOther, procHolding, procStopWhy, procExitRestart, procFollowTarget,
    svcState, svcChild,
    gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
    stopPc, stopTargetPid,
    hookPc, hookObsPid, hookObsSvc,
    lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
    heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
    engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
    senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc,
    crashUsed,
    handoffPending, wrongPidSignaled, postEngineExport,
    droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
>>

\* Helpers -------------------------------------------------------------------

HookVer(h) == IF h = 1 THEN Hook1Ver ELSE IF h = 2 THEN Hook2Ver ELSE Hook3Ver

ActivePCs == {"starting", "running", "shut_ln", "shut_await_fresh", "shut_http", "shut_engine", "shut_workers"}
IsActiveRelay(p) == procPc[p] \in ActivePCs

HasFreeProc == \E p \in Procs : procPc[p] = "unspawned"
NextFreeProc == CHOOSE p \in Procs :
    procPc[p] = "unspawned" /\ \A q \in Procs : procPc[q] = "unspawned" => p <= q

Running == lockHolder # NoLock
RunningRelayOK == Running /\ runFile.present /\ runFile.pid > 0
\* routing.lock: a routing-capable relay takes it right after it takes daemon.lock and clears a
\* stale daemon.json (run.go:95-100), and releases it just before daemon.lock.
RoutingLockHeld == lockHolder \in Procs /\ procVer[lockHolder] >= 2 /\ procPc[lockHolder] # "locked_dirty"
\* internal/relay/daemon/lifecycle.go:241-249. Hooks withhold claims exactly when this is FALSE
\* (internal/cli/hook.go:170-173).
PreRoutingGone ==
    \/ ~Running
    \/ IF RunningRelayOK THEN runFile.routing
       ELSE IF Break = "noRoutingLock" THEN FALSE
       ELSE IF Break = "lostRecordReadsAsRouting" THEN TRUE
       ELSE RoutingLockHeld
ServiceWaiting == serviceWaitHolder # NoLock

OpenConnsExist == \E c \in Conns : connState[c] # "closed"
FreshConnsExist == \E c \in Conns : connState[c] = "fresh"
InflightConnsExist == \E c \in Conns : connState[c] = "inflight"
AllSendersExited == \A s \in Senders : senderPc[s] = "exited"
SleepingSenderExists == \E s \in Senders : senderPc[s] \in {"sleep_idle", "sleep_keyless", "sleep_backoff"}
AnyRelayRunning == \E p \in Procs : procPc[p] = "running"

\* True while a newly locked relay has not yet run os.Remove(RunFile) at run.go:104.
DirtyLockHolder == (lockHolder \in Procs) /\ (procPc[lockHolder] = "locked_dirty")

\* Spawn helper: allocates NextFreeProc with given kind, ver, followTarget.
SpawnProc(p, kind, ver, target) ==
    /\ procKind' = [procKind EXCEPT ![p] = kind]
    /\ procVer' = [procVer EXCEPT ![p] = ver]
    /\ procPc' = [procPc EXCEPT ![p] = "init"]
    /\ procSigterm' = [procSigterm EXCEPT ![p] = FALSE]
    /\ procReplacing' = [procReplacing EXCEPT ![p] = FALSE]
    /\ procUpgraded' = [procUpgraded EXCEPT ![p] = FALSE]
    /\ procUpdatedByOther' = [procUpdatedByOther EXCEPT ![p] = FALSE]
    /\ procHolding' = [procHolding EXCEPT ![p] = InitHolding]
    /\ procStopWhy' = [procStopWhy EXCEPT ![p] = "none"]
    /\ procExitRestart' = [procExitRestart EXCEPT ![p] = FALSE]
    /\ procFollowTarget' = [procFollowTarget EXCEPT ![p] = target]

\* Begin stopping relay p for stopWhy.
BeginStop(p, why) ==
    /\ procStopWhy' = [procStopWhy EXCEPT ![p] = why]
    /\ procPc' = [procPc EXCEPT ![p] =
            IF EnableShutdownDetail /\ why = "serve_failed" THEN "shut_http"
            ELSE "shut_ln"]

\* Type invariant ------------------------------------------------------------

TypeOK ==
    /\ setupPresent \in BOOLEAN
    /\ lockHolder \in ({NoLock, GateLock} \cup Procs)
    /\ followLockHolder \in ({NoLock} \cup Procs)
    /\ serviceWaitHolder \in ({NoLock} \cup Procs)
    /\ runFile.present \in BOOLEAN
    /\ runFile.pid \in 0..MaxProcs
    /\ runFile.ver \in 0..4
    /\ runFile.routing \in BOOLEAN
    /\ runFile.isService \in BOOLEAN
    /\ replaceFile \in 0..MaxProcs
    /\ stopFile \in 0..MaxProcs
    /\ diskBinaryVer \in 1..4
    /\ updateLockHolder \in {"none", "relay", "external"}
    /\ updateCache \in CacheStates
    /\ procKind \in [Procs -> ProcKinds]
    /\ procVer \in [Procs -> 0..4]
    /\ procPc \in [Procs -> ProcPCs]
    /\ procSigterm \in [Procs -> BOOLEAN]
    /\ procReplacing \in [Procs -> BOOLEAN]
    /\ procUpgraded \in [Procs -> BOOLEAN]
    /\ procUpdatedByOther \in [Procs -> BOOLEAN]
    /\ procHolding \in [Procs -> BOOLEAN]
    /\ procStopWhy \in [Procs -> StopWhys]
    /\ procExitRestart \in [Procs -> BOOLEAN]
    /\ procFollowTarget \in [Procs -> 0..MaxProcs]
    /\ svcState \in SvcStates
    /\ svcChild \in 0..MaxProcs
    /\ gatePc \in GatePCs
    /\ gateRound \in 0..2
    /\ gateStoppedRelay \in BOOLEAN
    /\ gateTargetPid \in 0..MaxProcs
    /\ gateSignaled \in 0..MaxProcs
    /\ stopPc \in StopPCs
    /\ stopTargetPid \in 0..MaxProcs
    /\ hookPc \in [Hooks -> HookPCs]
    /\ hookObsPid \in [Hooks -> 0..MaxProcs]
    /\ hookObsSvc \in [Hooks -> BOOLEAN]
    /\ lnOpen \in BOOLEAN
    /\ servedDone \in BOOLEAN
    /\ connState \in [Conns -> ConnStates]
    /\ remExports \in 0..2
    /\ srvShuttingDown \in BOOLEAN
    /\ srvClosed \in BOOLEAN
    /\ heldRegular \in 0..1
    /\ heldPolicyWait \in 0..1
    /\ quietReached \in BOOLEAN
    /\ updatePaused \in BOOLEAN
    /\ refusing \in BOOLEAN
    /\ engineCtxCanceled \in BOOLEAN
    /\ stoppingClosed \in BOOLEAN
    /\ graceExpired \in BOOLEAN
    /\ sendCtxCanceled \in BOOLEAN
    /\ engineDone \in BOOLEAN
    /\ senderPc \in [Senders -> SenderPCs]
    /\ updaterPc \in UpdaterPCs
    /\ updaterPass \in {"empty", "installed", "replaced"}
    /\ updaterLastVer \in 0..4
    /\ updatedChan \in {"empty", "installed", "replaced"}
    /\ relayBinaryVer \in 1..4
    /\ extUpdatePc \in ExtUpdatePCs
    /\ crashUsed \in BOOLEAN
    /\ handoffPending \in BOOLEAN
    /\ wrongPidSignaled \in BOOLEAN
    /\ postEngineExport \in BOOLEAN
    /\ droppedNonPolicyHoldOnUpdate \in BOOLEAN
    /\ clobberedExternalBinary \in BOOLEAN
    /\ sleptUntilGrace \in BOOLEAN

\* Initial state -------------------------------------------------------------

Init ==
    /\ setupPresent = TRUE
    /\ lockHolder = IF InitRelayKind = "none" THEN NoLock ELSE 1
    /\ followLockHolder = NoLock
    /\ serviceWaitHolder = NoLock
    /\ runFile = IF InitRelayKind = "none" THEN NoRunFile
                 ELSE [present |-> TRUE, pid |-> 1, ver |-> InitRelayVer,
                       routing |-> (InitRelayVer >= 2),
                       isService |-> (InitRelayKind = "service")]
    /\ replaceFile = 0
    /\ stopFile = 0
    /\ diskBinaryVer = IF InitRelayVer > 0 THEN InitRelayVer ELSE 2
    /\ updateLockHolder = "none"
    /\ updateCache = "empty"
    /\ procKind = [p \in Procs |-> IF p = 1 /\ InitRelayKind # "none" THEN InitRelayKind ELSE "none"]
    /\ procVer = [p \in Procs |-> IF p = 1 /\ InitRelayKind # "none" THEN InitRelayVer ELSE 0]
    /\ procPc = [p \in Procs |-> IF p = 1 /\ InitRelayKind # "none" THEN "running" ELSE "unspawned"]
    /\ procSigterm = [p \in Procs |-> FALSE]
    /\ procReplacing = [p \in Procs |-> FALSE]
    /\ procUpgraded = [p \in Procs |-> FALSE]
    /\ procUpdatedByOther = [p \in Procs |-> FALSE]
    /\ procHolding = [p \in Procs |-> IF p = 1 /\ InitRelayKind # "none" THEN InitHolding ELSE FALSE]
    /\ procStopWhy = [p \in Procs |-> "none"]
    /\ procExitRestart = [p \in Procs |-> FALSE]
    /\ procFollowTarget = [p \in Procs |-> 0]
    /\ svcState = IF ~EnableService THEN "off"
                  ELSE IF InitRelayKind = "service" THEN "running"
                  ELSE "backoff"
    /\ svcChild = IF EnableService /\ InitRelayKind = "service" THEN 1 ELSE 0
    /\ gatePc = "idle"
    /\ gateRound = 0
    /\ gateStoppedRelay = FALSE
    /\ gateTargetPid = 0
    /\ gateSignaled = 0
    /\ stopPc = "idle"
    /\ stopTargetPid = 0
    /\ hookPc = [h \in Hooks |-> "idle"]
    /\ hookObsPid = [h \in Hooks |-> 0]
    /\ hookObsSvc = [h \in Hooks |-> FALSE]
    /\ lnOpen = (EnableShutdownDetail /\ InitRelayKind # "none")
    /\ servedDone = FALSE
    /\ connState = [c \in Conns |->
            IF EnableShutdownDetail /\ c = 1 THEN "fresh"
            ELSE IF EnableShutdownDetail /\ c = 2 THEN "idle_keepalive"
            ELSE "closed"]
    /\ remExports = IF EnableShutdownDetail THEN 1 ELSE 0
    /\ srvShuttingDown = FALSE
    /\ srvClosed = FALSE
    /\ heldRegular = IF EnableShutdownDetail /\ InitHolding THEN 1 ELSE 0
    /\ heldPolicyWait = IF EnableShutdownDetail /\ EnableUpdate THEN 1 ELSE 0
    /\ quietReached = FALSE
    /\ updatePaused = FALSE
    /\ refusing = FALSE
    /\ engineCtxCanceled = FALSE
    /\ stoppingClosed = FALSE
    /\ graceExpired = FALSE
    /\ sendCtxCanceled = FALSE
    /\ engineDone = FALSE
    /\ senderPc = [s \in Senders |->
            IF ~EnableShutdownDetail THEN "exited"
            ELSE IF s = "idle" THEN "sleep_idle"
            ELSE IF s = "keyless" THEN "sleep_keyless"
            ELSE "sleep_backoff"]
    /\ updaterPc = IF EnableUpdate /\ InitRelayKind # "none" THEN "wait_tick" ELSE "idle"
    /\ updaterPass = "empty"
    /\ updaterLastVer = 0
    /\ updatedChan = "empty"
    /\ relayBinaryVer = IF InitRelayVer > 0 THEN InitRelayVer ELSE 2
    /\ extUpdatePc = "idle"
    /\ crashUsed = FALSE
    /\ handoffPending = FALSE
    /\ wrongPidSignaled = FALSE
    /\ postEngineExport = FALSE
    /\ droppedNonPolicyHoldOnUpdate = FALSE
    /\ clobberedExternalBinary = FALSE
    /\ sleptUntilGrace = FALSE

\* ===========================================================================
\* 1. RELAY DAEMON LIFECYCLE (run.go, lock.go, cli/relay_run.go)
\* ===========================================================================

\* internal/relay/daemon/run.go:63-86, follow.go:31-39, lock.go:23-37
RelayInitCheckP(p) ==
    /\ procPc[p] = "init"
    /\ IF procKind[p] = "service" /\ ~setupPresent THEN
           \* run.go:67-71: service checks Token(stateDir) before locking
           /\ procPc' = [procPc EXCEPT ![p] = "exited"]
           /\ procStopWhy' = [procStopWhy EXCEPT ![p] = "setup_gone"]
           /\ procExitRestart' = [procExitRestart EXCEPT ![p] = FALSE]
           /\ UNCHANGED <<lockHolder, followLockHolder, serviceWaitHolder>>
       ELSE IF procKind[p] = "follow" THEN
           \* follow.go:31-38: --follow takes FollowLockFile, then polls LockFile
           IF followLockHolder = NoLock THEN
               /\ followLockHolder' = p
               /\ procPc' = [procPc EXCEPT ![p] = "follow_wait"]
               /\ UNCHANGED <<lockHolder, serviceWaitHolder, procStopWhy, procExitRestart>>
           ELSE
               /\ procPc' = [procPc EXCEPT ![p] = "exited"]
               /\ procStopWhy' = [procStopWhy EXCEPT ![p] = "already_running"]
               /\ procExitRestart' = [procExitRestart EXCEPT ![p] = FALSE]
               /\ UNCHANGED <<lockHolder, followLockHolder, serviceWaitHolder>>
       ELSE IF procKind[p] = "service" THEN
           \* run.go:90-94, lock.go:25-37: service tries LockFile, else holds ServiceWaitFile
           IF lockHolder = NoLock \/ Break = "noRelayLock" THEN
               /\ lockHolder' = IF Break = "noRelayLock" THEN lockHolder ELSE p
               /\ procPc' = [procPc EXCEPT ![p] = "locked_dirty"]
               /\ UNCHANGED <<followLockHolder, serviceWaitHolder, procStopWhy, procExitRestart>>
           ELSE
               /\ serviceWaitHolder' = IF serviceWaitHolder = NoLock THEN p ELSE serviceWaitHolder
               /\ procPc' = [procPc EXCEPT ![p] = "service_wait"]
               /\ UNCHANGED <<lockHolder, followLockHolder, procStopWhy, procExitRestart>>
       ELSE
           \* hook relay (poll = 0): try LockFile once or exit AlreadyRunning
           IF lockHolder = NoLock \/ Break = "noRelayLock" THEN
               /\ lockHolder' = IF Break = "noRelayLock" THEN lockHolder ELSE p
               /\ procPc' = [procPc EXCEPT ![p] = "locked_dirty"]
               /\ UNCHANGED <<followLockHolder, serviceWaitHolder, procStopWhy, procExitRestart>>
           ELSE
               /\ procPc' = [procPc EXCEPT ![p] = "exited"]
               /\ procStopWhy' = [procStopWhy EXCEPT ![p] = "already_running"]
               /\ procExitRestart' = [procExitRestart EXCEPT ![p] = FALSE]
               /\ UNCHANGED <<lockHolder, followLockHolder, serviceWaitHolder>>
    \* follow.go:32-38: the wait starts once FollowLockFile is taken, so it covers a
    \* relay already asked to step aside that holds LockFile now.
    /\ procFollowTarget' =
           IF procKind[p] = "follow" /\ followLockHolder = NoLock /\ lockHolder \in Procs
           THEN [procFollowTarget EXCEPT ![p] = lockHolder]
           ELSE procFollowTarget
    /\ UNCHANGED <<
        setupPresent, runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

RelayInitCheck == \E p \in Procs : RelayInitCheckP(p)

\* internal/relay/daemon/follow.go:45-49
RelayWaitAcquireLockP(p) ==
    /\ procPc[p] \in {"follow_wait", "service_wait"}
    /\ ~procSigterm[p]
    /\ (lockHolder = NoLock \/ Break = "noRelayLock")
    /\ lockHolder' = IF Break = "noRelayLock" THEN lockHolder ELSE p
    /\ followLockHolder' = IF followLockHolder = p THEN NoLock ELSE followLockHolder
    /\ serviceWaitHolder' = IF serviceWaitHolder = p THEN NoLock ELSE serviceWaitHolder
    /\ procPc' = [procPc EXCEPT ![p] = "locked_dirty"]
    /\ UNCHANGED <<
        setupPresent, runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

RelayWaitAcquireLock == \E p \in Procs : RelayWaitAcquireLockP(p)

\* internal/relay/daemon/follow.go:38,51-66
\* A follower's replacedMaxWait + followSlack (2m30s) timeout can expire before
\* LockFile frees whenever its target was already replaced by another holder
\* (stale follower holding FollowLockFile while a different relay runs and holds),
\* or when its target entered upgraded wait (12h >> 2m30s).
RelayFollowTimeoutP(p) ==
    /\ procPc[p] = "follow_wait"
    /\ lockHolder \in Procs
    /\ \/ (procFollowTarget[p] \in Procs /\ lockHolder # procFollowTarget[p])
       \/ (procFollowTarget[p] \in Procs /\ procUpgraded[procFollowTarget[p]])
       \/ (/\ ~procReplacing[lockHolder]
           /\ replaceFile # lockHolder
           /\ \A h \in Hooks : ~(hookPc[h] = "supersede_act" /\ hookObsPid[h] = lockHolder))
    /\ followLockHolder' = IF followLockHolder = p THEN NoLock ELSE followLockHolder
    /\ procPc' = [procPc EXCEPT ![p] = "exited"]
    /\ procStopWhy' = [procStopWhy EXCEPT ![p] = "follow_timeout"]
    /\ procExitRestart' = [procExitRestart EXCEPT ![p] = FALSE]
    /\ UNCHANGED <<
        setupPresent, lockHolder, serviceWaitHolder, runFile, replaceFile, stopFile,
        diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

RelayFollowTimeout == \E p \in Procs : RelayFollowTimeoutP(p)

\* internal/relay/daemon/lock.go:39-40, run.go:60-62,99-101
RelayWaitSigtermP(p) ==
    /\ procPc[p] \in {"follow_wait", "service_wait"}
    /\ procSigterm[p]
    /\ followLockHolder' = IF followLockHolder = p THEN NoLock ELSE followLockHolder
    /\ serviceWaitHolder' = IF serviceWaitHolder = p THEN NoLock ELSE serviceWaitHolder
    /\ procPc' = [procPc EXCEPT ![p] = "exited"]
    /\ procStopWhy' = [procStopWhy EXCEPT ![p] = "asked"]
    /\ procExitRestart' = [procExitRestart EXCEPT ![p] = (procKind[p] = "service" /\ setupPresent)]
    /\ UNCHANGED <<
        setupPresent, lockHolder, runFile, replaceFile, stopFile,
        diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

RelayWaitSigterm == \E p \in Procs : RelayWaitSigtermP(p)

\* internal/relay/daemon/run.go:104-128: remove stale RunFile, check Token, listen
RelayClearStaleRunFileP(p) ==
    /\ procPc[p] = "locked_dirty"
    /\ runFile' = NoRunFile
    /\ IF ~setupPresent THEN
           /\ lockHolder' = IF lockHolder = p THEN NoLock ELSE lockHolder
           /\ procPc' = [procPc EXCEPT ![p] = "exited"]
           /\ procStopWhy' = [procStopWhy EXCEPT ![p] = "setup_gone"]
           /\ procExitRestart' = [procExitRestart EXCEPT ![p] = (procKind[p] = "service")]
           /\ UNCHANGED <<lnOpen, relayBinaryVer, updaterPc>>
       ELSE
           /\ procPc' = [procPc EXCEPT ![p] = "starting"]
           /\ lnOpen' = IF EnableShutdownDetail THEN TRUE ELSE lnOpen
           /\ relayBinaryVer' = procVer[p]
           /\ updaterPc' = IF EnableUpdate /\ updaterPc = "idle" THEN "wait_tick" ELSE updaterPc
           /\ UNCHANGED <<lockHolder, procStopWhy, procExitRestart>>
    /\ UNCHANGED <<
        setupPresent, followLockHolder, serviceWaitHolder, replaceFile, stopFile,
        diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPass, updaterLastVer, updatedChan, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

RelayClearStaleRunFile == \E p \in Procs : RelayClearStaleRunFileP(p)

\* internal/relay/daemon/run.go:134-138: write RunFile and enter watch()
RelayWriteRunFileP(p) ==
    /\ procPc[p] = "starting"
    /\ runFile' = [present |-> TRUE, pid |-> p, ver |-> procVer[p],
                   routing |-> (procVer[p] >= 2),
                   isService |-> (procKind[p] = "service")]
    /\ procPc' = [procPc EXCEPT ![p] = "running"]
    /\ handoffPending' = FALSE
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

RelayWriteRunFile == \E p \in Procs : RelayWriteRunFileP(p)

\* daemon.json is emptied, removed, or was never written (full disk) under a running relay.
RunFileLost ==
    /\ AllowRecordLoss
    /\ runFile.present
    /\ lockHolder \in Procs
    /\ procPc[lockHolder] = "running"
    /\ runFile' = NoRunFile
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder, replaceFile, stopFile,
        diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* internal/relay/daemon/run.go:338: watch() writes the relay's own record back on its next tick.
\* Pre-routing relays never do. Break = "noRecordRestore" removes the step.
RelayRestoreRunFileP(p) ==
    /\ Break # "noRecordRestore"
    /\ procPc[p] = "running"
    /\ procVer[p] >= 2
    /\ setupPresent
    /\ ~runFile.present
    /\ runFile' = [present |-> TRUE, pid |-> p, ver |-> procVer[p], routing |-> TRUE,
                   isService |-> (procKind[p] = "service")]
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder, replaceFile, stopFile,
        diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

RelayRestoreRunFile == \E p \in Procs : RelayRestoreRunFileP(p)

\* SIGKILL crash leaving stale RunFile on disk while kernel releases LockFile.
RelayCrashP(p) ==
    /\ AllowCrash
    /\ ~crashUsed
    /\ procPc[p] = "running"
    /\ crashUsed' = TRUE
    /\ lockHolder' = IF lockHolder = p THEN NoLock ELSE lockHolder
    /\ procPc' = [procPc EXCEPT ![p] = "exited"]
    /\ procStopWhy' = [procStopWhy EXCEPT ![p] = "crashed"]
    /\ procExitRestart' = [procExitRestart EXCEPT ![p] = (procKind[p] = "service")]
    /\ UNCHANGED <<
        setupPresent, followLockHolder, serviceWaitHolder, runFile, replaceFile, stopFile,
        diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

RelayCrash == \E p \in Procs : RelayCrashP(p)

\* ===========================================================================
\* 2. RELAY watch() LOOP (run.go:302-367, relay/run.go:135-170)
\* ===========================================================================

\* internal/relay/daemon/run.go:325-327
RelayWatchSetupGoneP(p) ==
    /\ procPc[p] = "running"
    /\ ~setupPresent
    /\ BeginStop(p, "setup_gone")
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

RelayWatchSetupGone == \E p \in Procs : RelayWatchSetupGoneP(p)

\* internal/relay/daemon/run.go:312-313
RelayWatchSigtermP(p) ==
    /\ procPc[p] = "running"
    /\ procSigterm[p]
    /\ BeginStop(p, "asked")
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

RelayWatchSigterm == \E p \in Procs : RelayWatchSigtermP(p)

\* internal/relay/daemon/run.go:328-330, 358-367 (requested(dir, StopFile))
RelayWatchStopFileP(p) ==
    /\ procPc[p] = "running"
    /\ stopFile # 0
    /\ stopFile' = 0
    /\ IF stopFile = p \/ Break = "noRequestedPidCheck" THEN
           /\ BeginStop(p, "asked")
           /\ wrongPidSignaled' = (wrongPidSignaled \/ (stopFile # p))
       ELSE
           /\ UNCHANGED <<procPc, procStopWhy, wrongPidSignaled>>
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

RelayWatchStopFile == \E p \in Procs : RelayWatchStopFileP(p)

\* internal/relay/daemon/run.go:331-333, 358-367 (requested(dir, ReplaceFile))
RelayWatchReplaceFileP(p) ==
    /\ procPc[p] = "running"
    /\ ~procReplacing[p]
    /\ replaceFile # 0
    /\ replaceFile' = 0
    /\ IF replaceFile = p \/ Break = "noRequestedPidCheck" THEN
           /\ procReplacing' = [procReplacing EXCEPT ![p] = TRUE]
           /\ wrongPidSignaled' = (wrongPidSignaled \/ (replaceFile # p))
       ELSE
           /\ UNCHANGED <<procReplacing, wrongPidSignaled>>
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

RelayWatchReplaceFile == \E p \in Procs : RelayWatchReplaceFileP(p)

\* internal/relay/daemon/run.go:319-322
RelayWatchReceiveUpdateP(p) ==
    /\ procPc[p] = "running"
    /\ updatedChan # "empty"
    /\ updatedChan' = "empty"
    /\ procUpgraded' = [procUpgraded EXCEPT ![p] = TRUE]
    /\ procUpdatedByOther' = [procUpdatedByOther EXCEPT ![p] = (updatedChan = "replaced")]
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

RelayWatchReceiveUpdate == \E p \in Procs : RelayWatchReceiveUpdateP(p)

\* internal/relay/daemon/run.go:334-344, internal/relay/run.go:141-170
\* Quiesce(updateQuiet) before pause wait; Quiesce(0) || QuiesceDroppingPolicyWaits(0) after.
QuiesceReady ==
    IF ~EnableShutdownDetail THEN TRUE
    ELSE IF ~updatePaused THEN
        /\ heldRegular = 0
        /\ heldPolicyWait = 0
        /\ ~InflightConnsExist
        /\ quietReached
    ELSE
        /\ (heldRegular = 0 \/ Break = "quiesceDropsRegularHold")
        /\ ~InflightConnsExist

RelayWatchUpdateQuiesceP(p) ==
    /\ procPc[p] = "running"
    /\ procUpgraded[p]
    /\ QuiesceReady
    /\ refusing' = IF EnableShutdownDetail THEN TRUE ELSE refusing
    /\ droppedNonPolicyHoldOnUpdate' =
        (droppedNonPolicyHoldOnUpdate \/ (EnableShutdownDetail /\ heldRegular > 0))
    /\ BeginStop(p, IF procUpdatedByOther[p] THEN "updated_other" ELSE "updated")
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        clobberedExternalBinary, sleptUntilGrace
       >>

RelayWatchUpdateQuiesce == \E p \in Procs : RelayWatchUpdateQuiesceP(p)

\* internal/relay/daemon/run.go:345-347
\* Note: else-if branch only runs when ~procUpgraded[p]!
RelayWatchReplaceExitP(p) ==
    /\ procPc[p] = "running"
    /\ ~procUpgraded[p]
    /\ procReplacing[p]
    \* Either hold emptied (~procHolding) OR replacedMaxWait (2m) elapsed.
    /\ BeginStop(p, "replaced")
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

RelayWatchReplaceExit == \E p \in Procs : RelayWatchReplaceExitP(p)

\* internal/relay/daemon/run.go:314-318 (detail mode: Serve fails unexpectedly)
RelayWatchServeFailedP(p) ==
    /\ EnableShutdownDetail
    /\ procPc[p] = "running"
    /\ lnOpen
    /\ ~procUpgraded[p]
    /\ ~procReplacing[p]
    /\ lnOpen' = FALSE
    /\ servedDone' = TRUE
    /\ srvShuttingDown' = TRUE
    /\ BeginStop(p, "serve_failed")
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        connState, remExports, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

RelayWatchServeFailed == \E p \in Procs : RelayWatchServeFailedP(p)

\* ===========================================================================
\* 3. GRACEFUL SHUTDOWN (daemon/run.go:179-210, accept.go, relay/run.go:27-41,
\*    relay/forward.go:106-261)
\* ===========================================================================

\* Collapsed shutdown path when EnableShutdownDetail = FALSE:
\* defer os.Remove(RunFile) (run.go:138) then defer unlock() (run.go:103).
RelayFastUnlinkRunFileP(p) ==
    /\ ~EnableShutdownDetail
    /\ procPc[p] = "shut_ln"
    /\ runFile' = IF runFile.present /\ runFile.pid = p THEN NoRunFile ELSE runFile
    /\ procPc' = [procPc EXCEPT ![p] = "unlinked_run"]
    /\ updateLockHolder' = IF updateLockHolder = "relay" THEN "none" ELSE updateLockHolder
    /\ updaterPc' = IF EnableUpdate /\ updaterPc # "idle" THEN "done" ELSE updaterPc
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        replaceFile, stopFile, diskBinaryVer, updateCache,
        procKind, procVer, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

RelayFastUnlinkRunFile == \E p \in Procs : RelayFastUnlinkRunFileP(p)

\* Detailed shutdown Step 1-2: ln.Close(); <-served (run.go:179-181)
ShutCloseListenerP(p) ==
    /\ EnableShutdownDetail
    /\ procPc[p] = "shut_ln"
    /\ lnOpen' = FALSE
    /\ servedDone' = TRUE
    /\ procPc' = [procPc EXCEPT ![p] = "shut_await_fresh"]
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

ShutCloseListener == \E p \in Procs : ShutCloseListenerP(p)

\* Detailed shutdown Step 3: accepted.await(newRequestWait) (run.go:182, accept.go:62-71)
\* Finishes when no fresh conns remain OR 1s timeout expires.
ShutAwaitFreshP(p) ==
    /\ EnableShutdownDetail
    /\ procPc[p] = "shut_await_fresh"
    /\ srvShuttingDown' = TRUE
    /\ procPc' = [procPc EXCEPT ![p] = "shut_http"]
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

ShutAwaitFresh == \E p \in Procs : ShutAwaitFreshP(p)

\* Detailed shutdown Step 4: srv.Shutdown(5s) timeout -> srv.Close() (run.go:184-188)
ShutHttpTimeoutP(p) ==
    /\ EnableShutdownDetail
    /\ procPc[p] = "shut_http"
    /\ srvShuttingDown
    /\ ~srvClosed
    /\ OpenConnsExist
    /\ IF Break = "noSrvCloseOnTimeout" THEN
           \* Without srv.Close(), active/fresh conns stay open forever (deadlock!).
           /\ FALSE
           /\ UNCHANGED srvClosed
       ELSE
           /\ srvClosed' = TRUE
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

ShutHttpTimeout == \E p \in Procs : ShutHttpTimeoutP(p)

\* Vacuity break: cancel() called before open.Wait() completes (run.go:189-190).
ShutCancelBeforeOpenWaitP(p) ==
    /\ EnableShutdownDetail
    /\ Break = "cancelBeforeOpenWait"
    /\ procPc[p] = "shut_http"
    /\ ~engineCtxCanceled
    /\ OpenConnsExist
    /\ engineCtxCanceled' = TRUE
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

ShutCancelBeforeOpenWait == \E p \in Procs : ShutCancelBeforeOpenWaitP(p)

\* Detailed shutdown Step 5-6: open.Wait() done -> cancel() (run.go:189-190)
ShutOpenDoneP(p) ==
    /\ EnableShutdownDetail
    /\ procPc[p] = "shut_http"
    /\ ~OpenConnsExist
    /\ engineCtxCanceled' = TRUE
    /\ procPc' = [procPc EXCEPT ![p] = "shut_engine"]
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

ShutOpenDone == \E p \in Procs : ShutOpenDoneP(p)

\* internal/relay/run.go:27-32: r.sweep(); r.dropHeldAtExit(); close(r.stopping)
EngineShutdownStart ==
    /\ EnableShutdownDetail
    /\ engineCtxCanceled
    /\ ~stoppingClosed
    /\ heldRegular' = 0
    /\ heldPolicyWait' = 0
    /\ stoppingClosed' = TRUE
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        quietReached, updatePaused, refusing,
        engineCtxCanceled, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* internal/relay/forward.go:147-151: sender wakes from sleep on <-r.stopping
SenderWakeOnStopS(s) ==
    /\ EnableShutdownDetail
    /\ stoppingClosed
    /\ Break # "noStopChanWake"
    /\ senderPc[s] \in {"sleep_idle", "sleep_keyless", "sleep_backoff"}
    /\ senderPc' = [senderPc EXCEPT ![s] =
            IF senderPc[s] = "sleep_backoff" THEN "exited"
            ELSE IF senderPc[s] = "sleep_idle" THEN "check_idle"
            ELSE "check_keyless"]
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

SenderWakeOnStop == \E s \in Senders : SenderWakeOnStopS(s)

\* internal/relay/forward.go:169, 180, 243: re-check stopping() -> return
SenderCheckExitS(s) ==
    /\ EnableShutdownDetail
    /\ stoppingClosed
    /\ senderPc[s] \in {"check_idle", "check_keyless"}
    /\ senderPc' = [senderPc EXCEPT ![s] = "exited"]
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

SenderCheckExit == \E s \in Senders : SenderCheckExitS(s)

\* A sender may start an HTTP POST while the relay is running (forward.go:210)
SenderStartPost ==
    /\ EnableShutdownDetail
    /\ ~stoppingClosed
    /\ ~srvShuttingDown
    /\ senderPc["backoff"] = "sleep_backoff"
    /\ senderPc' = [senderPc EXCEPT !["backoff"] = "posting"]
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* internal/relay/forward.go:212-259: in-flight POST finishes (retry/sent)
SenderPostFinishS(s) ==
    /\ EnableShutdownDetail
    /\ senderPc[s] = "posting"
    /\ Break # "noGraceCancel" \* under noGraceCancel, model a stuck upstream POST
    /\ senderPc' = [senderPc EXCEPT ![s] =
            IF stoppingClosed THEN "exited" ELSE "sleep_backoff"]
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

SenderPostFinish == \E s \in Senders : SenderPostFinishS(s)

\* internal/relay/run.go:35-37: Grace timer expires -> r.cancelSend()
\* Sleeping senders wake instantaneously on <-r.stopping (unless Break="noStopChanWake"),
\* so Grace only fires while sleeping senders remain if noStopChanWake broke <-r.stopping.
EngineGraceTimeout ==
    /\ EnableShutdownDetail
    /\ stoppingClosed
    /\ ~graceExpired
    /\ ~AllSendersExited
    /\ (~SleepingSenderExists \/ Break = "noStopChanWake")
    /\ graceExpired' = TRUE
    /\ sleptUntilGrace' = (sleptUntilGrace \/ SleepingSenderExists)
    /\ sendCtxCanceled' = IF Break = "noGraceCancel" THEN sendCtxCanceled ELSE TRUE
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary
       >>

\* internal/relay/forward.go:141, 247: sendCtx canceled unblocks POST or sleep
SenderCancelOnSendCtxS(s) ==
    /\ EnableShutdownDetail
    /\ sendCtxCanceled
    /\ senderPc[s] # "exited"
    /\ senderPc' = [senderPc EXCEPT ![s] = "exited"]
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

SenderCancelOnSendCtx == \E s \in Senders : SenderCancelOnSendCtxS(s)

\* internal/relay/run.go:34-41: r.wg.Wait() done -> r.cancelSend(), close(engine)
EngineFinish ==
    /\ EnableShutdownDetail
    /\ stoppingClosed
    /\ ~engineDone
    /\ AllSendersExited
    /\ sendCtxCanceled' = TRUE
    /\ engineDone' = TRUE
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* internal/relay/daemon/run.go:191-192: <-engine done -> workers.Wait()
ShutEngineDoneP(p) ==
    /\ EnableShutdownDetail
    /\ procPc[p] = "shut_engine"
    /\ engineDone
    /\ procPc' = [procPc EXCEPT ![p] = "shut_workers"]
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

ShutEngineDone == \E p \in Procs : ShutEngineDoneP(p)

\* internal/relay/daemon/run.go:192, 138: workers.Wait() done -> remove RunFile
ShutWorkersDoneP(p) ==
    /\ EnableShutdownDetail
    /\ procPc[p] = "shut_workers"
    /\ (~EnableUpdate \/ updaterPc \in {"idle", "done"})
    /\ runFile' = IF runFile.present /\ runFile.pid = p THEN NoRunFile ELSE runFile
    /\ procPc' = [procPc EXCEPT ![p] = "unlinked_run"]
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

ShutWorkersDone == \E p \in Procs : ShutWorkersDoneP(p)

\* internal/relay/daemon/run.go:60-62, 103, 210 & internal/cli/relay_run.go:108-127
RelayUnlockAndExitP(p) ==
    /\ procPc[p] = "unlinked_run"
    /\ lockHolder' = IF lockHolder = p THEN NoLock ELSE lockHolder
    /\ LET isReplaced == (procStopWhy[p] = "replaced")
           isUpdated  == (procStopWhy[p] \in {"updated", "updated_other"})
           setupGone  == (procStopWhy[p] = "setup_gone" \/ ~setupPresent)
           restart    ==
               /\ ~(isReplaced /\ Break = "noServiceRestartOnReplaced")
               /\ (isReplaced \/ isUpdated \/ (procKind[p] = "service" /\ ~setupGone))
           needsAfterUpdate ==
               /\ isUpdated
               /\ ~setupGone
               /\ procKind[p] # "service"
               /\ ~EnableShutdownDetail
               /\ Break # "noAfterRelaySpawn"
       IN
       /\ procExitRestart' = [procExitRestart EXCEPT ![p] = restart]
       /\ procPc' = [procPc EXCEPT ![p] = IF needsAfterUpdate THEN "after_update" ELSE "exited"]
       /\ handoffPending' =
            IF (isReplaced \/ isUpdated) /\ ~setupGone /\ ~EnableShutdownDetail THEN TRUE
            ELSE handoffPending
    /\ UNCHANGED <<
        setupPresent, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

RelayUnlockAndExit == \E p \in Procs : RelayUnlockAndExitP(p)

\* internal/cli/relay_run.go:116-118 -> daemon.RespawnFrom (lifecycle.go:331-341)
\* Finding F3 fix: a relay that is already running (RunningRelay) is superseded as
\* a hook would (RelayAfterSupersede). Otherwise, unless a service of this terma
\* waits on ServiceWaitFile, afterRelay asks to follow and starts a --follow relay,
\* which waits on daemon.lock if WithRoutingRelayGate holds it now (F3a) or takes it
\* before the new relay starts (F3b). If FollowLockFile is busy, askToFollow
\* extends the waiting follower's wait instead (follow.go:56-66).
\* Break "afterRelaySpawnFrom" restores the old SpawnFrom call: a plain relay when
\* daemon.lock is free, and nothing when the gate holds it without a RunFile.
RelayAfterUpdateSpawnP(p) ==
    /\ procPc[p] = "after_update"
    /\ IF Break = "afterRelaySpawnFrom" THEN
           IF lockHolder = NoLock /\ HasFreeProc THEN
               /\ LET q == NextFreeProc IN
                  /\ procPc' = [procPc EXCEPT ![p] = "exited", ![q] = "init"]
                  /\ procKind' = [procKind EXCEPT ![q] = "hook"]
                  /\ procVer' = [procVer EXCEPT ![q] = diskBinaryVer]
                  /\ procSigterm' = [procSigterm EXCEPT ![q] = FALSE]
                  /\ procReplacing' = [procReplacing EXCEPT ![q] = FALSE]
                  /\ procUpgraded' = [procUpgraded EXCEPT ![q] = FALSE]
                  /\ procUpdatedByOther' = [procUpdatedByOther EXCEPT ![q] = FALSE]
                  /\ procHolding' = [procHolding EXCEPT ![q] = InitHolding]
                  /\ procStopWhy' = [procStopWhy EXCEPT ![q] = "none"]
                  /\ procExitRestart' = [procExitRestart EXCEPT ![q] = FALSE]
                  /\ procFollowTarget' = [procFollowTarget EXCEPT ![q] = 0]
           ELSE
               /\ procPc' = [procPc EXCEPT ![p] = "exited"]
               /\ UNCHANGED <<procKind, procVer, procSigterm, procReplacing, procUpgraded,
                              procUpdatedByOther, procHolding, procStopWhy, procExitRestart, procFollowTarget>>
       ELSE IF RunningRelayOK THEN
           IF runFile.routing /\ runFile.ver >= diskBinaryVer THEN
               /\ procPc' = [procPc EXCEPT ![p] = "exited"]
               /\ UNCHANGED <<procKind, procVer, procSigterm, procReplacing, procUpgraded,
                              procUpdatedByOther, procHolding, procStopWhy, procExitRestart, procFollowTarget>>
           ELSE
               /\ procPc' = [procPc EXCEPT ![p] = "after_supersede"]
               /\ procFollowTarget' = [procFollowTarget EXCEPT ![p] = runFile.pid]
               /\ UNCHANGED <<procKind, procVer, procSigterm, procReplacing, procUpgraded,
                              procUpdatedByOther, procHolding, procStopWhy, procExitRestart>>
       ELSE IF EnableService /\ ServiceWaiting THEN
           /\ procPc' = [procPc EXCEPT ![p] = "exited"]
           /\ UNCHANGED <<procKind, procVer, procSigterm, procReplacing, procUpgraded,
                          procUpdatedByOther, procHolding, procStopWhy, procExitRestart, procFollowTarget>>
       ELSE IF followLockHolder = NoLock /\ HasFreeProc THEN
           /\ LET q == NextFreeProc IN
              /\ procPc' = [procPc EXCEPT ![p] = "exited", ![q] = "init"]
              /\ procKind' = [procKind EXCEPT ![q] = "follow"]
              /\ procVer' = [procVer EXCEPT ![q] = diskBinaryVer]
              /\ procSigterm' = [procSigterm EXCEPT ![q] = FALSE]
              /\ procReplacing' = [procReplacing EXCEPT ![q] = FALSE]
              /\ procUpgraded' = [procUpgraded EXCEPT ![q] = FALSE]
              /\ procUpdatedByOther' = [procUpdatedByOther EXCEPT ![q] = FALSE]
              /\ procHolding' = [procHolding EXCEPT ![q] = InitHolding]
              /\ procStopWhy' = [procStopWhy EXCEPT ![q] = "none"]
              /\ procExitRestart' = [procExitRestart EXCEPT ![q] = FALSE]
              /\ procFollowTarget' = [procFollowTarget EXCEPT ![q] = 0]
       ELSE IF followLockHolder \in Procs THEN
           \* askToFollow: the waiting follower's wait now ends at least
           \* replacedMaxWait + followSlack after this ask, so it no longer counts
           \* on the exited relay it may have named as its target.
           /\ procPc' = [procPc EXCEPT ![p] = "exited"]
           /\ procFollowTarget' = [procFollowTarget EXCEPT ![followLockHolder] = 0]
           /\ UNCHANGED <<procKind, procVer, procSigterm, procReplacing, procUpgraded,
                          procUpdatedByOther, procHolding, procStopWhy, procExitRestart>>
       ELSE
           /\ procPc' = [procPc EXCEPT ![p] = "exited"]
           /\ UNCHANGED <<procKind, procVer, procSigterm, procReplacing, procUpgraded,
                          procUpdatedByOther, procHolding, procStopWhy, procExitRestart, procFollowTarget>>
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

RelayAfterUpdateSpawn == \E p \in Procs : RelayAfterUpdateSpawnP(p)

\* internal/relay/daemon/lifecycle.go:333-335 -> supersedeRelay (lifecycle.go:128-143), as
\* HookSupersedeAct does for the relay RelayAfterUpdateSpawn read (kept in
\* procFollowTarget[p] of the exited relay; a RunInfo's Service matches its kind).
RelayAfterSupersedeP(p) ==
    /\ procPc[p] = "after_supersede"
    /\ LET obs == procFollowTarget[p]
           needFollow ==
               /\ procKind[obs] # "service"
               /\ (~EnableService \/ ~ServiceWaiting)
       IN
       /\ replaceFile' = obs
       /\ IF needFollow /\ followLockHolder = NoLock /\ HasFreeProc THEN
              /\ LET q == NextFreeProc IN
                 /\ procPc' = [procPc EXCEPT ![p] = "exited", ![q] = "init"]
                 /\ procKind' = [procKind EXCEPT ![q] = "follow"]
                 /\ procVer' = [procVer EXCEPT ![q] = diskBinaryVer]
                 /\ procSigterm' = [procSigterm EXCEPT ![q] = FALSE]
                 /\ procReplacing' = [procReplacing EXCEPT ![q] = FALSE]
                 /\ procUpgraded' = [procUpgraded EXCEPT ![q] = FALSE]
                 /\ procUpdatedByOther' = [procUpdatedByOther EXCEPT ![q] = FALSE]
                 /\ procHolding' = [procHolding EXCEPT ![q] = InitHolding]
                 /\ procStopWhy' = [procStopWhy EXCEPT ![q] = "none"]
                 /\ procExitRestart' = [procExitRestart EXCEPT ![q] = FALSE]
                 /\ procFollowTarget' = [procFollowTarget EXCEPT ![q] = obs]
          ELSE IF needFollow /\ followLockHolder \in Procs /\ obs = lockHolder THEN
              /\ procPc' = [procPc EXCEPT ![p] = "exited"]
              /\ procFollowTarget' = [procFollowTarget EXCEPT ![followLockHolder] = obs]
              /\ UNCHANGED <<procKind, procVer, procSigterm, procReplacing, procUpgraded,
                             procUpdatedByOther, procHolding, procStopWhy, procExitRestart>>
          ELSE
              /\ procPc' = [procPc EXCEPT ![p] = "exited"]
              /\ UNCHANGED <<procKind, procVer, procSigterm, procReplacing, procUpgraded,
                             procUpdatedByOther, procHolding, procStopWhy, procExitRestart, procFollowTarget>>
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

RelayAfterSupersede == \E p \in Procs : RelayAfterSupersedeP(p)

\* ===========================================================================
\* 4. HTTP CONNECTIONS, HELD PARTS & QUIESCE TIMERS (Detail Mode)
\* ===========================================================================

\* internal/relay/daemon/accept.go:23-60, internal/relay/relay.go:202-229
\* Fresh connection enters accepted.handler -> r.export (or gets 503 if r.refusing).
HttpFreshEnterHandlerC(c) ==
    /\ EnableShutdownDetail
    /\ connState[c] = "fresh"
    /\ ~srvClosed
    /\ IF refusing THEN
           \* relay.go:219-224: refused_restarting (503) immediately closes/idles
           /\ connState' = [connState EXCEPT ![c] = "closed"]
           /\ UNCHANGED <<quietReached, postEngineExport>>
       ELSE
           /\ connState' = [connState EXCEPT ![c] = "inflight"]
           /\ quietReached' = FALSE
           /\ postEngineExport' = (postEngineExport \/ engineCtxCanceled)
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

HttpFreshEnterHandler == \E c \in Conns : HttpFreshEnterHandlerC(c)

\* Bounded new export arrives while listener is open.
HttpAcceptNewC(c) ==
    /\ EnableShutdownDetail
    /\ lnOpen
    /\ remExports > 0
    /\ connState[c] = "closed"
    /\ remExports' = remExports - 1
    /\ connState' = [connState EXCEPT ![c] = "fresh"]
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

HttpAcceptNew == \E c \in Conns : HttpAcceptNewC(c)

\* In-flight export finishes normally (may close or become idle_keepalive).
HttpFinishExportC(c) ==
    /\ EnableShutdownDetail
    /\ connState[c] = "inflight"
    /\ ~(srvShuttingDown /\ Break = "noSrvCloseOnTimeout") \* stuck slow body read under break
    /\ postEngineExport' = (postEngineExport \/ engineCtxCanceled)
    /\ connState' = [connState EXCEPT ![c] = IF srvShuttingDown \/ srvClosed THEN "closed" ELSE "idle_keepalive"]
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

HttpFinishExport == \E c \in Conns : HttpFinishExportC(c)

\* Idle keep-alive conn closes during srv.Shutdown, or any conn closes on srv.Close().
HttpCloseConnC(c) ==
    /\ EnableShutdownDetail
    /\ connState[c] # "closed"
    /\ \/ (srvShuttingDown /\ connState[c] = "idle_keepalive")
       \/ srvClosed
    /\ connState' = [connState EXCEPT ![c] = "closed"]
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

HttpCloseConn == \E c \in Conns : HttpCloseConnC(c)

\* internal/relay/hold.go:124-257: r.sweep() drains expired regular held parts.
RelaySweepRegularHold ==
    /\ EnableShutdownDetail
    /\ procPc[1] = "running"
    /\ heldRegular > 0
    /\ heldRegular' = 0
    /\ procHolding' = [procHolding EXCEPT ![1] = (heldPolicyWait > 0)]
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* updateQuiet (30s) elapses with no exports, or updatePauseWait (12h) elapses.
RelayUpdateTimerPass ==
    /\ EnableShutdownDetail
    /\ procPc[1] = "running"
    /\ procUpgraded[1]
    /\ (~quietReached \/ ~updatePaused)
    /\ IF ~quietReached /\ ~InflightConnsExist THEN
           /\ quietReached' = TRUE
           /\ UNCHANGED updatePaused
       ELSE IF ~updatePaused THEN
           /\ updatePaused' = TRUE
           /\ UNCHANGED quietReached
       ELSE
           /\ FALSE
           /\ UNCHANGED <<quietReached, updatePaused>>
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* ===========================================================================
\* 5. SELF-UPDATE & UPDATER.RUN (daemon/update.go, selfupdate/auto.go,
\*    cli/relay_run.go:136-154)
\* ===========================================================================

\* internal/daemon/update.go:44-48, cli/relay_run.go:136-154, selfupdate/auto.go:59-66
UpdaterAcquireLock ==
    /\ EnableUpdate
    /\ updaterPc = "wait_tick"
    /\ ~engineCtxCanceled
    /\ AnyRelayRunning
    /\ updateLockHolder = "none"
    /\ IF diskBinaryVer # relayBinaryVer /\ diskBinaryVer # updaterLastVer /\ Break # "noReplacedCheck" THEN
           \* cli/relay_run.go:141-145, 166-172: Replaced(exe) detected once per version
           /\ updaterPass' = "replaced"
           /\ updaterLastVer' = diskBinaryVer
           /\ updaterPc' = "sending_pass"
           /\ UNCHANGED <<updateLockHolder, updateCache>>
       ELSE IF updateCache \in {"empty", "stopped"} /\ (diskBinaryVer < 3 \/ (diskBinaryVer # relayBinaryVer /\ Break = "noReplacedCheck")) THEN
           \* selfupdate/auto.go:59-111: acquire Lock, cache.begin(target)
           /\ updateLockHolder' = "relay"
           /\ updateCache' = "begun"
           /\ updaterPc' = "applying"
           /\ UNCHANGED <<updaterPass, updaterLastVer>>
       ELSE
           /\ FALSE
           /\ UNCHANGED <<updateLockHolder, updateCache, updaterPc, updaterPass, updaterLastVer>>
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* internal/selfupdate/selfupdate.go:223-229, auto.go:115-142
UpdaterFinishApply ==
    /\ EnableUpdate
    /\ updaterPc = "applying"
    /\ updateLockHolder' = "none"
    /\ IF engineCtxCanceled THEN
           \* auto.go:124-125: ctx canceled -> cache.stopped(), no hold
           /\ updateCache' = "stopped"
           /\ updaterPc' = "done"
           /\ UNCHANGED <<diskBinaryVer, relayBinaryVer, updaterPass, updaterLastVer, clobberedExternalBinary>>
       ELSE IF diskBinaryVer # relayBinaryVer /\ Break # "noReplacedCheck" THEN
           \* selfupdate.go:223-225, auto.go:122-123,130-132: ErrReplaced
           /\ updateCache' = "empty"
           /\ IF diskBinaryVer # updaterLastVer THEN
                  /\ updaterPass' = "replaced"
                  /\ updaterLastVer' = diskBinaryVer
                  /\ updaterPc' = "sending_pass"
              ELSE
                  /\ updaterPc' = "wait_tick"
                  /\ UNCHANGED <<updaterPass, updaterLastVer>>
           /\ UNCHANGED <<diskBinaryVer, relayBinaryVer, clobberedExternalBinary>>
       ELSE
           \* Install succeeds -> adopt new binary, cache.installed()
           /\ clobberedExternalBinary' = (clobberedExternalBinary \/ (diskBinaryVer # relayBinaryVer))
           /\ diskBinaryVer' = 3
           /\ relayBinaryVer' = 3
           /\ updateCache' = "installed"
           /\ updaterPass' = "installed"
           /\ updaterLastVer' = 3
           /\ updaterPc' = "sending_pass"
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updatedChan, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, sleptUntilGrace
       >>

\* internal/relay/daemon/update.go:61-65: select { case installed <- pass: case <-ctx.Done(): return }
UpdaterSendPass ==
    /\ EnableUpdate
    /\ updaterPc = "sending_pass"
    /\ updatedChan = "empty"
    /\ updatedChan' = updaterPass
    /\ updaterPass' = "empty"
    /\ updaterPc' = "wait_tick"
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterLastVer, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* internal/relay/daemon/update.go:45, 63: exit when engineCtx is canceled.
UpdaterExitOnCancel ==
    /\ EnableUpdate
    /\ engineCtxCanceled
    /\ \/ updaterPc = "wait_tick"
       \/ (updaterPc = "sending_pass" /\ Break # "updaterBlockingSend")
    /\ updaterPc' = "done"
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* External installer (e.g. brew upgrade / install.sh) replaces exe on disk
\* without holding update/run.lock (exercises selfupdate.go:223 ErrReplaced!).
ExtInstallReplaceBinary ==
    /\ EnableExtUpdate
    /\ extUpdatePc = "idle"
    /\ diskBinaryVer < 4
    /\ diskBinaryVer' = 4
    /\ extUpdatePc' = "done"
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* ===========================================================================
\* 6. SERVICE SUPERVISOR (supervise.go:19-71, launchd.go, systemd.go)
\* ===========================================================================

SupervisorStartChild ==
    /\ EnableService
    /\ svcState = "backoff"
    /\ setupPresent
    /\ HasFreeProc
    /\ LET p == NextFreeProc IN
       /\ SpawnProc(p, "service", diskBinaryVer, 0)
       /\ svcChild' = p
       /\ svcState' = "running"
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* internal/relay/daemon/supervise.go:29-33: child exited -> restart iff err != nil (ExitRestart)
SupervisorObserveExit ==
    /\ EnableService
    /\ svcState = "running"
    /\ svcChild \in Procs
    /\ procPc[svcChild] = "exited"
    /\ svcState' = IF procExitRestart[svcChild] /\ setupPresent THEN "backoff" ELSE "done"
    /\ svcChild' = 0
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* ===========================================================================
\* 7. HOOK SpawnFrom / supersede / follow (lifecycle.go:95-143, 260-275)
\* ===========================================================================

HookStartH(h) ==
    /\ HookVer(h) > 0
    /\ hookPc[h] = "idle"
    /\ hookPc' = [hookPc EXCEPT ![h] = "try_lock"]
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

HookStart == \E h \in Hooks : HookStartH(h)

\* internal/relay/daemon/lifecycle.go:95-110: TryLock(LockFile); if free, spawn hook relay; else supersede
HookTryLockH(h) ==
    /\ hookPc[h] = "try_lock"
    /\ IF lockHolder = NoLock THEN
           /\ IF HasFreeProc THEN
                  /\ SpawnProc(NextFreeProc, "hook", HookVer(h), 0)
                  /\ hookPc' = [hookPc EXCEPT ![h] = "done"]
              ELSE
                  /\ hookPc' = [hookPc EXCEPT ![h] = "done"]
                  /\ UNCHANGED <<procKind, procVer, procPc, procSigterm, procReplacing,
                                 procUpgraded, procUpdatedByOther, procHolding,
                                 procStopWhy, procExitRestart, procFollowTarget>>
       ELSE
           /\ hookPc' = [hookPc EXCEPT ![h] = "supersede_read"]
           /\ UNCHANGED <<procKind, procVer, procPc, procSigterm, procReplacing,
                          procUpgraded, procUpdatedByOther, procHolding,
                          procStopWhy, procExitRestart, procFollowTarget>>
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

HookTryLock == \E h \in Hooks : HookTryLockH(h)

\* internal/relay/daemon/lifecycle.go:122-137: RunningRelay(dir), version/routing check
HookSupersedeReadH(h) ==
    /\ hookPc[h] = "supersede_read"
    /\ IF ~RunningRelayOK \/ (runFile.routing /\ runFile.ver >= HookVer(h)) THEN
           /\ hookPc' = [hookPc EXCEPT ![h] = "done"]
           /\ UNCHANGED <<hookObsPid, hookObsSvc>>
       ELSE
           /\ hookObsPid' = [hookObsPid EXCEPT ![h] = runFile.pid]
           /\ hookObsSvc' = [hookObsSvc EXCEPT ![h] = runFile.isService]
           /\ hookPc' = [hookPc EXCEPT ![h] = "supersede_act"]
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

HookSupersedeRead == \E h \in Hooks : HookSupersedeReadH(h)

\* internal/relay/daemon/lifecycle.go:138-142, 260-275: write ReplaceFile, maybe follow()
HookSupersedeActH(h) ==
    /\ hookPc[h] = "supersede_act"
    /\ replaceFile' = hookObsPid[h]
    /\ hookPc' = [hookPc EXCEPT ![h] = "done"]
    /\ LET needFollow ==
               /\ ~hookObsSvc[h]
               /\ (~EnableService \/ ~ServiceWaiting)
               /\ Break # "noFollowOnSupersede"
       IN
       IF needFollow /\ followLockHolder = NoLock /\ HasFreeProc THEN
           /\ SpawnProc(NextFreeProc, "follow", HookVer(h), hookObsPid[h])
           /\ UNCHANGED followLockHolder
       ELSE IF needFollow /\ Break # "staleFollowerBlocks" /\ followLockHolder \in Procs /\ hookObsPid[h] = lockHolder THEN
           \* Finding F2 fix (follow.go:17-19, 56-66): askToFollow rewrites
           \* FollowAskedFile before follow() tries FollowLockFile. At its deadline the
           \* waiting follower releases FollowLockFile, rereads FollowAskedFile, and on a
           \* change takes the lock back for another replacedMaxWait + followSlack, so
           \* its wait ends at least that long after the ask. It keeps its own binary.
           /\ LET f == followLockHolder IN
              /\ procFollowTarget' = [procFollowTarget EXCEPT ![f] = hookObsPid[h]]
              /\ UNCHANGED <<followLockHolder, procKind, procVer, procPc, procSigterm, procReplacing,
                             procUpgraded, procUpdatedByOther, procHolding, procStopWhy, procExitRestart>>
       ELSE
           /\ UNCHANGED <<followLockHolder, procKind, procVer, procPc, procSigterm, procReplacing,
                          procUpgraded, procUpdatedByOther, procHolding, procStopWhy,
                          procExitRestart, procFollowTarget>>
    /\ UNCHANGED <<
        setupPresent, lockHolder, serviceWaitHolder,
        runFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

HookSupersedeAct == \E h \in Hooks : HookSupersedeActH(h)

\* ===========================================================================
\* 8. Stop(dir) & relayPID / settle (lifecycle.go:25-91)
\* ===========================================================================

StopStart ==
    /\ EnableStop
    /\ stopPc = "idle"
    /\ stopPc' = "pid_read"
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* internal/relay/daemon/lifecycle.go:55-67
StopPidRead ==
    /\ stopPc = "pid_read"
    /\ IF ~Running \/ ~runFile.present \/ runFile.pid = 0 THEN
           /\ stopPc' = "done"
           /\ stopTargetPid' = 0
           /\ UNCHANGED wrongPidSignaled
       ELSE IF Break = "noSettleCheck" THEN
           /\ stopTargetPid' = runFile.pid
           /\ stopPc' = "signal"
           /\ wrongPidSignaled' = (wrongPidSignaled \/ (procStopWhy[runFile.pid] = "crashed" /\ lockHolder # runFile.pid))
       ELSE
           /\ stopTargetPid' = runFile.pid
           /\ stopPc' = "pid_settle"
           /\ UNCHANGED wrongPidSignaled
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* internal/relay/daemon/lifecycle.go:68-77: settle() (25ms) lets locked_dirty clear stale RunFile
StopPidSettle ==
    /\ stopPc = "pid_settle"
    /\ ~DirtyLockHolder
    /\ IF ~Running \/ ~runFile.present \/ runFile.pid # stopTargetPid THEN
           /\ stopPc' = "done"
           /\ stopTargetPid' = 0
           /\ UNCHANGED wrongPidSignaled
       ELSE
           /\ stopPc' = "signal"
           /\ wrongPidSignaled' = (wrongPidSignaled \/ (procStopWhy[stopTargetPid] = "crashed" /\ lockHolder # stopTargetPid))
           /\ UNCHANGED stopTargetPid
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* internal/relay/daemon/lifecycle.go:34-38: SIGTERM target, or StopFile fallback if dead
StopSendSignal ==
    /\ stopPc = "signal"
    /\ stopTargetPid \in Procs
    /\ LET p == stopTargetPid
           alive == (procPc[p] \notin {"unspawned", "exited"})
       IN
       /\ IF alive THEN
              /\ procSigterm' = [procSigterm EXCEPT ![p] = TRUE]
              /\ UNCHANGED stopFile
          ELSE
              \* Signal returned ESRCH -> fallback writes StopFile = p
              /\ stopFile' = p
              /\ UNCHANGED procSigterm
       /\ stopPc' = "wait"
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* internal/relay/daemon/lifecycle.go:39-48: wait until lock free OR newer PID recorded
StopWaitFinish ==
    /\ stopPc = "wait"
    /\ (~Running \/ (runFile.present /\ runFile.pid > 0 /\ runFile.pid # stopTargetPid))
    /\ stopPc' = "done"
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* ===========================================================================
\* 9. WithRoutingRelayGate & EnsureRoutingRelay (lifecycle.go:148-257)
\* ===========================================================================

GateStart ==
    /\ GateMode # "none"
    /\ gatePc = "idle"
    /\ gateStoppedRelay' = Running
    /\ gateRound' = 1
    /\ gatePc' = "ensure_check"
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* internal/relay/daemon/lifecycle.go:153-155: if preRoutingGone(dir) return nil
GateEnsureCheck ==
    /\ gatePc = "ensure_check"
    /\ IF PreRoutingGone THEN
           gatePc' = IF GateMode = "ensure_only" THEN "done_ok"
                     ELSE IF Break = "gateSkipsLock" THEN "in_gate"
                     ELSE "try_lock"
       ELSE
           gatePc' = "ensure_supersede"
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* internal/relay/daemon/lifecycle.go:156 -> Supersede(stateDir, version)
GateEnsureSupersede ==
    /\ gatePc = "ensure_supersede"
    /\ gatePc' = "ensure_wait1"
    /\ IF RunningRelayOK /\ (~runFile.routing \/ runFile.ver < GateVer) THEN
           /\ replaceFile' = runFile.pid
           /\ LET needFollow ==
                      /\ ~runFile.isService
                      /\ (~EnableService \/ ~ServiceWaiting)
                      /\ Break # "noFollowOnSupersede"
              IN
              IF needFollow /\ followLockHolder = NoLock /\ HasFreeProc THEN
                  SpawnProc(NextFreeProc, "follow", GateVer, runFile.pid)
              ELSE IF needFollow /\ Break # "staleFollowerBlocks" /\ followLockHolder \in Procs /\ runFile.pid = lockHolder THEN
                  /\ procFollowTarget' = [procFollowTarget EXCEPT ![followLockHolder] = runFile.pid]
                  /\ UNCHANGED <<procKind, procVer, procPc, procSigterm, procReplacing,
                                 procUpgraded, procUpdatedByOther, procHolding,
                                 procStopWhy, procExitRestart>>
              ELSE
                  UNCHANGED <<procKind, procVer, procPc, procSigterm, procReplacing,
                              procUpgraded, procUpdatedByOther, procHolding,
                              procStopWhy, procExitRestart, procFollowTarget>>
       ELSE
           /\ UNCHANGED <<replaceFile, procKind, procVer, procPc, procSigterm, procReplacing,
                          procUpgraded, procUpdatedByOther, procHolding,
                          procStopWhy, procExitRestart, procFollowTarget>>
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        svcState, svcChild,
        gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* internal/relay/daemon/lifecycle.go:157-159: awaitPreRoutingGone succeeds
GateEnsureWait1Ok ==
    /\ gatePc = "ensure_wait1"
    /\ PreRoutingGone
    /\ gatePc' = IF GateMode = "ensure_only" THEN "done_ok"
                 ELSE IF Break = "gateSkipsLock" THEN "in_gate"
                 ELSE "try_lock"
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* internal/relay/daemon/lifecycle.go:157: awaitPreRoutingGone(dir, GateStopWait) times out
\* (pre-routing relay was still holding parts or shutting down when 15s deadline passed!)
GateEnsureWait1Timeout ==
    /\ gatePc = "ensure_wait1"
    /\ ~PreRoutingGone
    /\ gatePc' = "ensure_pid_read"
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* internal/relay/daemon/lifecycle.go:63-67, 160: settledRelay(dir) first read of daemon.json.
GateEnsurePidRead ==
    /\ gatePc = "ensure_pid_read"
    /\ IF ~Running \/ ~runFile.present \/ runFile.pid = 0 THEN
           /\ gateTargetPid' = 0
           /\ gatePc' = "ensure_wait2"
           /\ UNCHANGED wrongPidSignaled
       ELSE IF Break = "noSettleCheck" /\ runFile.routing THEN
           /\ gateTargetPid' = 0
           /\ gatePc' = "ensure_wait2"
           /\ UNCHANGED wrongPidSignaled
       ELSE IF Break = "noSettleCheck" THEN
           /\ gateTargetPid' = runFile.pid
           /\ gatePc' = "ensure_signal"
           /\ wrongPidSignaled' = (wrongPidSignaled \/ (procStopWhy[runFile.pid] = "crashed" /\ lockHolder # runFile.pid))
       ELSE
           /\ gateTargetPid' = runFile.pid
           /\ gatePc' = "ensure_pid_settle"
           /\ UNCHANGED wrongPidSignaled
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gateRound, gateStoppedRelay, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* internal/relay/daemon/lifecycle.go:68-77, 160: settle(), then the second read must name the
\* same PID. Fixed Finding F1: EnsureRoutingRelay signals only when that settled record says
\* Routing = false, so a routing relay that took the lock after awaitPreRoutingGone timed out
\* is left running. Break = "ensureSignalsAnyRelay" restores the old relayPID(dir) read that
\* ignored Routing.
GateEnsurePidSettle ==
    /\ gatePc = "ensure_pid_settle"
    /\ ~DirtyLockHolder
    /\ IF ~Running \/ ~runFile.present \/ runFile.pid # gateTargetPid
          \/ (runFile.routing /\ Break # "ensureSignalsAnyRelay") THEN
           /\ gateTargetPid' = 0
           /\ gatePc' = "ensure_wait2"
           /\ UNCHANGED wrongPidSignaled
       ELSE
           /\ gatePc' = "ensure_signal"
           /\ wrongPidSignaled' = (wrongPidSignaled \/ (procStopWhy[gateTargetPid] = "crashed" /\ lockHolder # gateTargetPid))
           /\ UNCHANGED gateTargetPid
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gateRound, gateStoppedRelay, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* internal/relay/daemon/lifecycle.go:161-165: SIGTERM / StopFile fallback
GateEnsureSignal ==
    /\ gatePc = "ensure_signal"
    /\ gateTargetPid \in Procs
    /\ LET p == gateTargetPid
           killedRouting == (procVer[p] >= 2 /\ procPc[p] \notin {"unspawned", "exited"})
           alive == (procPc[p] \notin {"unspawned", "exited"})
       IN
       /\ wrongPidSignaled' = (wrongPidSignaled \/ killedRouting)
       /\ IF alive THEN
              /\ procSigterm' = [procSigterm EXCEPT ![p] = TRUE]
              /\ UNCHANGED stopFile
          ELSE
              /\ stopFile' = p
              /\ UNCHANGED procSigterm
       /\ gatePc' = "ensure_wait2"
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* internal/relay/daemon/lifecycle.go:166-174
GateEnsureWait2 ==
    /\ gatePc = "ensure_wait2"
    /\ PreRoutingGone
    /\ gatePc' = IF GateMode = "ensure_only" THEN "done_ok"
                 ELSE IF Break = "gateSkipsLock" THEN "in_gate"
                 ELSE "try_lock"
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* internal/relay/daemon/lifecycle.go:190-200, 215: TryLock(LockFile), else stopAndLock; then os.Remove(RunFile)
\* Fixed Finding F4: runUnderRelayGate removes daemon.json as soon as the gate holds
\* daemon.lock, so a crashed relay's record never survives settle() in a concurrent
\* relayPID(dir) (Stop/stopAndLock). Break = "gateKeepsStaleRunFile" restores the bug.
GateTryLock ==
    /\ gatePc = "try_lock"
    /\ IF lockHolder = NoLock THEN
           /\ lockHolder' = GateLock
           /\ runFile' = IF Break = "gateKeepsStaleRunFile" THEN runFile ELSE NoRunFile
           /\ gatePc' = "in_gate"
           /\ UNCHANGED <<gateStoppedRelay, gateSignaled>>
       ELSE
           /\ gateStoppedRelay' = TRUE
           /\ gateSignaled' = 0
           /\ gatePc' = "stop_and_lock"
           /\ UNCHANGED <<lockHolder, runFile>>
    /\ UNCHANGED <<
        setupPresent, followLockHolder, serviceWaitHolder,
        replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gateRound, gateTargetPid,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* internal/relay/daemon/lifecycle.go:220-237: stopAndLock loop
GateStopAndLockTry ==
    /\ gatePc = "stop_and_lock"
    /\ IF lockHolder = NoLock THEN
           /\ lockHolder' = GateLock
           /\ runFile' = IF Break = "gateKeepsStaleRunFile" THEN runFile ELSE NoRunFile
           /\ gatePc' = "in_gate"
           /\ UNCHANGED <<gateTargetPid, wrongPidSignaled>>
       ELSE IF runFile.present /\ runFile.pid > 0 /\ runFile.pid # gateSignaled THEN
           /\ gateTargetPid' = runFile.pid
           /\ gatePc' = IF Break = "noSettleCheck" THEN "sal_signal" ELSE "sal_pid_settle"
           /\ wrongPidSignaled' =
                IF Break = "noSettleCheck"
                THEN (wrongPidSignaled \/ (procStopWhy[runFile.pid] = "crashed" /\ lockHolder # runFile.pid))
                ELSE wrongPidSignaled
           /\ UNCHANGED <<lockHolder, runFile>>
       ELSE
           /\ FALSE
           /\ UNCHANGED <<lockHolder, runFile, gatePc, gateTargetPid, wrongPidSignaled>>
    /\ UNCHANGED <<
        setupPresent, followLockHolder, serviceWaitHolder,
        replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gateRound, gateStoppedRelay, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

GateStopAndLockSettle ==
    /\ gatePc = "sal_pid_settle"
    /\ ~DirtyLockHolder
    /\ IF ~Running \/ ~runFile.present \/ runFile.pid # gateTargetPid THEN
           /\ gateTargetPid' = 0
           /\ gatePc' = "stop_and_lock"
           /\ UNCHANGED wrongPidSignaled
       ELSE
           /\ gatePc' = "sal_signal"
           /\ wrongPidSignaled' = (wrongPidSignaled \/ (procStopWhy[gateTargetPid] = "crashed" /\ lockHolder # gateTargetPid))
           /\ UNCHANGED gateTargetPid
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gateRound, gateStoppedRelay, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

GateStopAndLockSignal ==
    /\ gatePc = "sal_signal"
    /\ gateTargetPid \in Procs
    /\ LET p == gateTargetPid
           alive == (procPc[p] \notin {"unspawned", "exited"})
       IN
       /\ gateSignaled' = p
       /\ IF alive THEN
              /\ procSigterm' = [procSigterm EXCEPT ![p] = TRUE]
              /\ UNCHANGED stopFile
          ELSE
              /\ stopFile' = p
              /\ UNCHANGED procSigterm
       /\ gatePc' = "stop_and_lock"
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gateRound, gateStoppedRelay, gateTargetPid,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* internal/relay/daemon/lifecycle.go:208-218: PurgeOldOutbox + fn() done -> unlock & restartRelay
GateFinishAndUnlock ==
    /\ gatePc = "in_gate"
    /\ lockHolder' = IF lockHolder = GateLock THEN NoLock ELSE lockHolder
    /\ gatePc' = "unlock_restart"
    /\ UNCHANGED <<
        setupPresent, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

GateRestartRelay ==
    /\ gatePc = "unlock_restart"
    /\ gatePc' = "done_ok"
    /\ IF gateStoppedRelay /\ lockHolder = NoLock /\ HasFreeProc THEN
           SpawnProc(NextFreeProc, "hook", GateVer, 0)
       ELSE
           UNCHANGED <<procKind, procVer, procPc, procSigterm, procReplacing,
                       procUpgraded, procUpdatedByOther, procHolding,
                       procStopWhy, procExitRestart, procFollowTarget>>
    /\ UNCHANGED <<
        setupPresent, lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        svcState, svcChild,
        gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* ===========================================================================
\* 10. ENVIRONMENT EVENTS & TERMINAL STUTTERING
\* ===========================================================================

SetupRemoved ==
    /\ AllowSetupGone
    /\ setupPresent
    /\ setupPresent' = FALSE
    /\ UNCHANGED <<
        lockHolder, followLockHolder, serviceWaitHolder,
        runFile, replaceFile, stopFile, diskBinaryVer, updateLockHolder, updateCache,
        procKind, procVer, procPc, procSigterm, procReplacing, procUpgraded, procUpdatedByOther,
        procHolding, procStopWhy, procExitRestart, procFollowTarget,
        svcState, svcChild,
        gatePc, gateRound, gateStoppedRelay, gateTargetPid, gateSignaled,
        stopPc, stopTargetPid, hookPc, hookObsPid, hookObsSvc,
        lnOpen, servedDone, connState, remExports, srvShuttingDown, srvClosed,
        heldRegular, heldPolicyWait, quietReached, updatePaused, refusing,
        engineCtxCanceled, stoppingClosed, graceExpired, sendCtxCanceled, engineDone,
        senderPc, updaterPc, updaterPass, updaterLastVer, updatedChan, relayBinaryVer, extUpdatePc, crashUsed,
        handoffPending, wrongPidSignaled, postEngineExport,
        droppedNonPolicyHoldOnUpdate, clobberedExternalBinary, sleptUntilGrace
       >>

\* Valid quiescent / terminal states where no actor is stuck mid-operation.
\* In EnableShutdownDetail mode, Terminal requires complete clean shutdown so
\* any hang in open.Wait, <-engine, or workers.Wait trips Deadlock!
Terminal ==
    IF EnableShutdownDetail THEN
        /\ procPc[1] = "exited"
        /\ lockHolder = NoLock
        /\ ~OpenConnsExist
        /\ engineDone
        /\ AllSendersExited
        /\ (~EnableUpdate \/ updaterPc \in {"idle", "done"})
    ELSE
        /\ gatePc \in {"idle", "done_ok", "done_err"}
        /\ stopPc \in {"idle", "done"}
        /\ \A h \in Hooks : hookPc[h] \in {"idle", "done"}
        /\ \A p \in Procs :
            \/ procPc[p] \in {"unspawned", "running", "exited"}
            \/ (procPc[p] = "service_wait" /\ AnyRelayRunning)
        /\ \A p \in Procs : procPc[p] = "running" =>
            /\ ~procSigterm[p]
            /\ ~procReplacing[p]
            /\ ~procUpgraded[p]
            /\ setupPresent
            /\ stopFile # p
            /\ replaceFile # p
        /\ ~(EnableService /\ svcState = "backoff" /\ setupPresent /\ HasFreeProc)
        /\ ~(EnableService /\ svcState = "running" /\ svcChild \in Procs /\ procPc[svcChild] = "exited")

Done ==
    /\ Terminal
    /\ UNCHANGED vars

\* ===========================================================================
\* NEXT-STATE RELATION & SPECIFICATIONS
\* ===========================================================================

Next ==
    \/ RelayInitCheck
    \/ RelayWaitAcquireLock
    \/ RelayFollowTimeout
    \/ RelayWaitSigterm
    \/ RelayClearStaleRunFile
    \/ RelayWriteRunFile
    \/ RunFileLost
    \/ RelayRestoreRunFile
    \/ RelayCrash
    \/ RelayWatchSetupGone
    \/ RelayWatchSigterm
    \/ RelayWatchStopFile
    \/ RelayWatchReplaceFile
    \/ RelayWatchReceiveUpdate
    \/ RelayWatchUpdateQuiesce
    \/ RelayWatchReplaceExit
    \/ RelayWatchServeFailed
    \/ RelayFastUnlinkRunFile
    \/ ShutCloseListener
    \/ ShutAwaitFresh
    \/ ShutHttpTimeout
    \/ ShutCancelBeforeOpenWait
    \/ ShutOpenDone
    \/ EngineShutdownStart
    \/ SenderWakeOnStop
    \/ SenderCheckExit
    \/ SenderStartPost
    \/ SenderPostFinish
    \/ EngineGraceTimeout
    \/ SenderCancelOnSendCtx
    \/ EngineFinish
    \/ ShutEngineDone
    \/ ShutWorkersDone
    \/ RelayUnlockAndExit
    \/ RelayAfterUpdateSpawn
    \/ RelayAfterSupersede
    \/ HttpFreshEnterHandler
    \/ HttpAcceptNew
    \/ HttpFinishExport
    \/ HttpCloseConn
    \/ RelaySweepRegularHold
    \/ RelayUpdateTimerPass
    \/ UpdaterAcquireLock
    \/ UpdaterFinishApply
    \/ UpdaterSendPass
    \/ UpdaterExitOnCancel
    \/ ExtInstallReplaceBinary
    \/ SupervisorStartChild
    \/ SupervisorObserveExit
    \/ HookStart
    \/ HookTryLock
    \/ HookSupersedeRead
    \/ HookSupersedeAct
    \/ StopStart
    \/ StopPidRead
    \/ StopPidSettle
    \/ StopSendSignal
    \/ StopWaitFinish
    \/ GateStart
    \/ GateEnsureCheck
    \/ GateEnsureSupersede
    \/ GateEnsureWait1Ok
    \/ GateEnsureWait1Timeout
    \/ GateEnsurePidRead
    \/ GateEnsurePidSettle
    \/ GateEnsureSignal
    \/ GateEnsureWait2
    \/ GateTryLock
    \/ GateStopAndLockTry
    \/ GateStopAndLockSettle
    \/ GateStopAndLockSignal
    \/ GateFinishAndUnlock
    \/ GateRestartRelay
    \/ SetupRemoved
    \/ Done

Spec == Init /\ [][Next]_vars

\* Fairness for liveness checking (all in-flight progress steps are weakly fair;
\* optional triggers like HookStart, GateStart, StopStart, RelayCrash, SetupRemoved,
\* HttpAcceptNew, RelayFollowTimeout are NOT forced).
Fairness ==
    /\ \A p \in Procs :
        /\ WF_vars(RelayInitCheckP(p))
        /\ WF_vars(RelayWaitAcquireLockP(p))
        /\ WF_vars(RelayFollowTimeoutP(p))
        /\ WF_vars(RelayWaitSigtermP(p))
        /\ WF_vars(RelayClearStaleRunFileP(p))
        /\ WF_vars(RelayWriteRunFileP(p))
        /\ WF_vars(RelayRestoreRunFileP(p))
        /\ WF_vars(RelayWatchSetupGoneP(p))
        /\ WF_vars(RelayWatchSigtermP(p))
        /\ WF_vars(RelayWatchStopFileP(p))
        /\ WF_vars(RelayWatchReplaceFileP(p))
        /\ WF_vars(RelayWatchReceiveUpdateP(p))
        /\ WF_vars(RelayWatchUpdateQuiesceP(p))
        /\ WF_vars(RelayWatchReplaceExitP(p))
        /\ WF_vars(RelayFastUnlinkRunFileP(p))
        /\ WF_vars(ShutCloseListenerP(p))
        /\ WF_vars(ShutAwaitFreshP(p))
        /\ WF_vars(ShutHttpTimeoutP(p))
        /\ WF_vars(ShutOpenDoneP(p))
        /\ WF_vars(ShutEngineDoneP(p))
        /\ WF_vars(ShutWorkersDoneP(p))
        /\ WF_vars(RelayUnlockAndExitP(p))
        /\ WF_vars(RelayAfterUpdateSpawnP(p))
        /\ WF_vars(RelayAfterSupersedeP(p))
    /\ WF_vars(EngineShutdownStart)
    /\ \A s \in Senders :
        /\ WF_vars(SenderWakeOnStopS(s))
        /\ WF_vars(SenderCheckExitS(s))
        /\ WF_vars(SenderPostFinishS(s))
        /\ WF_vars(SenderCancelOnSendCtxS(s))
    /\ WF_vars(EngineGraceTimeout)
    /\ WF_vars(EngineFinish)
    /\ \A c \in Conns :
        /\ WF_vars(HttpFreshEnterHandlerC(c))
        /\ WF_vars(HttpFinishExportC(c))
        /\ WF_vars(HttpCloseConnC(c))
    /\ WF_vars(RelaySweepRegularHold)
    /\ WF_vars(RelayUpdateTimerPass)
    /\ WF_vars(UpdaterAcquireLock)
    /\ WF_vars(UpdaterFinishApply)
    /\ WF_vars(UpdaterSendPass)
    /\ WF_vars(UpdaterExitOnCancel)
    /\ WF_vars(SupervisorStartChild)
    /\ WF_vars(SupervisorObserveExit)
    /\ \A h \in Hooks :
        /\ WF_vars(HookTryLockH(h))
        /\ WF_vars(HookSupersedeReadH(h))
        /\ WF_vars(HookSupersedeActH(h))
    /\ WF_vars(StopPidRead)
    /\ WF_vars(StopPidSettle)
    /\ WF_vars(StopSendSignal)
    /\ WF_vars(StopWaitFinish)
    /\ WF_vars(GateEnsureCheck)
    /\ WF_vars(GateEnsureSupersede)
    /\ WF_vars(GateEnsureWait1Ok)
    /\ WF_vars(GateEnsurePidRead)
    /\ WF_vars(GateEnsurePidSettle)
    /\ WF_vars(GateEnsureSignal)
    /\ WF_vars(GateEnsureWait2)
    /\ WF_vars(GateTryLock)
    /\ WF_vars(GateStopAndLockTry)
    /\ WF_vars(GateStopAndLockSettle)
    /\ WF_vars(GateStopAndLockSignal)
    /\ WF_vars(GateFinishAndUnlock)
    /\ WF_vars(GateRestartRelay)

LiveSpec == Spec /\ Fairness

\* ===========================================================================
\* SAFETY INVARIANTS & TEMPORAL PROPERTIES
\* ===========================================================================

\* 1. Never two active relays holding listeners/outbox simultaneously.
NoSplitBrain ==
    Cardinality({p \in Procs : IsActiveRelay(p)}) <= 1

\* 2. While WithRoutingRelayGate runs PurgeOldOutbox and fn(), no relay is active
\*    and the gate exclusively holds daemon.lock.
RoutingGateExclusive ==
    (gatePc = "in_gate") => ((\A p \in Procs : ~IsActiveRelay(p)) /\ lockHolder = GateLock)

\* 3. Stop / stopAndLock / EnsureRoutingRelay / ReplaceFile / StopFile never kill
\*    a stale crashed PID or a freshly restarted newer/routing relay.
NoWrongPIDSignaled ==
    ~wrongPidSignaled

\* 3a. Hooks write claims for a routing-capable relay and withhold them from a pre-routing one,
\*     whether or not daemon.json is readable.
ClaimsMatchRelay ==
    \A p \in Procs : (IsActiveRelay(p) /\ lockHolder = p) => (PreRoutingGone <=> procVer[p] >= 2)

\* 4. Self-update Quiesce / QuiesceDroppingPolicyWaits never drops regular (non-policy) held parts.
NoNonPolicyHoldDroppedByUpdate ==
    ~droppedNonPolicyHoldOnUpdate

\* 5. open.Wait() finishes before engineCtx is canceled (no HTTP export hits stopping engine).
NoPostEngineExport ==
    ~postEngineExport

\* 6. selfupdate.auto never clobbers an externally replaced binary.
SelfUpdateNoClobber ==
    ~clobberedExternalBinary

\* 7. Sleeping, keyless, and backoff senders wake on close(r.stopping) without waiting for Grace.
SleepingSenderExitsBeforeGrace ==
    ~sleptUntilGrace

\* 8. Liveness: whenever a live relay stops due to stopReplaced or stopUpdated
\*    while setup is present, a replacement relay eventually runs (never orphaned).
NoOrphanedHandoff ==
    []((handoffPending /\ setupPresent) => <>(AnyRelayRunning \/ ~setupPresent))

\* 9. Liveness: once shutdown starts (or an update/stop/setupGone triggers),
\*    graceful shutdown always terminates cleanly with all conns, senders, and workers done.
ShutdownTriggered ==
    procStopWhy[1] # "none" \/ procSigterm[1] \/ procReplacing[1] \/ procUpgraded[1] \/ ~setupPresent

ShutdownComplete ==
    /\ procPc[1] = "exited"
    /\ lockHolder = NoLock
    /\ ~OpenConnsExist
    /\ engineDone
    /\ AllSendersExited
    /\ (~EnableUpdate \/ updaterPc \in {"idle", "done"})

GracefulShutdownTerminates ==
    [](ShutdownTriggered => <>ShutdownComplete)

=============================================================================
