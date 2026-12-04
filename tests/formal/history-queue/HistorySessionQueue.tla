------------------------- MODULE HistorySessionQueue -------------------------
(***************************************************************************)
(* Concurrent historical session upload queue (sessionQueue.pool),         *)
(* parent-before-child finished[p] ordering, settled[] / remaining         *)
(* accounting on early route stops, routeLedger batched Done persistence   *)
(* (doneSaveBatch = 16) with immediate MarkInProgress saves, and           *)
(* RouteState disjointness across process crash / restart.                 *)
(*                                                                         *)
(* Sync commit: c4832d89fdb67a8bb1509382e79fa69b8a7fc808.                  *)
(*                                                                         *)
(* Code map:                                                               *)
(*   WorkerTakeJob        internal/history/session_queue.go:260-268,298-304*)
(*                        internal/history/parents.go:74-104               *)
(*   WorkerExit           internal/history/session_queue.go:298,315        *)
(*   WorkerWaitParent     internal/history/session_queue.go:299-304        *)
(*   WorkerStartUpload    internal/history/session_queue.go:305-306        *)
(*                        internal/history/session_upload.go:24-38,142     *)
(*   WorkerDropCanceled   internal/history/session_queue.go:305,308-313    *)
(*   WorkerPreSendSkip    internal/history/session_upload.go:46-54,65-68,  *)
(*                        212-217,222-231; session_queue.go:59-64,120-133  *)
(*   WorkerPreSendStop    internal/history/session_upload.go:60-62,182-188 *)
(*   WorkerPreSendFatal   internal/history/session_upload.go:57-59,117-119,*)
(*                        176-178,189-197                                  *)
(*   WorkerCancelPreSend  internal/history/session_upload.go:38-40,43-45,  *)
(*                        179-181,208-211,223-225                          *)
(*   WorkerMarkInProgress internal/history/session_upload.go:111-121       *)
(*                        internal/history/session_queue.go:78-83          *)
(*                        internal/history/state.go:169-189                *)
(*   WorkerDone           internal/history/session_upload.go:245           *)
(*                        internal/history/session_queue.go:135-153        *)
(*                        internal/history/state.go:191-205                *)
(*   WorkerPostSendSkip   internal/history/session_upload.go:237-244       *)
(*                        internal/history/session_queue.go:59-64          *)
(*   WorkerPermFail       internal/history/session_upload.go:205-207       *)
(*                        internal/history/session_queue.go:103-118        *)
(*                        internal/history/state.go:248-261                *)
(*   WorkerPostSendStop   internal/history/session_upload.go:187,198-204,  *)
(*                        219                                              *)
(*   WorkerPostSendFatal  internal/history/session_upload.go:189-197       *)
(*   WorkerCancelUpload   internal/history/session_upload.go:179-181,234   *)
(*   WorkerRecord         internal/history/session_queue.go:276-295,307,313*)
(*   PoolFinish           internal/history/session_queue.go:238-253,317-321*)
(*   RunFlush             internal/history/session_queue.go:50-57,214-220  *)
(*   ExternalCancel       caller ctx cancel (session_queue_test.go:194-216)*)
(*   ProcessCrash         abrupt SIGKILL before flush (preloadStates       *)
(*                        recovery at internal/history/state.go:278-304)   *)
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
    "noWaitGroupWait"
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
    dropped,              \* dropped flag in pool (session_queue.go:273,310,318)
    rejected,             \* l.b.rejected consecutive PermanentError counter
    unsaved,              \* l.unsaved buffered Done count since last SaveState
    memTags,              \* [Sessions -> SUBSET StateTags] in-memory RouteState maps
    diskTags,             \* [Sessions -> SUBSET StateTags] last atomically saved RouteState
    wPC,                  \* [Workers -> WorkerPCs]
    wSession,             \* [Workers -> 0..NumSessions]
    wOutcome,             \* [Workers -> Outcomes]
    queuePC,              \* QueuePCs
    resultKind,           \* ResultKinds
    remainingReported,    \* remaining passed to q.l.stopRoute (session_queue.go:246-252)
    sentData,             \* [Sessions -> BOOLEAN] ghost: session entered pacer.Send
    accounted,            \* [Sessions -> 0..2] ghost: times session counted in Sent+Skipped+Failed+remaining
    badChildBeforeParent  \* ghost latch: child started upload before parent closed finished[p]

