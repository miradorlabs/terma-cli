--------------------------- MODULE HistoryHoldings ---------------------------
(***************************************************************************)
(* Parallel APIHoldingsChecker.Check / forEachFilter worker pool sharing   *)
(* one pauseGate (wait/hold/passed without epoch) across multi-page        *)
(* filter chunks, overlapping 429/503 Retry-After holds, throttle budget   *)
(* exhaustion, first-error cancel(err) cause preservation, and HeldSet     *)
(* integrity.                                                              *)
(*                                                                         *)
(* Plan-3 additions: each chunk is first sent as one batch                 *)
(* POST /v1/ai/sessions/holdings; only a data-host 404 switches the        *)
(* checker (per base URL) to the legacy paginated GET, run sequentially    *)
(* inside the same worker; transient network errors (DNS, dial, reset,     *)
(* captive portal) hold the shared pauseGate for an offline backoff with   *)
(* zero throttle budget spent, like a 429 hold.                            *)
(*                                                                         *)
(* Sync commit: c4832d89fdb67a8bb1509382e79fa69b8a7fc808 for the existing  *)
(* actions; actions marked [plan-3] follow the plan-3 design.              *)
(*                                                                         *)
(* Code map:                                                               *)
(*   WorkerTakeFilter     internal/history/holdings.go:137-148,161-164     *)
(*   WorkerExit           internal/history/holdings.go:145,154             *)
(*   GateCheck            internal/history/holdings.go:207-211             *)
(*                        internal/history/pacer.go:62-71,96-103           *)
(*   GateSleepWake        internal/history/pacer.go:104-108                *)
(*   GetPage200           internal/history/holdings.go:120-123,161-196     *)
(*                        [plan-3] holdings_batch.go POST 200 (whole chunk)*)
(*   GetPage429           internal/history/holdings.go:212-222             *)
(*                        internal/history/pacer.go:73-80                  *)
(*                        internal/history/retry_wait.go:104-116           *)
(*   GetPageChunkErr      internal/history/holdings.go:172-195,213-215     *)
(*                        [plan-3] 400/401/403/405/500/auth-host 404       *)
(*   PostResp404          [plan-3] holdings_batch.go data-host 404 ->      *)
(*                        fallbackLegacyGET (sync.Map by client.BaseURL()) *)
(*   GetPageNetErr        [plan-3] holdings.go doHoldingsCall network or   *)
(*                        captive-portal error -> offline gate hold        *)
(*   ThrottleSleepWake    internal/history/holdings.go:222-226             *)
(*                        internal/history/pacer.go:88-94                  *)
(*   WorkerPropagateErr   internal/history/holdings.go:149-152             *)
(*   CancelActiveWorker   internal/history/holdings.go:207,211,222         *)
(*                        internal/history/pacer.go:104-105                *)
(*   CallerFinish         internal/history/holdings.go:125-128,156-157     *)
(*   ExternalCancel       caller ctx cancel                                *)
(***************************************************************************)
EXTENDS Integers, FiniteSets, TLC

CONSTANTS
    Workers,          \* worker goroutines (holdingsWorkers = 4 in Go)
    NumFilters,       \* len(filters) > 1 (forEachFilter parallel path)
    PagesPerFilter,   \* paginated pages per filter chunk on the legacy GET (holdings.go:161)
    RetryAfterShort,  \* short 429/503 Retry-After duration in ticks
    RetryAfterLong,   \* long 429/503 Retry-After duration in ticks
    Max429,           \* budget of server 429/503 responses
    ThrottleBudget,   \* per-getPage 429 waits before !fits (throttleWaitBudget)
    MaxTime,          \* safety cap on discrete clock now
    AllowChunkErr,    \* TRUE: a request may fail with non-429 error (403/500/bad envelope)
    AllowCancel,      \* TRUE: external ctx may cancel mid-Check
    LegacyServer,     \* [plan-3] TRUE: the data host answers the batch POST with 404
    MaxNetErr,        \* [plan-3] budget of transient network/offline errors
    OfflineBackoff,   \* [plan-3] ticks of offline wait held on the pauseGate
    Break             \* "none" = real code; see ASSUME for vacuity breaks

