------------------------- MODULE HistorySessionQueue -------------------------
(***************************************************************************)
(* Concurrent historical session upload queue (sessionQueue.pool),         *)
(* parent-before-child finished[p] ordering, settled[] / remaining         *)
(* accounting on early route stops, routeLedger batched Done persistence   *)
(* (doneSaveBatch = 16) with immediate MarkInProgress saves, RouteState    *)
(* disjointness across process crash / restart, and per-session strike     *)
(* counting across runs (SessionRecord.Attempts, routeBucket.struck).      *)
(*                                                                         *)
(* Sync commit: bebf2e5e2c040678989da465e508d54acf7c62d2.                  *)
(*                                                                         *)
(* Code map (files in internal/history/):                                  *)
(*   WorkerTakeJob        session_queue.go:294-302,332-338                 *)
(*                        parents.go:83-106                                *)
(*   WorkerExit           session_queue.go:332,349                         *)
(*   WorkerWaitParent     session_queue.go:333-338                         *)
(*   WorkerStartUpload    session_queue.go:339-340                         *)
(*                        session_upload.go:24-38                          *)
(*   WorkerDropCanceled   session_queue.go:339,342-347                     *)
(*   WorkerPreSendSkip    session_upload.go:46-54,65-68,226-232,240-248    *)
(*                        session_queue.go:60-65,153-166                   *)
(*   WorkerPreSendStop    session_upload.go:60-62,188-194                  *)
(*   WorkerPreSendFatal   session_upload.go:57-59,117-120,178-180,195-203  *)
(*   WorkerCancelPreSend  session_upload.go:38-40,43-45,185-187,214-216    *)
(*   WorkerMarkInProgress session_upload.go:112-123                        *)
(*                        session_queue.go:79-84; state.go:171-197         *)
(*   WorkerDone           session_upload.go:251-254                        *)
(*                        session_queue.go:168-187; state.go:199-213       *)
(*   WorkerPostSendSkip   session_upload.go:219-221,251-253,257-271        *)
(*   WorkerPermFail       session_upload.go:211-213,234-237                *)
(*                        session_queue.go:104-122; state.go:256-271       *)
(*   WorkerPostSendStop   session_upload.go:193,204-210,224                *)
(*   WorkerTransientFail  transport.go:208,277-326                         *)
(*                        session_upload.go:217-223                        *)
(*                        session_queue.go:124-151                         *)
(*   WorkerPostSendFatal  session_upload.go:195-203                        *)
(*   WorkerCancelUpload   session_upload.go:185-187,214-216                *)
(*   WorkerRecord         session_queue.go:310-329,341,347                 *)
(*   PoolFinish           session_queue.go:277-287,351-355                 *)
(*   RunFlush             session_queue.go:51-58,248-254                   *)
(*   ExternalCancel       caller ctx cancel (session_queue_test.go)        *)
(*   ProcessCrash         abrupt SIGKILL before flush (preloadStates       *)
(*                        recovery at state.go:295-321)                    *)
(*   NextRun              next invocation (plan.go:46-74) as one queue in  *)
(*                        index order; Go resumes InProgress first, so     *)
(*                        queue-poison-unblocks puts the poison session    *)
(*                        first. Fresh routeBucket resets struck/rejected  *)
(***************************************************************************)
EXTENDS Integers, FiniteSets, TLC

CONSTANTS
    Workers,              \* worker goroutines (UploadWorkers = 4 in Go)
    NumSessions,          \* len(q.queue), 1-indexed 1..NumSessions
    ParentMode,           \* "chain" | "pairs" | "cycle" | "none"
    InitialInProgress,    \* subset of Sessions starting in st.InProgress (resumed)
    InitialFailed,        \* subset of Sessions starting in st.Failed (--retry-failed)
    DoneSaveBatch,        \* doneSaveBatch (16 in Go; scaled to 2..3)
    MaxConsecReject,      \* maxConsecutiveRejections (5 in Go; scaled to 2)
    ExtraRemaining,       \* q.extraRemaining (e.g. len(w.upload) when running w.resume)
    AllowSkip,            \* TRUE: sessions may hit pre- or post-send skips
    AllowPermFail,        \* TRUE: sessions may hit PermanentError (l.failed)
    AllowRouteStop,       \* TRUE: sessions may hit non-settled routeStop
    AllowFatalErr,        \* TRUE: sessions may hit fatal error (AccountChanged/SignInLost/saveErr)
    AllowExternalCancel,  \* TRUE: external ctx may cancel mid-run
    AllowCrash,           \* TRUE: abrupt SIGKILL may occur before flush
    AllowTransientFail,   \* TRUE: sessions may hit all-5xx TransientError (strike)
    MaxSessionFailures,   \* maxInProgressFailures (3 in Go; 2 in multi-worker configs)
    InitialStruck,        \* subset of InitialInProgress starting at MaxSessionFailures - 1
    MaxRuns,              \* consecutive `terma history upload` invocations
    PoisonSessions,       \* sessions whose every send returns qualifying 5xx
    Break                 \* "none" = real code; see ASSUME for vacuity breaks

Sessions == 1..NumSessions
StateTags == {"in_progress", "done", "failed"}