poolVars == <<nextJob, finished, settled, workCtxCancelled, extCancelled, hasFirstErr, hasStop, dropped, rejected>>
ledgerVars == <<unsaved, memTags, diskTags>>
workerVars == <<wPC, wSession, wOutcome>>
queueVars == <<queuePC, resultKind, remainingReported>>
ghostVars == <<sentData, accounted, badChildBeforeParent>>
vars == <<poolVars, ledgerVars, workerVars, queueVars, ghostVars>>

Perms == Permutations(Workers)

IncCap2(n) == IF n < 2 THEN n + 1 ELSE 2

InitTags ==
    [i \in Sessions |->
        IF i \in InitialInProgress THEN {"in_progress"}
        ELSE IF i \in InitialFailed THEN {"failed"}
        ELSE {}]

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
    /\ (queuePC = "flushed") => (diskTags = memTags /\ unsaved = 0)

\* When dispatch/run completes normally, every worker goroutine has exited.
NoWorkerLeaks ==
    (queuePC \in {"dispatchDone", "flushed"}) => AllWorkersDone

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

-----------------------------------------------------------------------------
(* Worker pool loop: session_queue.go:296-316 *)

WorkerTakeJobW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "idle"
    /\ nextJob <= NumSessions
    /\ LET i == nextJob
           p == ParentOf[i]
           shouldWait ==
               /\ Break # "noParentWait"
               /\ p # 0
               /\ (p < i \/ Break = "waitEvenIfParentAfter")
       IN
       /\ nextJob' = nextJob + 1
       /\ wSession' = [wSession EXCEPT ![w] = i]
       /\ wPC' = [wPC EXCEPT ![w] = IF shouldWait THEN "waitParent" ELSE "checkCtx"]
       /\ UNCHANGED <<finished, settled, workCtxCancelled, extCancelled, hasFirstErr, hasStop, dropped, rejected,
                      ledgerVars, wOutcome, queueVars, ghostVars>>

WorkerExitW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "idle"
    /\ nextJob > NumSessions
    /\ wPC' = [wPC EXCEPT ![w] = "done"]
    /\ UNCHANGED <<poolVars, ledgerVars, wSession, wOutcome, queueVars, ghostVars>>

WorkerWaitParentW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "waitParent"
    /\ LET p == ParentOf[wSession[w]] IN
       /\ (finished[p] \/ workCtxCancelled)
       /\ wPC' = [wPC EXCEPT ![w] = "checkCtx"]
       /\ UNCHANGED <<poolVars, ledgerVars, wSession, wOutcome, queueVars, ghostVars>>

WorkerStartUploadW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "checkCtx"
    /\ ~workCtxCancelled
    /\ LET i == wSession[w]
           p == ParentOf[i]
       IN
       /\ wPC' = [wPC EXCEPT ![w] = "preSend"]
       /\ badChildBeforeParent' = (badChildBeforeParent \/ (p # 0 /\ ~finished[p]))
       /\ UNCHANGED <<poolVars, ledgerVars, wSession, wOutcome, queueVars, sentData, accounted>>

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
                      ledgerVars, wOutcome, queueVars, ghostVars>>

-----------------------------------------------------------------------------
(* uploadOneSession pre-send phase: session_upload.go:24-121, 222-231 *)

WorkerCancelPreSendW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "preSend"
    /\ workCtxCancelled
    /\ wPC' = [wPC EXCEPT ![w] = "recording"]
    /\ wOutcome' = [wOutcome EXCEPT ![w] = "err_cancel"]
    /\ UNCHANGED <<poolVars, ledgerVars, wSession, queueVars, ghostVars>>