Filters == 1..NumFilters

ASSUME NumFilters \in Nat \ {0}
ASSUME PagesPerFilter \in Nat \ {0}
ASSUME RetryAfterShort \in Nat \ {0}
ASSUME RetryAfterLong \in Nat \ {0}
ASSUME RetryAfterShort <= RetryAfterLong
ASSUME Max429 \in Nat
ASSUME ThrottleBudget \in Nat \ {0}
ASSUME MaxTime \in Nat \ {0}
ASSUME AllowChunkErr \in BOOLEAN
ASSUME AllowCancel \in BOOLEAN
ASSUME LegacyServer \in BOOLEAN
ASSUME MaxNetErr \in Nat
ASSUME OfflineBackoff \in Nat \ {0}
ASSUME Break \in {
    "none",
    "noGateHold",
    "noGateWaitLoop",
    "passedClearsAll",
    "noCancelOnErr",
    "returnPartialHeldOnErr",
    "overwriteCause",
    "noWaitGroupWait",
    "noCloseJobs",
    "noCancelInFlight",
    "ignoreWaitCancelErr",
    "noGateHoldOnNetErr",
    "fallbackOnNon404"
}

WorkerPCs == {"idle", "gateCheck", "gateSleep", "inFlight", "throttleSleep", "cancelling", "done"}
ErrKinds == {"none", "external", "err_chunk", "err_budget", "err_canceled"}
Modes == {"post", "get"}

VARIABLES
    now,                 \* discrete clock (time.Now())
    gateUntil,           \* pauseGate.until (0 = cleared)
    trueGateUntil,       \* ghost: active server 429/503 or offline hold high-water mark
    workCtxCancelled,    \* workCtx.Err() != nil
    cancelCause,         \* context.Cause(workCtx)
    extCancelled,        \* external ctx cancelled
    rem429,              \* remaining server 429/503 responses
    nextFilter,          \* FIFO head of closed buffered jobs channel (1..NumFilters+1)
    pagesDone,           \* [Filters -> 0..PagesPerFilter] pages added to held under mu
    wPC,                 \* [Workers -> WorkerPCs]
    wFilter,             \* [Workers -> 0..NumFilters]
    wPage,               \* [Workers -> 0..PagesPerFilter]
    wWakeAt,             \* [Workers -> Nat] sleep wake tick
    wWaited,             \* [Workers -> Nat] local waited timestamp in pauseGate.wait
    wHoldUntil,          \* [Workers -> Nat] local resumeAt for pauseGate.passed
    wThrottle,           \* [Workers -> 0..ThrottleBudget] per-getPage throttle count
    wErr,                \* [Workers -> ErrKinds] error returned by fn(workCtx, f)
    callerPC,            \* "running" | "done"
    returnedErr,         \* ErrKinds returned by Check
    returnedHeldPartial, \* ghost latch: Check returned partial HeldSet or incomplete on nil err
    badReqWhileGated,    \* ghost latch: request admitted while now < trueGateUntil
    anyRealErr,          \* ghost: at least one worker hit err_chunk or err_budget
    remNet,              \* [plan-3] remaining transient network errors
    fallback,            \* [plan-3] fallbackLegacyGET set for this checker's base URL
    wMode,               \* [plan-3] [Workers -> Modes] batch POST or legacy GET for the current chunk
    badFallback          \* [plan-3] ghost latch: switched to legacy GET on a response other than data-host 404