ASSUME NumSessions \in Nat \ {0}
ASSUME ParentMode \in {"chain", "pairs", "cycle", "none"}
ASSUME InitialInProgress \subseteq Sessions
ASSUME InitialFailed \subseteq Sessions
ASSUME InitialInProgress \cap InitialFailed = {}
ASSUME DoneSaveBatch \in Nat \ {0}
ASSUME MaxConsecReject \in Nat \ {0}
ASSUME ExtraRemaining \in Nat
ASSUME AllowSkip \in BOOLEAN
ASSUME AllowPermFail \in BOOLEAN
ASSUME AllowRouteStop \in BOOLEAN
ASSUME AllowFatalErr \in BOOLEAN
ASSUME AllowExternalCancel \in BOOLEAN
ASSUME AllowCrash \in BOOLEAN
ASSUME AllowTransientFail \in BOOLEAN
ASSUME MaxSessionFailures \in Nat \ {0, 1}
ASSUME InitialStruck \subseteq InitialInProgress
ASSUME MaxRuns \in Nat \ {0}
ASSUME PoisonSessions \subseteq Sessions
ASSUME Break \in {
    "none",
    "noParentWait",
    "misorderedQueue",
    "waitEvenIfParentAfter",
    "noCloseFinished",
    "permStopUnsettled",
    "markStopSettled",
    "noDroppedCheck",
    "noSaveOnInProgress",
    "noFinalFlush",
    "noDeleteFailedOnInProg",
    "noDeleteInProgOnDone",
    "noWaitGroupWait",
    "neverQuarantineOnStrike",
    "localErrStopsRoute",
    "resetAttemptsOnResume",
    "strikeOnRouteStop",
    "quarantineOnRouteStop",
    "strikeOnWorkerStopped",
    "strikeEveryRacer",
    "noStruckGuard",
    "noSaveOnStrike"
}

ParentOf ==
    IF Break = "misorderedQueue" /\ NumSessions >= 2
    THEN [i \in Sessions |-> IF i = 1 THEN 2 ELSE 0]
    ELSE CASE ParentMode = "chain" -> [i \in Sessions |-> IF i > 1 THEN i - 1 ELSE 0]
           [] ParentMode = "pairs" -> [i \in Sessions |-> IF i % 2 = 0 THEN i - 1 ELSE 0]
           [] ParentMode = "cycle" -> [i \in Sessions |-> IF i = 1 /\ NumSessions >= 2 THEN 2 ELSE IF i = 2 THEN 1 ELSE 0]
           [] OTHER                -> [i \in Sessions |-> 0]

WorkerPCs == {"idle", "waitParent", "checkCtx", "preSend", "uploading", "recording", "done"}
Outcomes == {"none", "ok", "stop_settled", "stop_unsettled", "err_cancel", "err_fatal"}
FailKinds == {"none", "strike", "perm", "local"}
QueuePCs == {"running", "dispatchDone", "flushed", "crashed"}
ResultKinds == {"none", "ok", "stopped", "error"}

VARIABLES
    nextJob,              \* FIFO head of closed buffered jobs channel (1..NumSessions+1)
    finished,             \* [Sessions -> BOOLEAN] closed state of finished[i]
    settled,              \* [Sessions -> BOOLEAN] settled[i] slice in sessionQueue.dispatch
    workCtxCancelled,     \* workCtx.Err() != nil (cancel() or external ctx cancel)
    extCancelled,         \* external ctx.Err() != nil
    hasFirstErr,          \* firstErr != nil in pool
    hasStop,              \* stop != nil in pool
    dropped,              \* dropped flag in pool (session_queue.go:307,344,352)
    rejected,             \* l.b.rejected consecutive PermanentError counter
    unsaved,              \* l.unsaved buffered Done count since last SaveState
    memTags,              \* [Sessions -> SUBSET StateTags] in-memory RouteState maps
    diskTags,             \* [Sessions -> SUBSET StateTags] last atomically saved RouteState
    wPC,                  \* [Workers -> WorkerPCs]
    wSession,             \* [Workers -> 0..NumSessions]
    wOutcome,             \* [Workers -> Outcomes]
    queuePC,              \* QueuePCs
    resultKind,           \* ResultKinds
    remainingReported,    \* remaining passed to q.l.stopRoute (session_queue.go:280-286)
    sentData,             \* [Sessions -> BOOLEAN] ghost: session entered pacer.Send
    accounted,            \* [Sessions -> 0..2] ghost: times session counted in Sent+Skipped+Failed+remaining
    badChildBeforeParent, \* ghost latch: child started upload before parent closed finished[p]
    memAttempts,          \* [Sessions -> 0..MaxSessionFailures] SessionRecord.Attempts in memory
    diskAttempts,         \* [Sessions -> 0..MaxSessionFailures] SessionRecord.Attempts on disk
    struck,               \* l.b.struck: a strike happened since the last Done this run
    runNum,               \* current invocation (1..MaxRuns)
    runInitTags,          \* ghost: diskTags when this run started
    runInitAttempts,      \* ghost: diskAttempts when this run started
    failKind,             \* ghost: why a session left the uploading state this run
    strikesSinceDone      \* ghost: strikes or quarantines since the last Done this run

poolVars == <<nextJob, finished, settled, workCtxCancelled, extCancelled, hasFirstErr, hasStop, dropped, rejected>>
ledgerVars == <<unsaved, memTags, diskTags>>
workerVars == <<wPC, wSession, wOutcome>>
queueVars == <<queuePC, resultKind, remainingReported>>
ghostVars == <<sentData, accounted, badChildBeforeParent>>
strikeVars == <<memAttempts, diskAttempts, struck, runNum, runInitTags, runInitAttempts, failKind, strikesSinceDone>>
vars == <<poolVars, ledgerVars, workerVars, queueVars, ghostVars, strikeVars>>

Perms == Permutations(Workers)

IncCap2(n) == IF n < 2 THEN n + 1 ELSE 2

InitTags ==
    [i \in Sessions |->
        IF i \in InitialInProgress THEN {"in_progress"}
        ELSE IF i \in InitialFailed THEN {"failed"}
        ELSE {}]

InitAttempts == [i \in Sessions |-> IF i \in InitialStruck THEN MaxSessionFailures - 1 ELSE 0]

PendingJobs == {j \in nextJob..NumSessions : ~settled[j]}

AllWorkersDone == \A w \in Workers : wPC[w] = "done"