WorkerPreSendSkipW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "preSend"
    /\ ~workCtxCancelled
    /\ AllowSkip
    /\ LET i == wSession[w]
           \* l.emptied clears InProgress/Failed and saves; l.skip leaves state untouched.
           \* Model both: here we clear if previously in_progress/failed (emptied) or keep (skip).
           clearedMem == [memTags EXCEPT ![i] = memTags[i] \ {"in_progress", "failed"}]
       IN
       /\ \E doEmptied \in BOOLEAN :
              IF doEmptied /\ (memTags[i] \cap {"in_progress", "failed"} # {})
              THEN /\ memTags' = clearedMem
                   /\ diskTags' = clearedMem
                   /\ unsaved' = 0
              ELSE UNCHANGED ledgerVars
       /\ accounted' = [accounted EXCEPT ![i] = IncCap2(@)]
       /\ wPC' = [wPC EXCEPT ![w] = "recording"]
       /\ wOutcome' = [wOutcome EXCEPT ![w] = "ok"]
       /\ UNCHANGED <<poolVars, wSession, queueVars, sentData, badChildBeforeParent>>

WorkerPreSendStopW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "preSend"
    /\ ~workCtxCancelled
    /\ AllowRouteStop
    /\ wPC' = [wPC EXCEPT ![w] = "recording"]
    /\ wOutcome' = [wOutcome EXCEPT ![w] = "stop_unsettled"]
    /\ UNCHANGED <<poolVars, ledgerVars, wSession, queueVars, ghostVars>>

WorkerPreSendFatalW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "preSend"
    /\ ~workCtxCancelled
    /\ AllowFatalErr
    /\ wPC' = [wPC EXCEPT ![w] = "recording"]
    /\ wOutcome' = [wOutcome EXCEPT ![w] = "err_fatal"]
    /\ UNCHANGED <<poolVars, ledgerVars, wSession, queueVars, ghostVars>>

WorkerMarkInProgressW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "preSend"
    /\ ~workCtxCancelled
    /\ LET i == wSession[w]
           baseTags == IF Break = "noDeleteFailedOnInProg" THEN memTags[i] ELSE memTags[i] \ {"failed"}
           newMem == [memTags EXCEPT ![i] = baseTags \cup {"in_progress"}]
       IN
       /\ memTags' = newMem
       /\ IF Break = "noSaveOnInProgress"
          THEN UNCHANGED <<diskTags, unsaved>>
          ELSE /\ diskTags' = newMem
               /\ unsaved' = 0
       /\ sentData' = [sentData EXCEPT ![i] = TRUE]
       /\ wPC' = [wPC EXCEPT ![w] = "uploading"]
       /\ UNCHANGED <<poolVars, wSession, wOutcome, queueVars, accounted, badChildBeforeParent>>

-----------------------------------------------------------------------------
(* uploadOneSession upload & finalize phase: session_upload.go:122-246 *)

WorkerCancelUploadW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "uploading"
    /\ workCtxCancelled
    /\ wPC' = [wPC EXCEPT ![w] = "recording"]
    /\ wOutcome' = [wOutcome EXCEPT ![w] = "err_cancel"]
    /\ UNCHANGED <<poolVars, ledgerVars, wSession, queueVars, ghostVars>>

WorkerDoneW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "uploading"
    /\ ~workCtxCancelled
    /\ LET i == wSession[w]
           baseTags == IF Break = "noDeleteInProgOnDone"
                       THEN memTags[i] \ {"failed"}
                       ELSE memTags[i] \ {"in_progress", "failed"}
           newMem == [memTags EXCEPT ![i] = baseTags \cup {"done"}]
           nextUnsaved == unsaved + 1
       IN
       /\ memTags' = newMem
       /\ IF nextUnsaved >= DoneSaveBatch
          THEN /\ diskTags' = newMem
               /\ unsaved' = 0
          ELSE /\ UNCHANGED diskTags
               /\ unsaved' = nextUnsaved
       /\ rejected' = 0
       /\ accounted' = [accounted EXCEPT ![i] = IncCap2(@)]
       /\ wPC' = [wPC EXCEPT ![w] = "recording"]
       /\ wOutcome' = [wOutcome EXCEPT ![w] = "ok"]
       /\ UNCHANGED <<nextJob, finished, settled, workCtxCancelled, extCancelled, hasFirstErr, hasStop, dropped,
                      wSession, queueVars, sentData, badChildBeforeParent>>

WorkerPostSendSkipW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "uploading"
    /\ ~workCtxCancelled
    /\ AllowSkip
    /\ LET i == wSession[w] IN
       /\ accounted' = [accounted EXCEPT ![i] = IncCap2(@)]
       /\ wPC' = [wPC EXCEPT ![w] = "recording"]
       /\ wOutcome' = [wOutcome EXCEPT ![w] = "ok"]
       /\ UNCHANGED <<poolVars, ledgerVars, wSession, queueVars, sentData, badChildBeforeParent>>

WorkerPermFailW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "uploading"
    /\ ~workCtxCancelled
    /\ AllowPermFail
    /\ LET i == wSession[w]
           newMem == [memTags EXCEPT ![i] = (memTags[i] \ {"in_progress"}) \cup {"failed"}]
           newRej == rejected + 1
           hitLimit == newRej >= MaxConsecReject
           out == IF ~hitLimit THEN "ok"
                  ELSE IF Break = "permStopUnsettled" THEN "stop_unsettled"
                  ELSE "stop_settled"
       IN
       /\ memTags' = newMem
       /\ diskTags' = newMem
       /\ unsaved' = 0
       /\ rejected' = newRej
       /\ accounted' = [accounted EXCEPT ![i] = IncCap2(@)]
       /\ wPC' = [wPC EXCEPT ![w] = "recording"]
       /\ wOutcome' = [wOutcome EXCEPT ![w] = out]
       /\ UNCHANGED <<nextJob, finished, settled, workCtxCancelled, extCancelled, hasFirstErr, hasStop, dropped,
                      wSession, queueVars, sentData, badChildBeforeParent>>

WorkerPostSendStopW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "uploading"
    /\ ~workCtxCancelled
    /\ AllowRouteStop
    /\ wPC' = [wPC EXCEPT ![w] = "recording"]
    /\ wOutcome' = [wOutcome EXCEPT ![w] = "stop_unsettled"]
    /\ UNCHANGED <<poolVars, ledgerVars, wSession, queueVars, ghostVars>>

WorkerPostSendFatalW(w) ==
    /\ queuePC = "running"
    /\ wPC[w] = "uploading"
    /\ ~workCtxCancelled
    /\ AllowFatalErr
    /\ wPC' = [wPC EXCEPT ![w] = "recording"]
    /\ wOutcome' = [wOutcome EXCEPT ![w] = "err_fatal"]
    /\ UNCHANGED <<poolVars, ledgerVars, wSession, queueVars, ghostVars>>

-----------------------------------------------------------------------------
(* record(i, s, err) and close(finished[i]): session_queue.go:276-295, 313 *)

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
       /\ UNCHANGED <<nextJob, extCancelled, dropped, rejected, ledgerVars, queueVars, ghostVars>>

-----------------------------------------------------------------------------
(* Pool exit, dispatch remaining calculation, flush, cancel, crash *)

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
       /\ UNCHANGED <<poolVars, ledgerVars, workerVars, sentData, badChildBeforeParent>>

RunFlush ==
    /\ queuePC = "dispatchDone"
    /\ IF unsaved > 0 /\ Break # "noFinalFlush"
       THEN /\ diskTags' = memTags
            /\ unsaved' = 0
       ELSE UNCHANGED <<diskTags, unsaved>>
    /\ queuePC' = "flushed"
    /\ UNCHANGED <<poolVars, memTags, workerVars, resultKind, remainingReported, ghostVars>>

ExternalCancel ==
    /\ AllowExternalCancel
    /\ queuePC = "running"
    /\ ~extCancelled
    /\ extCancelled' = TRUE
    /\ workCtxCancelled' = TRUE
    /\ UNCHANGED <<nextJob, finished, settled, hasFirstErr, hasStop, dropped, rejected,
                   ledgerVars, workerVars, queueVars, ghostVars>>

ProcessCrash ==
    /\ AllowCrash
    /\ queuePC \in {"running", "dispatchDone"}
    /\ queuePC' = "crashed"
    /\ UNCHANGED <<poolVars, ledgerVars, workerVars, resultKind, remainingReported, ghostVars>>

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
    \/ WorkerRecord
    \/ PoolFinish
    \/ RunFlush
    \/ ExternalCancel
    \/ ProcessCrash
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
    \/ WorkerRecordW(w)

LiveSpec ==
    /\ Spec
    /\ \A w \in Workers : WF_vars(WorkerProgress(w))
    /\ WF_vars(PoolFinish)
    /\ WF_vars(RunFlush)

\* Every worker and the queue exit cleanly under normal run, route stop, error, and cancel.
QueueTerminates == <>(queuePC \in {"flushed", "crashed"})

=============================================================================