clockVars == <<now, gateUntil, trueGateUntil>>
envVars == <<workCtxCancelled, cancelCause, extCancelled, rem429, nextFilter, pagesDone>>
workerVars == <<wPC, wFilter, wPage, wWakeAt, wWaited, wHoldUntil, wThrottle, wErr>>
callerVars == <<callerPC, returnedErr, returnedHeldPartial, badReqWhileGated, anyRealErr>>
planVars == <<remNet, fallback, wMode, badFallback>>
vars == <<clockVars, envVars, workerVars, callerVars, planVars>>

Perms == Permutations(Workers)

Max(a, b) == IF a >= b THEN a ELSE b

AllWorkersDone == \A w \in Workers : wPC[w] = "done"
AllDone == callerPC = "done" /\ AllWorkersDone

WorkerUrgent(w) ==
    \/ (wPC[w] = "idle" /\ (nextFilter <= NumFilters \/ Break # "noCloseJobs"))
    \/ wPC[w] \in {"gateCheck", "cancelling"}
    \/ (wPC[w] \in {"gateSleep", "throttleSleep"} /\ now >= wWakeAt[w])
    \/ (workCtxCancelled /\ wPC[w] \in {"gateSleep", "throttleSleep"})
    \/ (workCtxCancelled /\ Break # "noCancelInFlight" /\ wPC[w] = "inFlight")

AnyUrgent ==
    \/ (\E w \in Workers : WorkerUrgent(w))
    \/ (callerPC = "running" /\ AllWorkersDone)

AnyFutureSleeper ==
    \E w \in Workers : wPC[w] \in {"gateSleep", "throttleSleep"} /\ now < wWakeAt[w]

ClearWorkerLocals(w, nextPC, errVal) ==
    /\ wPC' = [wPC EXCEPT ![w] = nextPC]
    /\ wFilter' = [wFilter EXCEPT ![w] = 0]
    /\ wPage' = [wPage EXCEPT ![w] = 0]
    /\ wWakeAt' = [wWakeAt EXCEPT ![w] = 0]
    /\ wWaited' = [wWaited EXCEPT ![w] = 0]
    /\ wHoldUntil' = [wHoldUntil EXCEPT ![w] = 0]
    /\ wThrottle' = [wThrottle EXCEPT ![w] = 0]
    /\ wErr' = [wErr EXCEPT ![w] = errVal]

TypeOK ==
    /\ now \in 0..MaxTime
    /\ gateUntil \in Nat
    /\ trueGateUntil \in Nat
    /\ workCtxCancelled \in BOOLEAN
    /\ cancelCause \in ErrKinds
    /\ extCancelled \in BOOLEAN
    /\ rem429 \in 0..Max429
    /\ nextFilter \in 1..(NumFilters + 1)
    /\ pagesDone \in [Filters -> 0..PagesPerFilter]
    /\ wPC \in [Workers -> WorkerPCs]
    /\ wFilter \in [Workers -> 0..NumFilters]
    /\ wPage \in [Workers -> 0..PagesPerFilter]
    /\ wWakeAt \in [Workers -> Nat]
    /\ wWaited \in [Workers -> Nat]
    /\ wHoldUntil \in [Workers -> Nat]
    /\ wThrottle \in [Workers -> 0..ThrottleBudget]
    /\ wErr \in [Workers -> ErrKinds]
    /\ callerPC \in {"running", "done"}
    /\ returnedErr \in ErrKinds
    /\ returnedHeldPartial \in BOOLEAN
    /\ badReqWhileGated \in BOOLEAN
    /\ anyRealErr \in BOOLEAN
    /\ remNet \in 0..MaxNetErr
    /\ fallback \in BOOLEAN
    /\ wMode \in [Workers -> Modes]
    /\ badFallback \in BOOLEAN

-----------------------------------------------------------------------------
(* Safety invariants *)

\* No worker is admitted past gate.wait (holdings.go:207) to send a request
\* while an active server 429/503 Retry-After hold or [plan-3] offline hold is
\* in effect, even under overlapping short and long holds.
NoHoldingsRequestWhileGated == ~badReqWhileGated

\* Check never returns a partial HeldSet on error, and never returns nil error
\* while any filter page is missing from HeldSet.
HeldSetIntegrity == ~returnedHeldPartial

\* Without external cancel, a chunk or budget error is preserved by
\* context.WithCancelCause (never masked as nil or context.Canceled).
ErrorCausePreserved ==
    (callerPC = "done" /\ anyRealErr /\ ~extCancelled) =>
        returnedErr \in {"err_chunk", "err_budget"}

\* When Check returns, every worker goroutine has exited (wg.Wait completed).
NoWorkerLeaks ==
    (callerPC = "done") => AllWorkersDone

\* [plan-3] The checker falls back to the legacy GET only after a data-host
\* 404 on the batch POST: never on 400, 401, 403, 405, 429, 5xx, a network
\* error, or an auth-host 404.
NoFallbackOnNon404 == ~badFallback

-----------------------------------------------------------------------------
(* Initial state *)

Init ==
    /\ now = 0
    /\ gateUntil = 0
    /\ trueGateUntil = 0
    /\ workCtxCancelled = FALSE
    /\ cancelCause = "none"
    /\ extCancelled = FALSE
    /\ rem429 = Max429
    /\ nextFilter = 1
    /\ pagesDone = [f \in Filters |-> 0]
    /\ wPC = [w \in Workers |-> "idle"]
    /\ wFilter = [w \in Workers |-> 0]
    /\ wPage = [w \in Workers |-> 0]
    /\ wWakeAt = [w \in Workers |-> 0]
    /\ wWaited = [w \in Workers |-> 0]
    /\ wHoldUntil = [w \in Workers |-> 0]
    /\ wThrottle = [w \in Workers |-> 0]
    /\ wErr = [w \in Workers |-> "none"]
    /\ callerPC = "running"
    /\ returnedErr = "none"
    /\ returnedHeldPartial = FALSE
    /\ badReqWhileGated = FALSE
    /\ anyRealErr = FALSE
    /\ remNet = MaxNetErr
    /\ fallback = FALSE
    /\ wMode = [w \in Workers |-> "post"]
    /\ badFallback = FALSE

-----------------------------------------------------------------------------
(* Worker transitions: holdings.go:143-227, pacer.go:62-109 *)

WorkerTakeFilterW(w) ==
    /\ callerPC = "running"
    /\ wPC[w] = "idle"
    /\ nextFilter <= NumFilters
    /\ LET f == nextFilter IN
       /\ nextFilter' = nextFilter + 1
       /\ IF workCtxCancelled
          THEN /\ ClearWorkerLocals(w, "done", "none")
               /\ UNCHANGED wMode
          ELSE /\ wPC' = [wPC EXCEPT ![w] = "gateCheck"]
               /\ wFilter' = [wFilter EXCEPT ![w] = f]
               /\ wPage' = [wPage EXCEPT ![w] = 1]
               /\ wWakeAt' = [wWakeAt EXCEPT ![w] = 0]
               /\ wWaited' = [wWaited EXCEPT ![w] = 0]
               /\ wHoldUntil' = [wHoldUntil EXCEPT ![w] = 0]
               /\ wThrottle' = [wThrottle EXCEPT ![w] = 0]
               /\ wErr' = [wErr EXCEPT ![w] = "none"]
               /\ wMode' = [wMode EXCEPT ![w] = IF fallback THEN "get" ELSE "post"]
       /\ UNCHANGED <<clockVars, workCtxCancelled, cancelCause, extCancelled, rem429, pagesDone, callerVars,
                      remNet, fallback, badFallback>>

WorkerExitW(w) ==
    /\ callerPC = "running"
    /\ wPC[w] = "idle"
    /\ nextFilter > NumFilters
    /\ Break # "noCloseJobs"
    /\ wPC' = [wPC EXCEPT ![w] = "done"]
    /\ UNCHANGED <<clockVars, envVars, wFilter, wPage, wWakeAt, wWaited, wHoldUntil, wThrottle, wErr, callerVars, planVars>>

GateCheckW(w) ==
    /\ wPC[w] = "gateCheck"
    /\ IF gateUntil > now /\ gateUntil > wWaited[w]
       THEN /\ wPC' = [wPC EXCEPT ![w] = "gateSleep"]
            /\ wWakeAt' = [wWakeAt EXCEPT ![w] = gateUntil]
            /\ UNCHANGED <<clockVars, envVars, wFilter, wPage, wWaited, wHoldUntil, wThrottle, wErr, callerVars, planVars>>
       ELSE IF workCtxCancelled
            THEN /\ ClearWorkerLocals(w, "cancelling", "err_canceled")
                 /\ UNCHANGED <<clockVars, envVars, callerVars, planVars>>
            ELSE /\ wPC' = [wPC EXCEPT ![w] = "inFlight"]
                 /\ wWaited' = [wWaited EXCEPT ![w] = 0]
                 /\ badReqWhileGated' = (badReqWhileGated \/ (now < trueGateUntil))
                 /\ UNCHANGED <<clockVars, envVars, wFilter, wPage, wWakeAt, wHoldUntil, wThrottle, wErr,
                                callerPC, returnedErr, returnedHeldPartial, anyRealErr, planVars>>

GateSleepWakeW(w) ==
    /\ wPC[w] = "gateSleep"
    /\ now >= wWakeAt[w]
    /\ IF workCtxCancelled
       THEN /\ ClearWorkerLocals(w, "cancelling", "err_canceled")
            /\ UNCHANGED <<clockVars, envVars, callerVars, planVars>>
       ELSE IF Break = "noGateWaitLoop"
            THEN /\ wPC' = [wPC EXCEPT ![w] = "inFlight"]
                 /\ wWakeAt' = [wWakeAt EXCEPT ![w] = 0]
                 /\ wWaited' = [wWaited EXCEPT ![w] = 0]
                 /\ badReqWhileGated' = (badReqWhileGated \/ (now < trueGateUntil))
                 /\ UNCHANGED <<clockVars, envVars, wFilter, wPage, wHoldUntil, wThrottle, wErr,
                                callerPC, returnedErr, returnedHeldPartial, anyRealErr, planVars>>
            ELSE /\ wWaited' = [wWaited EXCEPT ![w] = wWakeAt[w]]
                 /\ wWakeAt' = [wWakeAt EXCEPT ![w] = 0]
                 /\ wPC' = [wPC EXCEPT ![w] = "gateCheck"]
                 /\ UNCHANGED <<clockVars, envVars, wFilter, wPage, wHoldUntil, wThrottle, wErr, callerVars, planVars>>

\* A 200 response. [plan-3] On the batch POST it answers the whole chunk at
\* once (unless this server is a legacy one, which answers 404 instead); on
\* the legacy GET it answers one page.
GetPage200W(w) ==
    /\ wPC[w] = "inFlight"
    /\ ~workCtxCancelled
    /\ (wMode[w] = "get" \/ ~LegacyServer)
    /\ LET f == wFilter[w]
           p == IF wMode[w] = "post" THEN PagesPerFilter ELSE wPage[w]
       IN
       /\ pagesDone' = [pagesDone EXCEPT ![f] = p]
       /\ IF p < PagesPerFilter
          THEN /\ wPage' = [wPage EXCEPT ![w] = p + 1]
               /\ wThrottle' = [wThrottle EXCEPT ![w] = 0]
               /\ wWaited' = [wWaited EXCEPT ![w] = 0]
               /\ wPC' = [wPC EXCEPT ![w] = "gateCheck"]
               /\ UNCHANGED <<wFilter, wWakeAt, wHoldUntil, wErr>>
          ELSE ClearWorkerLocals(w, "idle", "none")
       /\ UNCHANGED <<clockVars, workCtxCancelled, cancelCause, extCancelled, rem429, nextFilter, callerVars, planVars>>

\* [plan-3] A data-host 404 on the batch POST: record fallbackLegacyGET for
\* this base URL and re-run the chunk through the legacy GET, page by page,
\* inside the same worker.
PostResp404W(w) ==
    /\ wPC[w] = "inFlight"
    /\ ~workCtxCancelled
    /\ wMode[w] = "post"
    /\ LegacyServer
    /\ fallback' = TRUE
    /\ wMode' = [wMode EXCEPT ![w] = "get"]
    /\ wPage' = [wPage EXCEPT ![w] = 1]
    /\ wThrottle' = [wThrottle EXCEPT ![w] = 0]
    /\ wWaited' = [wWaited EXCEPT ![w] = 0]
    /\ wPC' = [wPC EXCEPT ![w] = "gateCheck"]
    /\ UNCHANGED <<clockVars, envVars, wFilter, wWakeAt, wHoldUntil, wErr, callerVars, remNet, badFallback>>

GetPage429W(w) ==
    /\ wPC[w] = "inFlight"
    /\ ~workCtxCancelled
    /\ rem429 > 0
    /\ rem429' = rem429 - 1
    /\ IF wThrottle[w] >= ThrottleBudget
       THEN /\ ClearWorkerLocals(w, "cancelling", "err_budget")
            /\ anyRealErr' = TRUE
            /\ UNCHANGED <<clockVars, workCtxCancelled, cancelCause, extCancelled, nextFilter, pagesDone,
                           callerPC, returnedErr, returnedHeldPartial, badReqWhileGated, planVars>>
       ELSE \E wait \in {RetryAfterShort, RetryAfterLong} :
            LET resumeAt == now + wait IN
            /\ wThrottle' = [wThrottle EXCEPT ![w] = @ + 1]
            /\ trueGateUntil' = Max(trueGateUntil, resumeAt)
            /\ gateUntil' = IF Break = "noGateHold" THEN gateUntil ELSE Max(gateUntil, resumeAt)
            /\ wHoldUntil' = [wHoldUntil EXCEPT ![w] = resumeAt]
            /\ wWakeAt' = [wWakeAt EXCEPT ![w] = resumeAt]
            /\ wPC' = [wPC EXCEPT ![w] = "throttleSleep"]
            /\ UNCHANGED <<now, workCtxCancelled, cancelCause, extCancelled, nextFilter, pagesDone,
                           wFilter, wPage, wWaited, wErr, callerVars, planVars>>

\* [plan-3] A network error, 302/511, a web page with a 2xx or a 4xx other than
\* 408, 413 and 429 (captive portal; a background run stops the project on a
\* 4xx page instead), or
\* 408/502/504: close idle connections and hold the shared gate for an
\* offline backoff, spending no throttle budget, then retry from gate.wait.
GetPageNetErrW(w) ==
    /\ wPC[w] = "inFlight"
    /\ ~workCtxCancelled
    /\ remNet > 0
    /\ remNet' = remNet - 1
    /\ LET resumeAt == now + OfflineBackoff IN
       /\ trueGateUntil' = Max(trueGateUntil, resumeAt)
       /\ gateUntil' = IF Break = "noGateHoldOnNetErr" THEN gateUntil ELSE Max(gateUntil, resumeAt)
       /\ wHoldUntil' = [wHoldUntil EXCEPT ![w] = resumeAt]
       /\ wWakeAt' = [wWakeAt EXCEPT ![w] = resumeAt]
       /\ wPC' = [wPC EXCEPT ![w] = "throttleSleep"]
    /\ UNCHANGED <<now, envVars, wFilter, wPage, wWaited, wThrottle, wErr, callerVars, fallback, wMode, badFallback>>

GetPageChunkErrW(w) ==
    /\ wPC[w] = "inFlight"
    /\ ~workCtxCancelled
    /\ AllowChunkErr
    /\ IF wMode[w] = "post" /\ Break = "fallbackOnNon404"
       THEN /\ fallback' = TRUE
            /\ wMode' = [wMode EXCEPT ![w] = "get"]
            /\ badFallback' = TRUE
            /\ wPage' = [wPage EXCEPT ![w] = 1]
            /\ wThrottle' = [wThrottle EXCEPT ![w] = 0]
            /\ wWaited' = [wWaited EXCEPT ![w] = 0]
            /\ wPC' = [wPC EXCEPT ![w] = "gateCheck"]
            /\ UNCHANGED <<clockVars, envVars, wFilter, wWakeAt, wHoldUntil, wErr, callerVars, remNet>>
       ELSE /\ ClearWorkerLocals(w, "cancelling", "err_chunk")
            /\ anyRealErr' = TRUE
            /\ UNCHANGED <<clockVars, envVars, callerPC, returnedErr, returnedHeldPartial, badReqWhileGated, planVars>>

ThrottleSleepWakeW(w) ==
    /\ wPC[w] = "throttleSleep"
    /\ now >= wWakeAt[w]
    /\ IF workCtxCancelled
       THEN /\ ClearWorkerLocals(w, "cancelling", "err_canceled")
            /\ UNCHANGED <<clockVars, envVars, callerVars, planVars>>
       ELSE /\ gateUntil' =
                 IF Break = "passedClearsAll"
                 THEN 0
                 ELSE IF gateUntil = wHoldUntil[w] THEN 0 ELSE gateUntil
            /\ wHoldUntil' = [wHoldUntil EXCEPT ![w] = 0]
            /\ wWakeAt' = [wWakeAt EXCEPT ![w] = 0]
            /\ wWaited' = [wWaited EXCEPT ![w] = 0]
            /\ wPC' = [wPC EXCEPT ![w] = "gateCheck"]
            /\ UNCHANGED <<now, trueGateUntil, envVars, wFilter, wPage, wThrottle, wErr, callerVars, planVars>>

WorkerPropagateErrW(w) ==
    /\ wPC[w] = "cancelling"
    /\ LET err == wErr[w] IN
       /\ IF Break = "noCancelOnErr"
          THEN UNCHANGED <<workCtxCancelled, cancelCause>>
          ELSE /\ workCtxCancelled' = TRUE
               /\ cancelCause' =
                    IF Break = "overwriteCause" THEN err
                    ELSE IF cancelCause = "none" THEN err
                    ELSE cancelCause
       /\ ClearWorkerLocals(w, "done", "none")
       /\ UNCHANGED <<clockVars, extCancelled, rem429, nextFilter, pagesDone, callerVars, planVars>>

CancelActiveWorkerW(w) ==
    /\ workCtxCancelled
    /\ (wPC[w] \in {"gateSleep", "throttleSleep"} \/ (wPC[w] = "inFlight" /\ Break # "noCancelInFlight"))
    /\ IF Break = "ignoreWaitCancelErr" /\ wPC[w] = "gateSleep"
       THEN /\ wPC' = [wPC EXCEPT ![w] = "gateCheck"]
            /\ wWakeAt' = [wWakeAt EXCEPT ![w] = 0]
            /\ wWaited' = [wWaited EXCEPT ![w] = 0]
            /\ UNCHANGED <<clockVars, envVars, wFilter, wPage, wHoldUntil, wThrottle, wErr, callerVars, planVars>>
       ELSE /\ ClearWorkerLocals(w, "cancelling", "err_canceled")
            /\ UNCHANGED <<clockVars, envVars, callerVars, planVars>>

-----------------------------------------------------------------------------
(* Caller completion, external cancel, clock tick, termination *)

CallerFinish ==
    /\ callerPC = "running"
    /\ (AllWorkersDone \/ (Break = "noWaitGroupWait" /\ workCtxCancelled))
    /\ LET finalErr == cancelCause
           hasPartial == \E f \in Filters : pagesDone[f] > 0
           allComplete == \A f \in Filters : pagesDone[f] = PagesPerFilter
       IN
       /\ callerPC' = "done"
       /\ returnedErr' = finalErr
       /\ returnedHeldPartial' =
            IF finalErr # "none"
            THEN (Break = "returnPartialHeldOnErr" /\ hasPartial)
            ELSE ~allComplete
       /\ UNCHANGED <<clockVars, envVars, workerVars, badReqWhileGated, anyRealErr, planVars>>

ExternalCancel ==
    /\ AllowCancel
    /\ ~extCancelled
    /\ callerPC = "running"
    /\ extCancelled' = TRUE
    /\ workCtxCancelled' = TRUE
    /\ cancelCause' = IF cancelCause = "none" THEN "external" ELSE cancelCause
    /\ UNCHANGED <<clockVars, rem429, nextFilter, pagesDone, workerVars, callerVars, planVars>>

Tick ==
    /\ callerPC = "running"
    /\ now < MaxTime
    /\ ~AnyUrgent
    /\ AnyFutureSleeper
    /\ now' = now + 1
    /\ UNCHANGED <<gateUntil, trueGateUntil, envVars, workerVars, callerVars, planVars>>

Terminated ==
    /\ AllDone
    /\ UNCHANGED vars

-----------------------------------------------------------------------------
(* Named top-level actions for TLC and statechart traces *)

WorkerTakeFilter == \E w \in Workers : WorkerTakeFilterW(w)
WorkerExit == \E w \in Workers : WorkerExitW(w)
GateCheck == \E w \in Workers : GateCheckW(w)
GateSleepWake == \E w \in Workers : GateSleepWakeW(w)
GetPage200 == \E w \in Workers : GetPage200W(w)
PostResp404 == \E w \in Workers : PostResp404W(w)
GetPage429 == \E w \in Workers : GetPage429W(w)
GetPageNetErr == \E w \in Workers : GetPageNetErrW(w)
GetPageChunkErr == \E w \in Workers : GetPageChunkErrW(w)
ThrottleSleepWake == \E w \in Workers : ThrottleSleepWakeW(w)
WorkerPropagateErr == \E w \in Workers : WorkerPropagateErrW(w)
CancelActiveWorker == \E w \in Workers : CancelActiveWorkerW(w)

Next ==
    \/ WorkerTakeFilter
    \/ WorkerExit
    \/ GateCheck
    \/ GateSleepWake
    \/ GetPage200
    \/ PostResp404
    \/ GetPage429
    \/ GetPageNetErr
    \/ GetPageChunkErr
    \/ ThrottleSleepWake
    \/ WorkerPropagateErr
    \/ CancelActiveWorker
    \/ CallerFinish
    \/ ExternalCancel
    \/ Tick
    \/ Terminated

-----------------------------------------------------------------------------
(* Specifications and liveness *)

Spec == Init /\ [][Next]_vars

WorkerProgress(w) ==
    \/ WorkerTakeFilterW(w)
    \/ WorkerExitW(w)
    \/ GateCheckW(w)
    \/ GateSleepWakeW(w)
    \/ GetPage200W(w)
    \/ PostResp404W(w)
    \/ ThrottleSleepWakeW(w)
    \/ WorkerPropagateErrW(w)
    \/ CancelActiveWorkerW(w)

LiveSpec ==
    /\ Spec
    /\ \A w \in Workers : WF_vars(WorkerProgress(w))
    /\ WF_vars(CallerFinish)
    /\ WF_vars(Tick)

\* forEachFilter terminates cleanly on completion, first error, or external cancel
\* without leaking workers or hanging on pauseGate waits.
HoldingsCancelDrainsCleanly == <>(AllDone)

=============================================================================