TypeOK ==
    /\ nextJob \in 1..(NumSessions + 1)
    /\ finished \in [Sessions -> BOOLEAN]
    /\ settled \in [Sessions -> BOOLEAN]
    /\ workCtxCancelled \in BOOLEAN
    /\ extCancelled \in BOOLEAN
    /\ hasFirstErr \in BOOLEAN
    /\ hasStop \in BOOLEAN
    /\ dropped \in BOOLEAN
    /\ rejected \in 0..NumSessions
    /\ unsaved \in 0..NumSessions
    /\ memTags \in [Sessions -> SUBSET StateTags]
    /\ diskTags \in [Sessions -> SUBSET StateTags]
    /\ wPC \in [Workers -> WorkerPCs]
    /\ wSession \in [Workers -> 0..NumSessions]
    /\ wOutcome \in [Workers -> Outcomes]
    /\ queuePC \in QueuePCs
    /\ resultKind \in ResultKinds
    /\ remainingReported \in 0..(ExtraRemaining + NumSessions)
    /\ sentData \in [Sessions -> BOOLEAN]
    /\ accounted \in [Sessions -> 0..2]
    /\ badChildBeforeParent \in BOOLEAN
    /\ memAttempts \in [Sessions -> 0..MaxSessionFailures]
    /\ diskAttempts \in [Sessions -> 0..MaxSessionFailures]
    /\ struck \in BOOLEAN
    /\ runNum \in 1..MaxRuns
    /\ runInitTags \in [Sessions -> SUBSET StateTags]
    /\ runInitAttempts \in [Sessions -> 0..MaxSessionFailures]
    /\ failKind \in [Sessions -> FailKinds]
    /\ strikesSinceDone \in 0..NumSessions

-----------------------------------------------------------------------------
(* Safety invariants *)

\* No child session starts uploading before its parent finishes (when parent is
\* in the queue).
ParentBeforeChild == ~badChildBeforeParent

\* On normal completion or early route stop (policy change, throttle budget,
\* RouteError, OrgAccessLost, or maxConsecutiveRejections), settled[] accounts
\* for every session exactly once (zero double-counting, zero lost sessions).
AccurateSettledCount ==
    (queuePC \in {"dispatchDone", "flushed"} /\ resultKind \in {"ok", "stopped"}) =>
        /\ \A i \in Sessions : accounted[i] = 1
        /\ (resultKind = "ok" => \A i \in Sessions : settled[i])
        /\ (resultKind = "stopped" =>
               remainingReported = ExtraRemaining + Cardinality({i \in Sessions : ~settled[i]}))

\* A session is never simultaneously in more than one of Done, InProgress, Failed
\* in memory or on disk.
RouteStateDisjoint ==
    \A i \in Sessions :
        /\ Cardinality(memTags[i]) <= 1
        /\ Cardinality(diskTags[i]) <= 1

\* Every started session was atomically persisted via markInProgress before
\* sending; an abrupt crash before doneSaveBatch flushes leaves every Done
\* session either already Done or InProgress (resumable via preloadStates) on
\* disk; and clean exit flushes all buffered Done entries.
CrashResumeSafe ==
    /\ \A i \in Sessions :
           sentData[i] => diskTags[i] \in {{"in_progress"}, {"done"}, {"failed"}}
    /\ \A i \in Sessions :
           ("done" \in memTags[i]) => diskTags[i] \in {{"in_progress"}, {"done"}}
    /\ \A i \in Sessions :
           ("in_progress" \in memTags[i]) => (diskTags[i] = {"in_progress"} /\ diskAttempts[i] = memAttempts[i])
    /\ (queuePC = "flushed") => (diskTags = memTags /\ unsaved = 0 /\ diskAttempts = memAttempts)

\* When dispatch/run completes normally, every worker goroutine has exited.
NoWorkerLeaks ==
    (queuePC \in {"dispatchDone", "flushed"}) => AllWorkersDone

\* Strike counts live only on InProgress records and never reach the limit
\* there: the strike that reaches it moves the session to Failed.
AttemptsBounded ==
    \A i \in Sessions :
        /\ ("in_progress" \notin memTags[i] => memAttempts[i] = 0)
        /\ ("in_progress" \notin diskTags[i] => diskAttempts[i] = 0)
        /\ memAttempts[i] < MaxSessionFailures
        /\ diskAttempts[i] < MaxSessionFailures

\* --retry-failed resumes a Failed session one strike short of the limit.
BaseAtt(i) == IF "failed" \in runInitTags[i] THEN MaxSessionFailures - 1 ELSE runInitAttempts[i]

\* Only a qualifying all-5xx send failure (failKind = "strike") adds a strike or
\* quarantines; neutral stops, cancels, peer stops and skips never do.
NoFalseStrike ==
    \A i \in Sessions :
        /\ ("in_progress" \in memTags[i] /\ sentData[i]) =>
               memAttempts[i] = BaseAtt(i) + (IF failKind[i] = "strike" THEN 1 ELSE 0)
        /\ ("in_progress" \in memTags[i] /\ ~sentData[i]) => memAttempts[i] = runInitAttempts[i]
        /\ ("failed" \in memTags[i] /\ sentData[i]) =>
               (failKind[i] \in {"perm", "local"} \/ (failKind[i] = "strike" /\ BaseAtt(i) + 1 >= MaxSessionFailures))
        /\ ("failed" \in diskTags[i] /\ sentData[i]) =>
               (failKind[i] \in {"perm", "local"} \/ (failKind[i] = "strike" /\ BaseAtt(i) + 1 >= MaxSessionFailures))

\* The strike that reaches the limit, and a confirmed local error after the
\* first chunk, both move the session to Failed in memory and on disk.
PoisonQuarantined ==
    \A i \in Sessions :
        ((failKind[i] = "strike" /\ BaseAtt(i) + 1 >= MaxSessionFailures) \/ failKind[i] = "local") =>
            ("failed" \in memTags[i] /\ "failed" \in diskTags[i])

