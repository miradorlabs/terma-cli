------------------------- MODULE HistoryDiscoveryScan -------------------------
(***************************************************************************)
(* Bounded parallel discovery worker pool, ordered merge window (16 in     *)
(* Go: discoverWindow = 2 * discoverWorkers), skipped-family companion     *)
(* dropping, and stop()/context-cancellation drain.                        *)
(*                                                                         *)
(* Sync commit: e986edf814631375a3f85e4aa80a4755e4ca0faa (PR #260); the    *)
(* scan_cache hit path ([plan-3], "cache_hit") follows the plan-3 design: *)
(* a cache lookup runs only after the pre-scan skip checks.               *)
(*                                                                         *)
(* Code map:                                                               *)
(*   FeederAcquireSlot    internal/history/discover_scan.go:86-95          *)
(*   FeederTakeCancel     internal/history/discover_scan.go:89-93          *)
(*   FeederBackfillStep   internal/history/discover_scan.go:90-92          *)
(*   FeederFinish         internal/history/discover_scan.go:85-96          *)
(*   WorkerTakeJob        internal/history/discover_scan.go:100-105        *)
(*   WorkerFinishScan     internal/history/discover_scan.go:105,112-151    *)
(*                        [plan-3] scan_cache.go lookup after the skips    *)
(*   WorkerExit           internal/history/discover_scan.go:100-107        *)
(*   ConsumerGetResult    internal/history/discover_scan.go:40-44          *)
(*                        internal/history/uploader.go:333-359             *)
(*   ConsumerReleaseSlot  internal/history/discover_scan.go:45-49          *)
(*   ConsumerStartEarlyStop internal/history/discover_scan.go:52-57        *)
(*                        internal/history/uploader.go:332,334-336,349-351 *)
(*   ConsumerFinishStop   internal/history/discover_scan.go:55             *)
(*   ExternalCtxCancel    caller ctx cancel (discover_scan_test.go:79)     *)
(***************************************************************************)
EXTENDS Integers, FiniteSets, TLC

CONSTANTS
    Workers,          \* discovery worker goroutines (8 in discoverWorkers)
    Window,           \* s.slots buffer size (16 in discoverWindow = 2 * discoverWorkers)
    NumFiles,         \* total files len(files)
    SkipFiles,        \* subset of 0..(NumFiles-1) skipped as active/outside/unreadable
    CacheFiles,       \* [plan-3] subset of 0..(NumFiles-1) whose scan_cache row is still valid
    AllowEarlyStop,   \* TRUE: consumer may call stop() before reading every file
    AllowCtxCancel,   \* TRUE: external ctx may cancel mid-discovery
    DrainAfterCancel, \* TRUE: consumer calls get(i) for all remaining i after cancel
    Break             \* "none" = real code; see ASSUME for bug/vacuity breaks

Files == 0..(NumFiles - 1)

ASSUME Window \in Nat \ {0}
ASSUME NumFiles \in Nat \ {0}
ASSUME SkipFiles \subseteq Files
ASSUME CacheFiles \subseteq Files
ASSUME AllowEarlyStop \in BOOLEAN
ASSUME AllowCtxCancel \in BOOLEAN
ASSUME DrainAfterCancel \in BOOLEAN
ASSUME Break \in {
    "none",
    "unboundedWindow",
    "keepSkippedCompanions",
    "releaseSlotBeforeRecv",
    "workerReturnsOnCancel",
    "noCancelBackfill",
    "cacheHitBeforeSkipCheck"
}

VARIABLES
    workCtxCancelled, \* workCtx.Err() != nil (external cancel or stop())
    extCancelled,     \* external ctx cancelled
    slots,            \* buffered tokens currently in s.slots
    jobsClosed,       \* feeder ran defer close(jobs)
    jobInFlight,      \* file index waiting on unbuffered jobs <- i (-1 if none)
    feederNext,       \* feeder loop variable i
    feederPC,         \* "select" | "sendJob" | "backfill" | "done"
    wPC,              \* [Workers -> {"idle", "scanning", "done"}]
    wFile,            \* [Workers -> Files \cup {-1}]
    resState,         \* [Files -> {"empty", "scanned", "cache_hit", "skipped", "canceled_fast", "canceled_read", "consumed"}]
    resHasCompanions, \* [Files -> BOOLEAN]
    writeCount,       \* [Files -> 0..2] ghost: writes to cap-1 s.results[i]
    nextGet,          \* next file index for ordered merge get(i)
    consumerPC,       \* "merging" | "releaseSlot" | "waitResult" | "stopping" | "done"
    stoppedEarly      \* ghost: TRUE if extCancelled or early stop() ended merge before NumFiles

vars == <<
    workCtxCancelled, extCancelled, slots, jobsClosed, jobInFlight,
    feederNext, feederPC, wPC, wFile, resState, resHasCompanions,
    writeCount, nextGet, consumerPC, stoppedEarly
>>

Perms == Permutations(Workers)

AllDone ==
    /\ consumerPC = "done"
    /\ feederPC = "done"
    /\ \A w \in Workers : wPC[w] = "done"

TypeOK ==
    /\ workCtxCancelled \in BOOLEAN
    /\ extCancelled \in BOOLEAN
    /\ slots \in 0..Window
    /\ jobsClosed \in BOOLEAN
    /\ jobInFlight \in Files \cup {-1}
    /\ feederNext \in 0..NumFiles
    /\ feederPC \in {"select", "sendJob", "backfill", "done"}
    /\ wPC \in [Workers -> {"idle", "scanning", "done"}]
    /\ wFile \in [Workers -> Files \cup {-1}]
    /\ resState \in [Files -> {"empty", "scanned", "cache_hit", "skipped", "canceled_fast", "canceled_read", "consumed"}]
    /\ resHasCompanions \in [Files -> BOOLEAN]
    /\ writeCount \in [Files -> 0..2]
    /\ nextGet \in 0..NumFiles
    /\ consumerPC \in {"merging", "releaseSlot", "waitResult", "stopping", "done"}
    /\ stoppedEarly \in BOOLEAN

-----------------------------------------------------------------------------
(* Safety invariants *)

\* Each buffered-1 s.results[i] channel is written at most once (so sends never block).
WriteOncePerResult == \A i \in Files : writeCount[i] <= 1

\* At most Window payload-bearing or scanned/skipped results sit buffered ahead of merge.
BoundedScanWindow ==
    Cardinality({i \in Files : resState[i] \in {"scanned", "cache_hit", "skipped", "canceled_read"}}) <= Window

\* Buffered scanned/skipped/canceled_read results plus in-flight worker/feeder jobs stay <= Window.
BoundedTotalWork ==
    Cardinality({i \in Files : resState[i] \in {"scanned", "cache_hit", "skipped", "canceled_read"}})
    + Cardinality({w \in Workers : wPC[w] = "scanning"})
    + (IF feederPC = "sendJob" THEN 1 ELSE 0)
    <= Window

\* Pre-scan skips (discover_scan.go:124-135) and fast-fail / backfill cancels
\* (lines 91, 102) never retain companion lists. Reads canceled inside
\* src.ReadHistory after line 136 ("canceled_read") keep companions and are
\* bounded by BoundedScanWindow.
SkippedDropsCompanions ==
    \A i \in Files : (resState[i] \in {"skipped", "canceled_fast"}) => ~resHasCompanions[i]

\* Under normal completion (no cancel/early stop), every file is consumed in order.
OrderedMergeComplete ==
    (consumerPC = "done" /\ ~stoppedEarly) => \A i \in Files : resState[i] = "consumed"

\* When stop() returns, feeder and every worker goroutine have exited (zero leaks).
NoGoroutineLeaks ==
    (consumerPC = "done") => (feederPC = "done" /\ \A w \in Workers : wPC[w] = "done")

\* [plan-3] A file the pre-scan checks skip (active, outside the window and
\* not resumable, or a family read error) is never served from scan_cache and
\* never read: the cache lookup runs strictly after the skip checks.
SkippedNeverScanned ==
    \A i \in SkipFiles : resState[i] \notin {"scanned", "cache_hit", "canceled_read"}

-----------------------------------------------------------------------------
(* Initial state *)

Init ==
    /\ workCtxCancelled = FALSE
    /\ extCancelled = FALSE
    /\ slots = 0
    /\ jobsClosed = FALSE
    /\ jobInFlight = -1
    /\ feederNext = 0
    /\ feederPC = "select"
    /\ wPC = [w \in Workers |-> "idle"]
    /\ wFile = [w \in Workers |-> -1]
    /\ resState = [i \in Files |-> "empty"]
    /\ resHasCompanions = [i \in Files |-> FALSE]
    /\ writeCount = [i \in Files |-> 0]
    /\ nextGet = 0
    /\ consumerPC = "merging"
    /\ stoppedEarly = FALSE

-----------------------------------------------------------------------------
(* Feeder goroutine: discover_scan.go:84-97 *)

FeederAcquireSlot ==
    /\ feederPC = "select"
    /\ feederNext < NumFiles
    /\ (Break = "unboundedWindow" \/ slots < Window)
    /\ slots' = IF Break = "unboundedWindow" THEN slots ELSE slots + 1
    /\ jobInFlight' = feederNext
    /\ feederPC' = "sendJob"
    /\ UNCHANGED <<workCtxCancelled, extCancelled, jobsClosed, feederNext, wPC, wFile, resState, resHasCompanions, writeCount, nextGet, consumerPC, stoppedEarly>>

FeederTakeCancel ==
    /\ feederPC = "select"
    /\ feederNext < NumFiles
    /\ workCtxCancelled
    /\ IF Break = "noCancelBackfill"
       THEN /\ feederPC' = "done"
            /\ jobsClosed' = TRUE
       ELSE /\ feederPC' = "backfill"
            /\ jobsClosed' = jobsClosed
    /\ UNCHANGED <<workCtxCancelled, extCancelled, slots, jobInFlight, feederNext, wPC, wFile, resState, resHasCompanions, writeCount, nextGet, consumerPC, stoppedEarly>>

FeederBackfillStep ==
    /\ feederPC = "backfill"
    /\ IF feederNext < NumFiles
       THEN /\ resState' = [resState EXCEPT ![feederNext] = "canceled_fast"]
            /\ resHasCompanions' = [resHasCompanions EXCEPT ![feederNext] = FALSE]
            /\ writeCount' = [writeCount EXCEPT ![feederNext] = IF @ < 2 THEN @ + 1 ELSE 2]
            /\ feederNext' = feederNext + 1
            /\ UNCHANGED <<feederPC, jobsClosed>>
       ELSE /\ feederPC' = "done"
            /\ jobsClosed' = TRUE
            /\ UNCHANGED <<resState, resHasCompanions, writeCount, feederNext>>
    /\ UNCHANGED <<workCtxCancelled, extCancelled, slots, jobInFlight, wPC, wFile, nextGet, consumerPC, stoppedEarly>>

FeederFinish ==
    /\ feederPC = "select"
    /\ feederNext = NumFiles
    /\ feederPC' = "done"
    /\ jobsClosed' = TRUE
    /\ UNCHANGED <<workCtxCancelled, extCancelled, slots, jobInFlight, feederNext, wPC, wFile, resState, resHasCompanions, writeCount, nextGet, consumerPC, stoppedEarly>>

-----------------------------------------------------------------------------
(* Worker goroutines: discover_scan.go:98-108, 112-151 *)

WorkerTakeJobW(w) ==
    /\ wPC[w] = "idle"
    /\ feederPC = "sendJob"
    /\ jobInFlight # -1
    /\ LET f == jobInFlight IN
       /\ jobInFlight' = -1
       /\ feederNext' = feederNext + 1
       /\ feederPC' = "select"
       /\ IF workCtxCancelled
          THEN /\ resState' = [resState EXCEPT ![f] = "canceled_fast"]
               /\ resHasCompanions' = [resHasCompanions EXCEPT ![f] = FALSE]
               /\ writeCount' = [writeCount EXCEPT ![f] = IF @ < 2 THEN @ + 1 ELSE 2]
               /\ wPC' = [wPC EXCEPT ![w] = IF Break = "workerReturnsOnCancel" THEN "done" ELSE "idle"]
               /\ UNCHANGED wFile
          ELSE /\ wPC' = [wPC EXCEPT ![w] = "scanning"]
               /\ wFile' = [wFile EXCEPT ![w] = f]
               /\ UNCHANGED <<resState, resHasCompanions, writeCount>>
       /\ UNCHANGED <<workCtxCancelled, extCancelled, slots, jobsClosed, nextGet, consumerPC, stoppedEarly>>

WorkerFinishScanW(w) ==
    /\ wPC[w] = "scanning"
    /\ LET f == wFile[w] IN
       /\ wPC' = [wPC EXCEPT ![w] = "idle"]
       /\ wFile' = [wFile EXCEPT ![w] = -1]
       /\ writeCount' = [writeCount EXCEPT ![f] = IF @ < 2 THEN @ + 1 ELSE 2]
       /\ IF f \in CacheFiles /\ Break = "cacheHitBeforeSkipCheck"
          THEN /\ resState' = [resState EXCEPT ![f] = "cache_hit"]
               /\ resHasCompanions' = [resHasCompanions EXCEPT ![f] = TRUE]
          ELSE IF f \in SkipFiles
          THEN /\ resState' = [resState EXCEPT ![f] = "skipped"]
               /\ resHasCompanions' = [resHasCompanions EXCEPT ![f] = (Break = "keepSkippedCompanions")]
          ELSE IF f \in CacheFiles
          THEN /\ resState' = [resState EXCEPT ![f] = "cache_hit"]
               /\ resHasCompanions' = [resHasCompanions EXCEPT ![f] = TRUE]
          ELSE /\ resState' = [resState EXCEPT ![f] = IF workCtxCancelled THEN "canceled_read" ELSE "scanned"]
               /\ resHasCompanions' = [resHasCompanions EXCEPT ![f] = TRUE]
       /\ UNCHANGED <<workCtxCancelled, extCancelled, slots, jobsClosed, jobInFlight, feederNext, feederPC, nextGet, consumerPC, stoppedEarly>>

WorkerExitW(w) ==
    /\ wPC[w] = "idle"
    /\ jobsClosed
    /\ wPC' = [wPC EXCEPT ![w] = "done"]
    /\ UNCHANGED <<workCtxCancelled, extCancelled, slots, jobsClosed, jobInFlight, feederNext, feederPC, wFile, resState, resHasCompanions, writeCount, nextGet, consumerPC, stoppedEarly>>

WorkerTakeJob == \E w \in Workers : WorkerTakeJobW(w)
WorkerFinishScan == \E w \in Workers : WorkerFinishScanW(w)
WorkerExit == \E w \in Workers : WorkerExitW(w)

-----------------------------------------------------------------------------
(* Consumer: fileScans.get / fileScans.stop / uploader.go:331-359 *)

ConsumerGetResult ==
    /\ Break # "releaseSlotBeforeRecv"
    /\ consumerPC = "merging"
    /\ nextGet < NumFiles
    /\ (~extCancelled \/ DrainAfterCancel)
    /\ resState[nextGet] \in {"scanned", "cache_hit", "skipped", "canceled_fast", "canceled_read"}
    /\ resState' = [resState EXCEPT ![nextGet] = "consumed"]
    /\ resHasCompanions' = [resHasCompanions EXCEPT ![nextGet] = FALSE]
    /\ nextGet' = nextGet + 1
    /\ consumerPC' = "releaseSlot"
    /\ UNCHANGED <<workCtxCancelled, extCancelled, slots, jobsClosed, jobInFlight, feederNext, feederPC, wPC, wFile, writeCount, stoppedEarly>>

ConsumerReleaseSlot ==
    /\ Break # "releaseSlotBeforeRecv"
    /\ consumerPC = "releaseSlot"
    /\ slots' = IF slots > 0 THEN slots - 1 ELSE 0
    /\ consumerPC' = IF nextGet = NumFiles THEN "stopping" ELSE "merging"
    /\ workCtxCancelled' = IF nextGet = NumFiles THEN TRUE ELSE workCtxCancelled
    /\ UNCHANGED <<extCancelled, jobsClosed, jobInFlight, feederNext, feederPC, wPC, wFile, resState, resHasCompanions, writeCount, nextGet, stoppedEarly>>

\* Broken ordering (Break = "releaseSlotBeforeRecv"): drains s.slots before <-s.results[i].
ConsumerReleaseSlotEarly ==
    /\ Break = "releaseSlotBeforeRecv"
    /\ consumerPC = "merging"
    /\ nextGet < NumFiles
    /\ (~extCancelled \/ DrainAfterCancel)
    /\ slots' = IF slots > 0 THEN slots - 1 ELSE 0
    /\ consumerPC' = "waitResult"
    /\ UNCHANGED <<workCtxCancelled, extCancelled, jobsClosed, jobInFlight, feederNext, feederPC, wPC, wFile, resState, resHasCompanions, writeCount, nextGet, stoppedEarly>>

ConsumerGetAfterEarlyRelease ==
    /\ Break = "releaseSlotBeforeRecv"
    /\ consumerPC = "waitResult"
    /\ resState[nextGet] \in {"scanned", "cache_hit", "skipped", "canceled_fast", "canceled_read"}
    /\ resState' = [resState EXCEPT ![nextGet] = "consumed"]
    /\ resHasCompanions' = [resHasCompanions EXCEPT ![nextGet] = FALSE]
    /\ nextGet' = nextGet + 1
    /\ consumerPC' = IF nextGet + 1 = NumFiles THEN "stopping" ELSE "merging"
    /\ workCtxCancelled' = IF nextGet + 1 = NumFiles THEN TRUE ELSE workCtxCancelled
    /\ UNCHANGED <<extCancelled, slots, jobsClosed, jobInFlight, feederNext, feederPC, wPC, wFile, writeCount, stoppedEarly>>

ConsumerStartEarlyStop ==
    /\ consumerPC = "merging"
    /\ nextGet < NumFiles
    /\ (AllowEarlyStop \/ (extCancelled /\ ~DrainAfterCancel))
    /\ workCtxCancelled' = TRUE
    /\ stoppedEarly' = TRUE
    /\ consumerPC' = "stopping"
    /\ UNCHANGED <<extCancelled, slots, jobsClosed, jobInFlight, feederNext, feederPC, wPC, wFile, resState, resHasCompanions, writeCount, nextGet>>

ConsumerFinishStop ==
    /\ consumerPC = "stopping"
    /\ feederPC = "done"
    /\ \A w \in Workers : wPC[w] = "done"
    /\ consumerPC' = "done"
    /\ UNCHANGED <<workCtxCancelled, extCancelled, slots, jobsClosed, jobInFlight, feederNext, feederPC, wPC, wFile, resState, resHasCompanions, writeCount, nextGet, stoppedEarly>>

ExternalCtxCancel ==
    /\ AllowCtxCancel
    /\ ~extCancelled
    /\ ~AllDone
    /\ extCancelled' = TRUE
    /\ workCtxCancelled' = TRUE
    /\ stoppedEarly' = TRUE
    /\ UNCHANGED <<slots, jobsClosed, jobInFlight, feederNext, feederPC, wPC, wFile, resState, resHasCompanions, writeCount, nextGet, consumerPC>>

Terminated ==
    /\ AllDone
    /\ UNCHANGED vars

Next ==
    \/ FeederAcquireSlot
    \/ FeederTakeCancel
    \/ FeederBackfillStep
    \/ FeederFinish
    \/ WorkerTakeJob
    \/ WorkerFinishScan
    \/ WorkerExit
    \/ ConsumerGetResult
    \/ ConsumerReleaseSlot
    \/ ConsumerReleaseSlotEarly
    \/ ConsumerGetAfterEarlyRelease
    \/ ConsumerStartEarlyStop
    \/ ConsumerFinishStop
    \/ ExternalCtxCancel
    \/ Terminated

-----------------------------------------------------------------------------
(* Specifications and liveness *)

Spec == Init /\ [][Next]_vars

FeederProgress ==
    FeederAcquireSlot \/ FeederTakeCancel \/ FeederBackfillStep \/ FeederFinish

WorkerProgress(w) ==
    WorkerTakeJobW(w) \/ WorkerFinishScanW(w) \/ WorkerExitW(w)

ConsumerProgress ==
    \/ ConsumerGetResult
    \/ ConsumerReleaseSlot
    \/ ConsumerReleaseSlotEarly
    \/ ConsumerGetAfterEarlyRelease
    \/ (extCancelled /\ ~DrainAfterCancel /\ ConsumerStartEarlyStop)
    \/ ConsumerFinishStop

LiveSpec ==
    /\ Spec
    /\ WF_vars(FeederProgress)
    /\ \A w \in Workers : WF_vars(WorkerProgress(w))
    /\ WF_vars(ConsumerProgress)

\* Discovery always terminates cleanly with consumer, feeder, and all workers done.
EventuallyTerminates == <>(AllDone)

=============================================================================