\* l.b.struck: at most one strike or quarantine between successful uploads in a run.
StrikesSinceDoneAtMostOne == strikesSinceDone <= 1

-----------------------------------------------------------------------------
(* Initial state *)

Init ==
    /\ nextJob = 1
    /\ finished = [i \in Sessions |-> FALSE]
    /\ settled = [i \in Sessions |-> FALSE]
    /\ workCtxCancelled = FALSE
    /\ extCancelled = FALSE
    /\ hasFirstErr = FALSE
    /\ hasStop = FALSE
    /\ dropped = FALSE
    /\ rejected = 0
    /\ unsaved = 0
    /\ memTags = InitTags
    /\ diskTags = InitTags
    /\ wPC = [w \in Workers |-> "idle"]
    /\ wSession = [w \in Workers |-> 0]
    /\ wOutcome = [w \in Workers |-> "none"]
    /\ queuePC = "running"
    /\ resultKind = "none"
    /\ remainingReported = 0
    /\ sentData = [i \in Sessions |-> FALSE]
    /\ accounted = [i \in Sessions |-> 0]
    /\ badChildBeforeParent = FALSE
    /\ memAttempts = InitAttempts
    /\ diskAttempts = InitAttempts
    /\ struck = FALSE
    /\ runNum = 1
    /\ runInitTags = InitTags
    /\ runInitAttempts = InitAttempts
    /\ failKind = [i \in Sessions |-> "none"]
    /\ strikesSinceDone = 0

-----------------------------------------------------------------------------
(* Worker pool loop: session_queue.go:330-350 *)

WorkerTakeJobW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "idle"
    /\ PendingJobs # {}
    /\ LET i == CHOOSE j \in PendingJobs : \A k \in PendingJobs : j <= k
           p == ParentOf[i]
           shouldWait ==
               /\ Break # "noParentWait"
               /\ p # 0
               /\ (p < i \/ Break = "waitEvenIfParentAfter")
       IN
       /\ nextJob' = i + 1
       /\ wSession' = [wSession EXCEPT ![w] = i]
       /\ wPC' = [wPC EXCEPT ![w] = IF shouldWait THEN "waitParent" ELSE "checkCtx"]
       /\ UNCHANGED <<finished, settled, workCtxCancelled, extCancelled, hasFirstErr, hasStop, dropped, rejected,
                      ledgerVars, wOutcome, queueVars, ghostVars, strikeVars>>

WorkerExitW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "idle"
    /\ PendingJobs = {}
    /\ wPC' = [wPC EXCEPT ![w] = "done"]
    /\ UNCHANGED <<poolVars, ledgerVars, wSession, wOutcome, queueVars, ghostVars, strikeVars>>

WorkerWaitParentW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "waitParent"
    /\ LET p == ParentOf[wSession[w]] IN
       /\ (finished[p] \/ workCtxCancelled)
       /\ wPC' = [wPC EXCEPT ![w] = "checkCtx"]
       /\ UNCHANGED <<poolVars, ledgerVars, wSession, wOutcome, queueVars, ghostVars, strikeVars>>

WorkerStartUploadW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "checkCtx"
    /\ ~workCtxCancelled
    /\ LET i == wSession[w]
           p == ParentOf[i]
       IN
       /\ wPC' = [wPC EXCEPT ![w] = "preSend"]
       /\ badChildBeforeParent' = (badChildBeforeParent \/ (p # 0 /\ ~finished[p]))
       /\ UNCHANGED <<poolVars, ledgerVars, wSession, wOutcome, queueVars, sentData, accounted, strikeVars>>

WorkerDropCanceledW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "checkCtx"
    /\ workCtxCancelled
    /\ LET i == wSession[w] IN
       /\ dropped' = TRUE
       /\ finished' = IF Break = "noCloseFinished" /\ i = 1 THEN finished ELSE [finished EXCEPT ![i] = TRUE]
       /\ wPC' = [wPC EXCEPT ![w] = "idle"]
       /\ wSession' = [wSession EXCEPT ![w] = 0]
       /\ UNCHANGED <<nextJob, settled, workCtxCancelled, extCancelled, hasFirstErr, hasStop, rejected,
                      ledgerVars, wOutcome, queueVars, ghostVars, strikeVars>>

-----------------------------------------------------------------------------
(* uploadOneSession pre-send phase: session_upload.go:24-121, 216-225 *)

WorkerCancelPreSendW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "preSend"
    /\ workCtxCancelled
    /\ wPC' = [wPC EXCEPT ![w] = "recording"]
    /\ wOutcome' = [wOutcome EXCEPT ![w] = "err_cancel"]
    /\ UNCHANGED <<poolVars, ledgerVars, wSession, queueVars, ghostVars, strikeVars>>

WorkerPreSendSkipW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "preSend"
    /\ ~workCtxCancelled
    /\ AllowSkip
    /\ wSession[w] \notin PoisonSessions
    /\ LET i == wSession[w]
           \* l.emptied clears InProgress/Failed and saves; l.skip leaves state untouched.
           \* Model both: here we clear if previously in_progress/failed (emptied) or keep (skip).
           clearedMem == [memTags EXCEPT ![i] = memTags[i] \ {"in_progress", "failed"}]
           clearedAtt == [memAttempts EXCEPT ![i] = 0]
       IN
       /\ \E doEmptied \in BOOLEAN :
              IF doEmptied /\ (memTags[i] \cap {"in_progress", "failed"} # {})
              THEN /\ memTags' = clearedMem
                   /\ diskTags' = clearedMem
                   /\ memAttempts' = clearedAtt
                   /\ diskAttempts' = clearedAtt
                   /\ unsaved' = 0
              ELSE UNCHANGED <<ledgerVars, memAttempts, diskAttempts>>
       /\ accounted' = [accounted EXCEPT ![i] = IncCap2(@)]
       /\ wPC' = [wPC EXCEPT ![w] = "recording"]
       /\ wOutcome' = [wOutcome EXCEPT ![w] = "ok"]
       /\ UNCHANGED <<poolVars, wSession, queueVars, sentData, badChildBeforeParent,
                      struck, runNum, runInitTags, runInitAttempts, failKind, strikesSinceDone>>

WorkerPreSendStopW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "preSend"
    /\ ~workCtxCancelled
    /\ AllowRouteStop
    /\ wPC' = [wPC EXCEPT ![w] = "recording"]
    /\ wOutcome' = [wOutcome EXCEPT ![w] = "stop_unsettled"]
    /\ UNCHANGED <<poolVars, ledgerVars, wSession, queueVars, ghostVars, strikeVars>>

WorkerPreSendFatalW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "preSend"
    /\ ~workCtxCancelled
    /\ AllowFatalErr
    /\ wPC' = [wPC EXCEPT ![w] = "recording"]
    /\ wOutcome' = [wOutcome EXCEPT ![w] = "err_fatal"]
    /\ UNCHANGED <<poolVars, ledgerVars, wSession, queueVars, ghostVars, strikeVars>>

WorkerMarkInProgressW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "preSend"
    /\ ~workCtxCancelled
    /\ LET i == wSession[w]
           baseTags == IF Break = "noDeleteFailedOnInProg" THEN memTags[i] ELSE memTags[i] \ {"failed"}
           newMem == [memTags EXCEPT ![i] = baseTags \cup {"in_progress"}]
           newAtt == IF "in_progress" \in memTags[i]
                     THEN IF Break = "resetAttemptsOnResume" THEN 0 ELSE memAttempts[i]
                     ELSE IF "failed" \in memTags[i] THEN MaxSessionFailures - 1
                     ELSE 0
           newAttempts == [memAttempts EXCEPT ![i] = newAtt]
       IN
       /\ memTags' = newMem
       /\ memAttempts' = newAttempts
       /\ IF Break = "noSaveOnInProgress"
          THEN UNCHANGED <<diskTags, unsaved, diskAttempts>>
          ELSE /\ diskTags' = newMem
               /\ diskAttempts' = newAttempts
               /\ unsaved' = 0
       /\ sentData' = [sentData EXCEPT ![i] = TRUE]
       /\ wPC' = [wPC EXCEPT ![w] = "uploading"]
       /\ UNCHANGED <<poolVars, wSession, wOutcome, queueVars, accounted, badChildBeforeParent,
                      struck, runNum, runInitTags, runInitAttempts, failKind, strikesSinceDone>>

-----------------------------------------------------------------------------
(* uploadOneSession upload & finalize phase: session_upload.go:122-260 *)

WorkerCancelUploadW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "uploading"
    /\ workCtxCancelled
    /\ wPC' = [wPC EXCEPT ![w] = "recording"]
    /\ wOutcome' = [wOutcome EXCEPT ![w] = "err_cancel"]
    /\ UNCHANGED <<poolVars, ledgerVars, wSession, queueVars, ghostVars, strikeVars>>

WorkerDoneW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "uploading"
    /\ ~workCtxCancelled
    /\ wSession[w] \notin PoisonSessions
    /\ LET i == wSession[w]
           baseTags == IF Break = "noDeleteInProgOnDone"
                       THEN memTags[i] \ {"failed"}
                       ELSE memTags[i] \ {"in_progress", "failed"}
           newMem == [memTags EXCEPT ![i] = baseTags \cup {"done"}]
           newAttempts == [memAttempts EXCEPT ![i] = 0]
           nextUnsaved == unsaved + 1
       IN
       /\ memTags' = newMem
       /\ memAttempts' = newAttempts
       /\ IF nextUnsaved >= DoneSaveBatch
          THEN /\ diskTags' = newMem
               /\ diskAttempts' = newAttempts
               /\ unsaved' = 0
          ELSE /\ UNCHANGED <<diskTags, diskAttempts>>
               /\ unsaved' = nextUnsaved
       /\ rejected' = 0
       /\ struck' = FALSE
       /\ strikesSinceDone' = 0
       /\ accounted' = [accounted EXCEPT ![i] = IncCap2(@)]
       /\ wPC' = [wPC EXCEPT ![w] = "recording"]
       /\ wOutcome' = [wOutcome EXCEPT ![w] = "ok"]
       /\ UNCHANGED <<nextJob, finished, settled, workCtxCancelled, extCancelled, hasFirstErr, hasStop, dropped,
                      wSession, queueVars, sentData, badChildBeforeParent,
                      runNum, runInitTags, runInitAttempts, failKind>>

WorkerPostSendSkipW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "uploading"
    /\ ~workCtxCancelled
    /\ AllowSkip
    /\ wSession[w] \notin PoisonSessions
    /\ LET i == wSession[w] IN
       /\ accounted' = [accounted EXCEPT ![i] = IncCap2(@)]
       /\ wPC' = [wPC EXCEPT ![w] = "recording"]
       /\ wOutcome' = [wOutcome EXCEPT ![w] = "ok"]
       /\ UNCHANGED <<poolVars, ledgerVars, wSession, queueVars, sentData, badChildBeforeParent, strikeVars>>

\* isLocal = FALSE: server PermanentError (4xx / partial success).
\* isLocal = TRUE: confirmed reader or encode error after the first chunk on an
\* unchanged transcript (PermanentError with Status 0: no rejection count).
WorkerPermFailW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "uploading"
    /\ ~workCtxCancelled
    /\ AllowPermFail
    /\ wSession[w] \notin PoisonSessions
    /\ \E isLocal \in BOOLEAN :
       LET i == wSession[w]
           newMem == [memTags EXCEPT ![i] = (memTags[i] \ {"in_progress"}) \cup {"failed"}]
           newAttempts == [memAttempts EXCEPT ![i] = 0]
           newRej == IF isLocal THEN rejected ELSE rejected + 1
           hitLimit == ~isLocal /\ newRej >= MaxConsecReject
           out == IF ~hitLimit THEN "ok"
                  ELSE IF Break = "permStopUnsettled" THEN "stop_unsettled"
                  ELSE "stop_settled"
       IN
       IF isLocal /\ Break = "localErrStopsRoute"
       THEN /\ failKind' = [failKind EXCEPT ![i] = "local"]
            /\ wPC' = [wPC EXCEPT ![w] = "recording"]
            /\ wOutcome' = [wOutcome EXCEPT ![w] = "stop_unsettled"]
            /\ UNCHANGED <<poolVars, ledgerVars, wSession, queueVars, ghostVars,
                           memAttempts, diskAttempts, struck, runNum, runInitTags, runInitAttempts, strikesSinceDone>>
       ELSE /\ memTags' = newMem
            /\ diskTags' = newMem
            /\ memAttempts' = newAttempts
            /\ diskAttempts' = newAttempts
            /\ unsaved' = 0
            /\ rejected' = newRej
            /\ failKind' = [failKind EXCEPT ![i] = IF isLocal THEN "local" ELSE "perm"]
            /\ accounted' = [accounted EXCEPT ![i] = IncCap2(@)]
            /\ wPC' = [wPC EXCEPT ![w] = "recording"]
            /\ wOutcome' = [wOutcome EXCEPT ![w] = out]
            /\ UNCHANGED <<nextJob, finished, settled, workCtxCancelled, extCancelled, hasFirstErr, hasStop, dropped,
                           wSession, queueVars, sentData, badChildBeforeParent,
                           struck, runNum, runInitTags, runInitAttempts, strikesSinceDone>>

\* Neutral post-send stops (policy change, OrgAccessLost, RouteError, 429/503
\* budget, network or captive-portal TransientError, untyped callback error)
\* leave tags and strike counts untouched.
WorkerPostSendStopW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "uploading"
    /\ ~workCtxCancelled
    /\ AllowRouteStop
    /\ wSession[w] \notin PoisonSessions
    /\ LET i == wSession[w]
           bumped == [memAttempts EXCEPT ![i] = memAttempts[i] + 1]
           quarantined == [memTags EXCEPT ![i] = (memTags[i] \ {"in_progress"}) \cup {"failed"}]
           cleared == [memAttempts EXCEPT ![i] = 0]
       IN
       /\ IF Break = "strikeOnRouteStop" /\ memAttempts[i] + 1 < MaxSessionFailures
          THEN /\ memAttempts' = bumped
               /\ diskAttempts' = bumped
               /\ diskTags' = memTags
               /\ unsaved' = 0
               /\ UNCHANGED memTags
          ELSE IF Break = "quarantineOnRouteStop" /\ memAttempts[i] = MaxSessionFailures - 1
          THEN /\ memTags' = quarantined
               /\ diskTags' = quarantined
               /\ memAttempts' = cleared
               /\ diskAttempts' = cleared
               /\ unsaved' = 0
          ELSE UNCHANGED <<ledgerVars, memAttempts, diskAttempts>>
       /\ wPC' = [wPC EXCEPT ![w] = "recording"]
       /\ wOutcome' = [wOutcome EXCEPT ![w] = "stop_unsettled"]
       /\ UNCHANGED <<poolVars, wSession, queueVars, ghostVars,
                      struck, runNum, runInitTags, runInitAttempts, failKind, strikesSinceDone>>

\* All network retries returned qualifying 5xx/408 (TransientError.strike) on an
\* unchanged transcript: recordSendFailure under l.mu (session_queue.go).
WorkerTransientFailW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "uploading"
    /\ AllowTransientFail
    /\ (PoisonSessions = {} \/ wSession[w] \in PoisonSessions)
    /\ (~workCtxCancelled \/ Break = "strikeOnWorkerStopped")
    /\ LET i == wSession[w]
           nextAtt == memAttempts[i] + 1
           strikeAtt == [memAttempts EXCEPT ![i] = IF nextAtt <= MaxSessionFailures THEN nextAtt ELSE MaxSessionFailures]
           quarantined == [memTags EXCEPT ![i] = (memTags[i] \ {"in_progress"}) \cup {"failed"}]
           cleared == [memAttempts EXCEPT ![i] = 0]
       IN
       /\ failKind' = IF ~workCtxCancelled /\ ~struck THEN [failKind EXCEPT ![i] = "strike"] ELSE failKind
       /\ wPC' = [wPC EXCEPT ![w] = "recording"]
       /\ IF struck /\ Break # "noStruckGuard"
          THEN /\ wOutcome' = [wOutcome EXCEPT ![w] = "stop_unsettled"]
               /\ UNCHANGED <<ledgerVars, memAttempts, diskAttempts, struck, strikesSinceDone, accounted>>
          ELSE IF nextAtt < MaxSessionFailures \/ Break = "neverQuarantineOnStrike"
          THEN /\ memAttempts' = strikeAtt
               /\ IF Break = "noSaveOnStrike"
                  THEN UNCHANGED <<diskTags, diskAttempts, unsaved>>
                  ELSE /\ diskTags' = memTags
                       /\ diskAttempts' = strikeAtt
                       /\ unsaved' = 0
               /\ struck' = IF Break = "strikeEveryRacer" THEN struck ELSE TRUE
               /\ strikesSinceDone' = strikesSinceDone + 1
               /\ wOutcome' = [wOutcome EXCEPT ![w] = "stop_unsettled"]
               /\ UNCHANGED <<memTags, accounted>>
          ELSE /\ memTags' = quarantined
               /\ diskTags' = quarantined
               /\ memAttempts' = cleared
               /\ diskAttempts' = cleared
               /\ unsaved' = 0
               /\ struck' = TRUE
               /\ strikesSinceDone' = strikesSinceDone + 1
               /\ accounted' = [accounted EXCEPT ![i] = IncCap2(@)]
               /\ wOutcome' = [wOutcome EXCEPT ![w] = "ok"]
       /\ UNCHANGED <<poolVars, wSession, queueVars, sentData, badChildBeforeParent,
                      runNum, runInitTags, runInitAttempts>>

WorkerPostSendFatalW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "uploading"
    /\ ~workCtxCancelled
    /\ AllowFatalErr
    /\ wPC' = [wPC EXCEPT ![w] = "recording"]
    /\ wOutcome' = [wOutcome EXCEPT ![w] = "err_fatal"]
    /\ UNCHANGED <<poolVars, ledgerVars, wSession, queueVars, ghostVars, strikeVars>>

-----------------------------------------------------------------------------
(* record(i, s, err) and close(finished[i]): session_queue.go:310-329, 347 *)

WorkerRecordW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "recording"
    /\ LET i == wSession[w]
           out == wOutcome[w]
           abandoned == (out = "err_cancel") /\ workCtxCancelled /\ ~extCancelled
       IN
       /\ CASE out = "ok" ->
               /\ settled' = [settled EXCEPT ![i] = TRUE]
               /\ UNCHANGED <<workCtxCancelled, hasFirstErr, hasStop>>
            [] out = "stop_settled" ->
               /\ settled' = [settled EXCEPT ![i] = TRUE]
               /\ hasStop' = TRUE
               /\ workCtxCancelled' = IF ~hasStop THEN TRUE ELSE workCtxCancelled
               /\ UNCHANGED hasFirstErr
            [] out = "stop_unsettled" ->
               /\ settled' = [settled EXCEPT ![i] = IF Break = "markStopSettled" THEN TRUE ELSE FALSE]
               /\ hasStop' = TRUE
               /\ workCtxCancelled' = IF ~hasStop THEN TRUE ELSE workCtxCancelled
               /\ UNCHANGED hasFirstErr
            [] out = "err_cancel" ->
               /\ IF ~hasFirstErr /\ ~abandoned
                  THEN /\ hasFirstErr' = TRUE
                       /\ workCtxCancelled' = TRUE
                  ELSE UNCHANGED <<hasFirstErr, workCtxCancelled>>
               /\ UNCHANGED <<settled, hasStop>>
            [] out = "err_fatal" ->
               /\ IF ~hasFirstErr
                  THEN /\ hasFirstErr' = TRUE
                       /\ workCtxCancelled' = TRUE
                  ELSE UNCHANGED <<hasFirstErr, workCtxCancelled>>
               /\ UNCHANGED <<settled, hasStop>>
       /\ finished' = IF Break = "noCloseFinished" /\ i = 1 THEN finished ELSE [finished EXCEPT ![i] = TRUE]
       /\ wPC' = [wPC EXCEPT ![w] = "idle"]
       /\ wSession' = [wSession EXCEPT ![w] = 0]
       /\ wOutcome' = [wOutcome EXCEPT ![w] = "none"]
       /\ UNCHANGED <<nextJob, extCancelled, dropped, rejected, ledgerVars, queueVars, ghostVars, strikeVars>>

-----------------------------------------------------------------------------
(* Pool exit, dispatch remaining calculation, flush, cancel, crash, next run *)

PoolFinish ==
    /\ queuePC = "running"
    /\ (AllWorkersDone \/ (Break = "noWaitGroupWait" /\ workCtxCancelled))
    /\ LET finalErr == hasFirstErr \/ (~hasStop /\ dropped /\ Break # "noDroppedCheck")
           unsettled == {i \in Sessions : ~settled[i]}
       IN
       /\ queuePC' = "dispatchDone"
       /\ IF finalErr
          THEN /\ resultKind' = "error"
               /\ remainingReported' = 0
               /\ UNCHANGED accounted
          ELSE IF hasStop
               THEN /\ resultKind' = "stopped"
                    /\ remainingReported' = ExtraRemaining + Cardinality(unsettled)
                    /\ accounted' = [i \in Sessions |-> IF i \in unsettled THEN IncCap2(accounted[i]) ELSE accounted[i]]
               ELSE /\ resultKind' = "ok"
                    /\ remainingReported' = 0
                    /\ UNCHANGED accounted
       /\ UNCHANGED <<poolVars, ledgerVars, workerVars, sentData, badChildBeforeParent, strikeVars>>

RunFlush ==
    /\ queuePC = "dispatchDone"
    /\ IF unsaved > 0 /\ Break # "noFinalFlush"
       THEN /\ diskTags' = memTags
            /\ diskAttempts' = memAttempts
            /\ unsaved' = 0
       ELSE UNCHANGED <<diskTags, unsaved, diskAttempts>>
    /\ queuePC' = "flushed"
    /\ UNCHANGED <<poolVars, memTags, workerVars, resultKind, remainingReported, ghostVars,
                   memAttempts, struck, runNum, runInitTags, runInitAttempts, failKind, strikesSinceDone>>

ExternalCancel ==
    /\ AllowExternalCancel
    /\ queuePC = "running"
    /\ ~extCancelled
    /\ extCancelled' = TRUE
    /\ workCtxCancelled' = TRUE
    /\ UNCHANGED <<nextJob, finished, settled, hasFirstErr, hasStop, dropped, rejected,
                   ledgerVars, workerVars, queueVars, ghostVars, strikeVars>>

ProcessCrash ==
    /\ AllowCrash
    /\ queuePC \in {"running", "dispatchDone"}
    /\ queuePC' = "crashed"
    /\ UNCHANGED <<poolVars, ledgerVars, workerVars, resultKind, remainingReported, ghostVars, strikeVars>>

\* The next `terma history upload` invocation: a fresh routeBucket (struck and
\* rejected reset) reloads state.json; Done and Failed sessions are skipped.
\* The rest run as one queue in index order. Go runs w.resume (InProgress)
\* before w.upload, so multi-run configs put the poison session first.
NextRun ==
    /\ queuePC = "flushed"
    /\ runNum < MaxRuns
    /\ \E i \in Sessions : diskTags[i] \cap {"done", "failed"} = {}
    /\ LET skip == [i \in Sessions |-> diskTags[i] \cap {"done", "failed"} # {}] IN
       /\ runNum' = runNum + 1
       /\ nextJob' = 1
       /\ finished' = skip
       /\ settled' = skip
       /\ workCtxCancelled' = FALSE
       /\ extCancelled' = FALSE
       /\ hasFirstErr' = FALSE
       /\ hasStop' = FALSE
       /\ dropped' = FALSE
       /\ rejected' = 0
       /\ struck' = FALSE
       /\ unsaved' = 0
       /\ memTags' = diskTags
       /\ memAttempts' = diskAttempts
       /\ runInitTags' = diskTags
       /\ runInitAttempts' = diskAttempts
       /\ wPC' = [w \in Workers |-> "idle"]
       /\ wSession' = [w \in Workers |-> 0]
       /\ wOutcome' = [w \in Workers |-> "none"]
       /\ queuePC' = "running"
       /\ resultKind' = "none"
       /\ remainingReported' = 0
       /\ sentData' = [i \in Sessions |-> FALSE]
       /\ accounted' = [i \in Sessions |-> IF skip[i] THEN 1 ELSE 0]
       /\ failKind' = [i \in Sessions |-> "none"]
       /\ strikesSinceDone' = 0
       /\ UNCHANGED <<diskTags, diskAttempts, badChildBeforeParent>>

Terminated ==
    /\ queuePC \in {"flushed", "crashed"}
    /\ UNCHANGED vars

-----------------------------------------------------------------------------
(* Named top-level actions for TLC and statechart traces *)

WorkerTakeJob == \E w \in Workers : WorkerTakeJobW(w)
WorkerExit == \E w \in Workers : WorkerExitW(w)
WorkerWaitParent == \E w \in Workers : WorkerWaitParentW(w)
WorkerStartUpload == \E w \in Workers : WorkerStartUploadW(w)
WorkerDropCanceled == \E w \in Workers : WorkerDropCanceledW(w)
WorkerCancelPreSend == \E w \in Workers : WorkerCancelPreSendW(w)
WorkerPreSendSkip == \E w \in Workers : WorkerPreSendSkipW(w)
WorkerPreSendStop == \E w \in Workers : WorkerPreSendStopW(w)
WorkerPreSendFatal == \E w \in Workers : WorkerPreSendFatalW(w)
WorkerMarkInProgress == \E w \in Workers : WorkerMarkInProgressW(w)
WorkerCancelUpload == \E w \in Workers : WorkerCancelUploadW(w)
WorkerDone == \E w \in Workers : WorkerDoneW(w)
WorkerPostSendSkip == \E w \in Workers : WorkerPostSendSkipW(w)
WorkerPermFail == \E w \in Workers : WorkerPermFailW(w)
WorkerPostSendStop == \E w \in Workers : WorkerPostSendStopW(w)
WorkerPostSendFatal == \E w \in Workers : WorkerPostSendFatalW(w)
WorkerTransientFail == \E w \in Workers : WorkerTransientFailW(w)
WorkerRecord == \E w \in Workers : WorkerRecordW(w)

Next ==
    \/ WorkerTakeJob
    \/ WorkerExit
    \/ WorkerWaitParent
    \/ WorkerStartUpload
    \/ WorkerDropCanceled
    \/ WorkerCancelPreSend
    \/ WorkerPreSendSkip
    \/ WorkerPreSendStop
    \/ WorkerPreSendFatal
    \/ WorkerMarkInProgress
    \/ WorkerCancelUpload
    \/ WorkerDone
    \/ WorkerPostSendSkip
    \/ WorkerPermFail
    \/ WorkerPostSendStop
    \/ WorkerPostSendFatal
    \/ WorkerTransientFail
    \/ WorkerRecord
    \/ PoolFinish
    \/ RunFlush
    \/ ExternalCancel
    \/ ProcessCrash
    \/ NextRun
    \/ Terminated

-----------------------------------------------------------------------------
(* Specifications and liveness *)

Spec == Init /\ [][Next]_vars

WorkerProgress(w) ==
    \/ WorkerTakeJobW(w)
    \/ WorkerExitW(w)
    \/ WorkerWaitParentW(w)
    \/ WorkerStartUploadW(w)
    \/ WorkerDropCanceledW(w)
    \/ WorkerCancelPreSendW(w)
    \/ WorkerMarkInProgressW(w)
    \/ WorkerCancelUploadW(w)
    \/ WorkerDoneW(w)
    \/ (wSession[w] \in PoisonSessions /\ WorkerTransientFailW(w))
    \/ WorkerRecordW(w)

LiveSpec ==
    /\ Spec
    /\ \A w \in Workers : WF_vars(WorkerProgress(w))
    /\ WF_vars(PoolFinish)
    /\ WF_vars(RunFlush)
    /\ WF_vars(NextRun)

\* Every worker and the queue exit cleanly under normal run, route stop, error, and cancel.
QueueTerminates == <>(queuePC \in {"flushed", "crashed"})

\* QA #74 P1-1: across runs, a session whose every send returns qualifying 5xx
\* is set aside and every other session in the project eventually uploads.
HealthySessionsUnblock == <>(\A i \in Sessions \ PoisonSessions : "done" \in diskTags[i])

=============================================================================
