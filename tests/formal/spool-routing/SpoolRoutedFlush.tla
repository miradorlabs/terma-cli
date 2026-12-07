------------------------- MODULE SpoolRoutedFlush -------------------------
(*
 * Formal model of terma-cli's hook spool delivery pipeline at sync commit
 * c4832d89fdb67a8bb1509382e79fa69b8a7fc808:
 *   - internal/spool/spool.go        (Append / appendEvents under flush.lock, lane tagging)
 *   - internal/spool/flush.go        (Flush under delivery.lock, budget, readFlushBatch,
 *                                     prune, ackBatch sha256 prefix check, PartialDelivery)
 *   - internal/delivery/delivery.go  (Router.Flush reading account once, recordOutcome, credential)
 *   - internal/delivery/routed.go    (routed, userKey fetched once before sendParcels,
 *                                     bounded concurrent parcel senders, headroom deadline)
 *   - internal/delivery/routed_admit.go (inLane, admit, revalidate, routeCache)
 *   - internal/cli/relay_signin.go   (SignIn.Token verifying account match)
 *)
EXTENDS Integers, Sequences, FiniteSets

CONSTANTS
    InitQueueMode,            \* "multi_parcel" | "multi_batch" | "prune" | "chart"
    AppendSet,                \* Subset of {"a3"} that concurrent hook Append can write
    BatchSize,                \* Max valid events read per flush batch (Go DefaultBatch = 200)
    MaxBytes,                 \* Size threshold for prune() (Go MaxBytes = 16 MiB)
    MaxConcurrency,           \* Max concurrent parcel senders (Go maxParcelConcurrency = 4)
    MaxEnvChanges,            \* Bound on concurrent sign-in/routing/reset perturbations
    AllowSignInSwitch,        \* Allow disk sign-in to switch A -> B mid-flush
    AllowRoutingSwitch,       \* Allow disk routing state to switch A -> B mid-flush
    AllowDeselect,            \* Allow eA2 to be deselected/refused mid-flush
    AllowBlock,               \* Allow eA2 to become blocked/expired mid-flush
    AllowHeadroomExhaust,     \* Allow sendParcels rem <= headroom deferral
    AllowHttpFail,            \* Allow HTTP parcel delivery failure (PartialDelivery)
    AllowExternalReset,       \* Allow external spool truncation/reset during HTTP delivery
    Break                     \* "none" or a vacuity break name from breaks.tsv

Accounts == {"A", "B"}
ActiveEnrs == {"eA1", "eA2"}
AllEnrs == {"eA1", "eA2", "eB1"}
AllEvents == {"a1", "a2", "a3", "b1"}
EnrStates == {"absent", "active", "blocked", "refused"}

EvAccount(e) == IF e = "b1" THEN "B" ELSE "A"
EvEnr(e) == CASE e = "a1" -> "eA1"
              [] e = "a2" -> "eA2"
              [] e = "a3" -> "eA1"
              [] e = "b1" -> "eB1"

InitQueue ==
    CASE InitQueueMode = "multi_parcel" -> <<"a1", "a2", "b1">>
      [] InitQueueMode = "multi_batch"  -> <<"a1", "a2", "a3">>
      [] InitQueueMode = "prune"        -> <<"a1", "a2", "b1", "a3">>
      [] InitQueueMode = "chart"        -> <<"a1", "a2">>
      [] OTHER                          -> <<"a1", "a2">>

Range(s) == {s[i] : i \in 1..Len(s)}
Min(a, b) == IF a <= b THEN a ELSE b

VARIABLES
    spoolFile,         \* Seq(AllEvents): events.jsonl on disk
    deliveryLock,      \* {"none", "flusher", "appender"}: delivery.lock
    flushLock,         \* {"none", "flusher", "appender"}: flush.lock
    authAccount,       \* {"A", "B", "none"}: live signed-in credential on disk
    diskRoute,         \* [account: {"A", "B", "none"}, gen: Nat, enr: [AllEnrs -> EnrStates]]
    fPC,               \* Flusher control state
    fAccount,          \* p.account read once at Router.Flush start (delivery.go:81)
    budget,            \* Flush byte budget (-1 before first readFlushBatch; flush.go:93)
    batchEvents,       \* batchResult.Events read in current batch
    batchConsumed,     \* batchResult.Consumed (line count proxy for byte length)
    batchPrefix,       \* batchResult.Prefix (exact sha256 proxy: consumed prefix slice)
    cachedRoute,       \* routeCache snapshot (routed_admit.go:92-130)
    batchHeld,         \* Events held in current batch (wrong lane, unrouted, blocked, empty key, reheld)
    batchUndelivered,  \* Events deferred / failed in current batch (PartialDelivery.Undelivered)
    failedDests,       \* p.failed[dest] per-enrollment failure set (delivery.go:138)
    parcelEvents,      \* [ActiveEnrs -> Seq(AllEvents)]: parcels grouped by enrollment
    parcelStateGen,    \* pc.state.Generation captured at admit time (for SameGeneration check)
    parcelKeyOwner,    \* Owner of userKey fetched once at routed.go:85-90 ("none"|"A"|"B")
    parcelPC,          \* [ActiveEnrs -> {"none", "pending", "sending", "done"}]
    parcelSendEvents,  \* [ActiveEnrs -> Seq(AllEvents)]: sendRaw approved by revalidate
    parcelReheld,      \* [ActiveEnrs -> Seq(AllEvents)]: reheld events from revalidate
    parcelOutcome,     \* [ActiveEnrs -> {"none", "ok", "err", "deferred", "reheld_only"}]
    staleAckSnap,      \* Snapshot read outside flush.lock (only for Break = "noFlushLockOnAck")
    appPC,             \* Hook appender state: "idle" | "have_lock" | "done"
    appPending,        \* Events in AppendSet not yet appended
    appCurrent,        \* Event currently being appended (or "none")
    appendedIds,       \* Events whose Append completed
    delivered,         \* Ghost: events delivered via HTTP 200 OK
    dropped,           \* Ghost: events intentionally dropped by admit/revalidate (absent/refused)
    pruned,            \* Ghost: events explicitly pruned by prune() when Len(spoolFile) > MaxBytes
    extRemoved,        \* Ghost: events removed by external spool reset (for noPrefixCheck)
    envChanges,        \* Count of environment perturbations taken so far
    badCrossAccount,   \* Ghost: TRUE if any POST admitted with wrong-account token/state or inactive enr
    badStaleSignIn     \* Ghost: TRUE if any POST admitted after disk sign-in switched away from token owner

vars == <<
    spoolFile, deliveryLock, flushLock, authAccount, diskRoute,
    fPC, fAccount, budget, batchEvents, batchConsumed, batchPrefix,
    cachedRoute, batchHeld, batchUndelivered, failedDests,
    parcelEvents, parcelStateGen, parcelKeyOwner, parcelPC,
    parcelSendEvents, parcelReheld, parcelOutcome, staleAckSnap,
    appPC, appPending, appCurrent, appendedIds,
    delivered, dropped, pruned, extRemoved, envChanges,
    badCrossAccount, badStaleSignIn
>>

InitDiskRoute == [
    account |-> "A",
    gen     |-> 1,
    enr     |-> [e \in AllEnrs |-> IF e \in ActiveEnrs THEN "active" ELSE "absent"]
]

EmptyParcels == [e \in ActiveEnrs |-> <<>>]
IdleParcelPC == [e \in ActiveEnrs |-> "none"]
IdleParcelOut == [e \in ActiveEnrs |-> "none"]

TypeOK ==
    /\ spoolFile \in Seq(AllEvents)
    /\ deliveryLock \in {"none", "flusher", "appender"}
    /\ flushLock \in {"none", "flusher", "appender"}
    /\ authAccount \in {"A", "B", "none"}
    /\ diskRoute.account \in {"A", "B", "none"}
    /\ diskRoute.gen \in Nat
    /\ diskRoute.enr \in [AllEnrs -> EnrStates]
    /\ fPC \in {"init", "have_account", "loop_top", "read_batch", "admit_batch",
                "fetch_key", "send_parcels", "collect_outcomes",
                "ack_lock", "ack_write", "done"}
    /\ fAccount \in {"none", "A", "B"}
    /\ budget \in Int
    /\ batchEvents \in Seq(AllEvents)
    /\ batchConsumed \in Nat
    /\ batchPrefix \in Seq(AllEvents)
    /\ batchHeld \in Seq(AllEvents)
    /\ batchUndelivered \in Seq(AllEvents)
    /\ failedDests \subseteq ActiveEnrs
    /\ parcelEvents \in [ActiveEnrs -> Seq(AllEvents)]
    /\ parcelStateGen \in Nat
    /\ parcelKeyOwner \in {"none", "A", "B"}
    /\ parcelPC \in [ActiveEnrs -> {"none", "pending", "sending", "done"}]
    /\ parcelSendEvents \in [ActiveEnrs -> Seq(AllEvents)]
    /\ parcelReheld \in [ActiveEnrs -> Seq(AllEvents)]
    /\ parcelOutcome \in [ActiveEnrs -> {"none", "ok", "err", "deferred", "reheld_only"}]
    /\ staleAckSnap \in Seq(AllEvents)
    /\ appPC \in {"idle", "have_lock", "done"}
    /\ appPending \subseteq AppendSet
    /\ appCurrent \in AppendSet \cup {"none"}
    /\ appendedIds \subseteq AppendSet
    /\ delivered \subseteq AllEvents
    /\ dropped \subseteq AllEvents
    /\ pruned \subseteq AllEvents
    /\ extRemoved \subseteq AllEvents
    /\ envChanges \in 0..MaxEnvChanges
    /\ badCrossAccount \in BOOLEAN
    /\ badStaleSignIn \in BOOLEAN

Init ==
    /\ spoolFile = InitQueue
    /\ deliveryLock = "none"
    /\ flushLock = "none"
    /\ authAccount = "A"
    /\ diskRoute = InitDiskRoute
    /\ fPC = "init"
    /\ fAccount = "none"
    /\ budget = -1
    /\ batchEvents = <<>>
    /\ batchConsumed = 0
    /\ batchPrefix = <<>>
    /\ cachedRoute = InitDiskRoute
    /\ batchHeld = <<>>
    /\ batchUndelivered = <<>>
    /\ failedDests = {}
    /\ parcelEvents = EmptyParcels
    /\ parcelStateGen = 0
    /\ parcelKeyOwner = "none"
    /\ parcelPC = IdleParcelPC
    /\ parcelSendEvents = EmptyParcels
    /\ parcelReheld = EmptyParcels
    /\ parcelOutcome = IdleParcelOut
    /\ staleAckSnap = <<>>
    /\ appPC = IF AppendSet = {} THEN "done" ELSE "idle"
    /\ appPending = AppendSet
    /\ appCurrent = "none"
    /\ appendedIds = {}
    /\ delivered = {}
    /\ dropped = {}
    /\ pruned = {}
    /\ extRemoved = {}
    /\ envChanges = 0
    /\ badCrossAccount = FALSE
    /\ badStaleSignIn = FALSE

\* ---------------------------------------------------------------------------
\* Flusher actions: delivery.go, flush.go, routed.go, routed_admit.go
\* ---------------------------------------------------------------------------

\* Router.Flush reads active sign-in account ONCE at start (delivery.go:79-82).
FlushReadAccount ==
    /\ fPC = "init"
    /\ fAccount' = authAccount
    /\ fPC' = "have_account"
    /\ UNCHANGED <<spoolFile, deliveryLock, flushLock, authAccount, diskRoute,
                   budget, batchEvents, batchConsumed, batchPrefix, cachedRoute,
                   batchHeld, batchUndelivered, failedDests, parcelEvents,
                   parcelStateGen, parcelKeyOwner, parcelPC, parcelSendEvents,
                   parcelReheld, parcelOutcome, staleAckSnap, appPC, appPending,
                   appCurrent, appendedIds, delivered, dropped, pruned, extRemoved,
                   envChanges, badCrossAccount, badStaleSignIn>>

\* Spool.Flush acquires delivery.lock for the whole flush (flush.go:62).
FlushAcquireDeliveryLock ==
    /\ fPC = "have_account"
    /\ deliveryLock = "none"
    /\ deliveryLock' = "flusher"
    /\ fPC' = "loop_top"
    /\ UNCHANGED <<spoolFile, flushLock, authAccount, diskRoute, fAccount,
                   budget, batchEvents, batchConsumed, batchPrefix, cachedRoute,
                   batchHeld, batchUndelivered, failedDests, parcelEvents,
                   parcelStateGen, parcelKeyOwner, parcelPC, parcelSendEvents,
                   parcelReheld, parcelOutcome, staleAckSnap, appPC, appPending,
                   appCurrent, appendedIds, delivered, dropped, pruned, extRemoved,
                   envChanges, badCrossAccount, badStaleSignIn>>

\* readFlushBatch acquires flush.lock (flush.go:157).
ReadBatchAcquireLock ==
    /\ fPC = "loop_top"
    /\ flushLock = "none"
    /\ flushLock' = "flusher"
    /\ fPC' = "read_batch"
    /\ UNCHANGED <<spoolFile, deliveryLock, authAccount, diskRoute, fAccount,
                   budget, batchEvents, batchConsumed, batchPrefix, cachedRoute,
                   batchHeld, batchUndelivered, failedDests, parcelEvents,
                   parcelStateGen, parcelKeyOwner, parcelPC, parcelSendEvents,
                   parcelReheld, parcelOutcome, staleAckSnap, appPC, appPending,
                   appCurrent, appendedIds, delivered, dropped, pruned, extRemoved,
                   envChanges, badCrossAccount, badStaleSignIn>>

\* readFlushBatch runs prune() when budget < 0 (flush.go:163-167, 242-267)
\* and readBatch(BatchSize, max(budget, 0)) (flush.go:168-215), then releases flush.lock.
ReadBatchAndRelease ==
    /\ fPC = "read_batch"
    /\ LET shouldPrune == budget < 0 /\ Len(spoolFile) > MaxBytes
           cut == IF shouldPrune THEN Len(spoolFile) - (MaxBytes \div 2) ELSE 0
           afterPrune == IF shouldPrune THEN SubSeq(spoolFile, cut + 1, Len(spoolFile)) ELSE spoolFile
           prunedNow == IF shouldPrune THEN Range(SubSeq(spoolFile, 1, cut)) ELSE {}
           limit == IF Break = "noBudgetCap" THEN BatchSize
                    ELSE IF budget > 0 THEN Min(BatchSize, budget) ELSE BatchSize
           take == Min(limit, Len(afterPrune))
           evBatch == SubSeq(afterPrune, 1, take)
           newBudget == IF Break = "noBudgetCap" THEN -1
                        ELSE IF budget < 0 THEN Len(afterPrune) ELSE budget
       IN /\ spoolFile' = afterPrune
          /\ pruned' = pruned \cup prunedNow
          /\ batchEvents' = evBatch
          /\ batchConsumed' = take
          /\ batchPrefix' = evBatch
          /\ budget' = newBudget
          /\ flushLock' = "none"
          /\ batchHeld' = <<>>
          /\ batchUndelivered' = <<>>
          /\ parcelEvents' = EmptyParcels
          /\ parcelPC' = IdleParcelPC
          /\ parcelSendEvents' = EmptyParcels
          /\ parcelReheld' = EmptyParcels
          /\ parcelOutcome' = IdleParcelOut
          /\ parcelKeyOwner' = "none"
          /\ fPC' = IF take = 0 THEN "done" ELSE "admit_batch"
          /\ deliveryLock' = IF take = 0 THEN "none" ELSE deliveryLock
    /\ UNCHANGED <<authAccount, diskRoute, fAccount, cachedRoute, failedDests,
                   parcelStateGen, staleAckSnap, appPC, appPending, appCurrent,
                   appendedIds, delivered, dropped, extRemoved, envChanges,
                   badCrossAccount, badStaleSignIn>>

\* Helper: evaluate inLane (routed_admit.go:20-25) and admit (routed_admit.go:42-68)
\* for a single event against route snapshot rt.
EventAdmitAction(ev, rt) ==
    IF Break # "noLaneCheck" /\ EvAccount(ev) # fAccount THEN "hold"
    ELSE IF rt.account # fAccount THEN "hold"
    ELSE IF EvEnr(ev) \notin ActiveEnrs THEN
        \* Under Break = "noLaneCheck", b1 has EvEnr = "eB1"; route into eA1 slot
        \* when diskRoute belongs to A to model a cross-account parcel leak.
        IF Break = "noLaneCheck" /\ rt.enr["eA1"] = "active" THEN "send_eA1" ELSE "drop"
    ELSE CASE rt.enr[EvEnr(ev)] = "active"  -> IF EvEnr(ev) = "eA1" THEN "send_eA1" ELSE "send_eA2"
           [] rt.enr[EvEnr(ev)] = "blocked" -> "hold"
           [] OTHER                         -> "drop"

\* pass.routed initial admit loop (routed.go:33-55, routed_admit.go:20-68, 106-130).
AdmitBatch ==
    /\ fPC = "admit_batch"
    /\ LET rt == diskRoute
           heldSeq == SelectSeq(batchEvents, LAMBDA ev : EventAdmitAction(ev, rt) = "hold")
           dropSeq == SelectSeq(batchEvents, LAMBDA ev : EventAdmitAction(ev, rt) = "drop")
           pA1 == SelectSeq(batchEvents, LAMBDA ev : EventAdmitAction(ev, rt) = "send_eA1")
           pA2 == SelectSeq(batchEvents, LAMBDA ev : EventAdmitAction(ev, rt) = "send_eA2")
       IN /\ cachedRoute' = rt
          /\ batchHeld' = heldSeq
          /\ dropped' = dropped \cup Range(dropSeq)
          /\ parcelEvents' = [e \in ActiveEnrs |-> IF e = "eA1" THEN pA1 ELSE pA2]
          /\ parcelStateGen' = rt.gen
          /\ fPC' = "fetch_key"
    /\ UNCHANGED <<spoolFile, deliveryLock, flushLock, authAccount, diskRoute,
                   fAccount, budget, batchEvents, batchConsumed, batchPrefix,
                   batchUndelivered, failedDests, parcelKeyOwner, parcelPC,
                   parcelSendEvents, parcelReheld, parcelOutcome, staleAckSnap,
                   appPC, appPending, appCurrent, appendedIds, delivered, pruned,
                   extRemoved, envChanges, badCrossAccount, badStaleSignIn>>

\* pass.routed skipSend check (routed.go:76-79) and one-shot userKey fetch
\* (routed.go:85-90 -> delivery.go:159-167 -> relay_signin.go:129-162).
FetchUserKey ==
    /\ fPC = "fetch_key"
    /\ LET activeParcels == {e \in ActiveEnrs : Len(parcelEvents[e]) > 0}
           skippedEnrs == {e \in activeParcels : e \in failedDests}
           eligibleEnrs == activeParcels \ skippedEnrs
           skippedSeq == (IF "eA1" \in skippedEnrs THEN parcelEvents["eA1"] ELSE <<>>)
                         \o (IF "eA2" \in skippedEnrs THEN parcelEvents["eA2"] ELSE <<>>)
           \* SignIn.Token(ctx, p.account) returns token only when authAccount = fAccount
           \* (relay_signin.go:139, 157); Break = "noTokenAccountCheck" skips that check.
           keyOwner == IF eligibleEnrs = {} THEN "none"
                       ELSE IF Break = "noTokenAccountCheck" THEN authAccount
                       ELSE IF authAccount = fAccount THEN fAccount
                       ELSE "none"
           heldForKey == IF keyOwner = "none" /\ eligibleEnrs # {} THEN
                             (IF "eA1" \in eligibleEnrs THEN parcelEvents["eA1"] ELSE <<>>)
                             \o (IF "eA2" \in eligibleEnrs THEN parcelEvents["eA2"] ELSE <<>>)
                         ELSE <<>>
           jobs == IF keyOwner = "none" THEN {} ELSE eligibleEnrs
       IN /\ batchUndelivered' = skippedSeq
          /\ batchHeld' = batchHeld \o heldForKey
          /\ parcelKeyOwner' = keyOwner
          /\ parcelPC' = [e \in ActiveEnrs |-> IF e \in jobs THEN "pending" ELSE "none"]
          /\ fPC' = IF jobs = {} THEN "collect_outcomes" ELSE "send_parcels"
    /\ UNCHANGED <<spoolFile, deliveryLock, flushLock, authAccount, diskRoute,
                   fAccount, budget, batchEvents, batchConsumed, batchPrefix,
                   cachedRoute, failedDests, parcelEvents, parcelStateGen,
                   parcelSendEvents, parcelReheld, parcelOutcome, staleAckSnap,
                   appPC, appPending, appCurrent, appendedIds, delivered, dropped,
                   pruned, extRemoved, envChanges, badCrossAccount, badStaleSignIn>>

\* sendParcels headroom exhaustion path (routed.go:170-175): rem <= headroom
\* defers every job without sending, preserving outer ctx budget for ackBatch.
DeferAllOnHeadroom ==
    /\ AllowHeadroomExhaust
    /\ fPC = "send_parcels"
    /\ \A e \in ActiveEnrs : parcelPC[e] \in {"none", "pending"}
    /\ \E e \in ActiveEnrs : parcelPC[e] = "pending"
    /\ parcelPC' = [e \in ActiveEnrs |-> IF parcelPC[e] = "pending" THEN "done" ELSE "none"]
    /\ parcelSendEvents' = [e \in ActiveEnrs |-> IF parcelPC[e] = "pending" THEN parcelEvents[e] ELSE <<>>]
    /\ parcelOutcome' = [e \in ActiveEnrs |-> IF parcelPC[e] = "pending" THEN "deferred" ELSE "none"]
    /\ UNCHANGED <<spoolFile, deliveryLock, flushLock, authAccount, diskRoute,
                   fPC, fAccount, budget, batchEvents, batchConsumed, batchPrefix,
                   cachedRoute, batchHeld, batchUndelivered, failedDests,
                   parcelEvents, parcelStateGen, parcelKeyOwner, parcelReheld,
                   staleAckSnap, appPC, appPending, appCurrent, appendedIds,
                   delivered, dropped, pruned, extRemoved, envChanges,
                   badCrossAccount, badStaleSignIn>>

InFlightCount == Cardinality({e \in ActiveEnrs : parcelPC[e] = "sending"})

\* sendParcels worker under mu.Lock(): p.revalidate(job.pc, lane) and sender build
\* (routed.go:187-216, routed_admit.go:70-90).
RevalidateParcel(e) ==
    /\ fPC = "send_parcels"
    /\ parcelPC[e] = "pending"
    /\ InFlightCount < MaxConcurrency
    /\ LET evs == parcelEvents[e]
           rt == diskRoute
           \* The worker re-reads SignIn.Account() as the last admission step and
           \* reholds the parcel when the disk sign-in no longer matches p.account
           \* (routed.go:212-215). It also blocks every trace the token account check
           \* blocks, so Break = "noTokenAccountCheck" drops both checks.
           signInMismatch == Break \notin {"noSignInRecheck", "noTokenAccountCheck"} /\ authAccount # fAccount
           fastOK == rt.account = fAccount /\ rt.gen = parcelStateGen /\ rt.enr[e] = "active"
           revalSend == IF Break = "noRevalidate" THEN evs
                        ELSE IF fastOK THEN evs
                        ELSE IF rt.account # fAccount THEN <<>>
                        ELSE IF rt.enr[e] = "active" THEN evs
                        ELSE <<>>
           revalReheld == IF Break = "noRevalidate" \/ fastOK THEN <<>>
                          ELSE IF rt.account # fAccount \/ rt.enr[e] = "blocked" THEN evs
                          ELSE <<>>
           droppedNow == IF Break = "noRevalidate" \/ fastOK THEN {}
                         ELSE IF rt.account = fAccount /\ rt.enr[e] \in {"absent", "refused"} THEN Range(evs)
                         ELSE {}
           \* The recheck runs after revalidate, so it reholds only what revalidate would send.
           sendSeq == IF signInMismatch THEN <<>> ELSE revalSend
           reheldSeq == IF signInMismatch THEN revalReheld \o revalSend ELSE revalReheld
           admitting == Len(sendSeq) > 0
           isCross == admitting /\ (
               (\E ev \in Range(sendSeq) : EvAccount(ev) # parcelKeyOwner)
               \/ rt.account # parcelKeyOwner
               \/ rt.enr[e] # "active"
           )
           isStaleSignIn == admitting /\ (authAccount # parcelKeyOwner)
       IN /\ cachedRoute' = IF Break = "noRevalidate" THEN cachedRoute ELSE rt
          /\ dropped' = dropped \cup droppedNow
          /\ parcelSendEvents' = [parcelSendEvents EXCEPT ![e] = sendSeq]
          /\ parcelReheld' = [parcelReheld EXCEPT ![e] = reheldSeq]
          /\ parcelPC' = [parcelPC EXCEPT ![e] = IF admitting THEN "sending" ELSE "done"]
          /\ parcelOutcome' = [parcelOutcome EXCEPT ![e] = IF admitting THEN "none" ELSE "reheld_only"]
          /\ badCrossAccount' = (badCrossAccount \/ isCross)
          /\ badStaleSignIn' = (badStaleSignIn \/ isStaleSignIn)
    /\ UNCHANGED <<spoolFile, deliveryLock, flushLock, authAccount, diskRoute,
                   fPC, fAccount, budget, batchEvents, batchConsumed, batchPrefix,
                   batchHeld, batchUndelivered, failedDests, parcelEvents,
                   parcelStateGen, parcelKeyOwner, staleAckSnap, appPC, appPending,
                   appCurrent, appendedIds, delivered, pruned, extRemoved, envChanges>>

RevalidateParcelStep == \E e \in ActiveEnrs : RevalidateParcel(e)

\* sender.Send(reqCtx, wireEvents) returns HTTP 200 OK (routed.go:228-237).
ParcelSendOK(e) ==
    /\ fPC = "send_parcels"
    /\ parcelPC[e] = "sending"
    /\ parcelPC' = [parcelPC EXCEPT ![e] = "done"]
    /\ parcelOutcome' = [parcelOutcome EXCEPT ![e] = "ok"]
    /\ delivered' = delivered \cup Range(parcelSendEvents[e])
    /\ UNCHANGED <<spoolFile, deliveryLock, flushLock, authAccount, diskRoute,
                   fPC, fAccount, budget, batchEvents, batchConsumed, batchPrefix,
                   cachedRoute, batchHeld, batchUndelivered, failedDests,
                   parcelEvents, parcelStateGen, parcelKeyOwner, parcelSendEvents,
                   parcelReheld, staleAckSnap, appPC, appPending, appCurrent,
                   appendedIds, dropped, pruned, extRemoved, envChanges,
                   badCrossAccount, badStaleSignIn>>

ParcelSendOKStep == \E e \in ActiveEnrs : ParcelSendOK(e)

\* sender.Send(reqCtx, wireEvents) returns error / sendCtx timeout (routed.go:228-237).
ParcelSendFail(e) ==
    /\ AllowHttpFail
    /\ fPC = "send_parcels"
    /\ parcelPC[e] = "sending"
    /\ parcelPC' = [parcelPC EXCEPT ![e] = "done"]
    /\ parcelOutcome' = [parcelOutcome EXCEPT ![e] = "err"]
    /\ UNCHANGED <<spoolFile, deliveryLock, flushLock, authAccount, diskRoute,
                   fPC, fAccount, budget, batchEvents, batchConsumed, batchPrefix,
                   cachedRoute, batchHeld, batchUndelivered, failedDests,
                   parcelEvents, parcelStateGen, parcelKeyOwner, parcelSendEvents,
                   parcelReheld, staleAckSnap, appPC, appPending, appCurrent,
                   appendedIds, delivered, dropped, pruned, extRemoved, envChanges,
                   badCrossAccount, badStaleSignIn>>

ParcelSendFailStep == \E e \in ActiveEnrs : ParcelSendFail(e)

\* wg.Wait() completes in sendParcels (routed.go:257).
SendParcelsFinish ==
    /\ fPC = "send_parcels"
    /\ \A e \in ActiveEnrs : parcelPC[e] \in {"none", "done"}
    /\ fPC' = "collect_outcomes"
    /\ UNCHANGED <<spoolFile, deliveryLock, flushLock, authAccount, diskRoute,
                   fAccount, budget, batchEvents, batchConsumed, batchPrefix,
                   cachedRoute, batchHeld, batchUndelivered, failedDests,
                   parcelEvents, parcelStateGen, parcelKeyOwner, parcelPC,
                   parcelSendEvents, parcelReheld, parcelOutcome, staleAckSnap,
                   appPC, appPending, appCurrent, appendedIds, delivered, dropped,
                   pruned, extRemoved, envChanges, badCrossAccount, badStaleSignIn>>

\* pass.routed outcome collection, recordOutcome, settle (routed.go:105-121, 133;
\* delivery.go:135-157; flush.go:109-124).
CollectOutcomes ==
    /\ fPC = "collect_outcomes"
    /\ LET reheldAdd ==
               IF Break = "dropReheldOnRevalidate" THEN <<>>
               ELSE parcelReheld["eA1"] \o parcelReheld["eA2"]
           deferredAdd ==
               IF Break = "dropDeferredOnHeadroom" THEN <<>>
               ELSE (IF parcelOutcome["eA1"] = "deferred" THEN parcelSendEvents["eA1"] ELSE <<>>)
                    \o (IF parcelOutcome["eA2"] = "deferred" THEN parcelSendEvents["eA2"] ELSE <<>>)
           failedAdd ==
               (IF parcelOutcome["eA1"] = "err" THEN parcelSendEvents["eA1"] ELSE <<>>)
               \o (IF parcelOutcome["eA2"] = "err" THEN parcelSendEvents["eA2"] ELSE <<>>)
           newFailed == {e \in ActiveEnrs : parcelOutcome[e] = "err"}
       IN /\ batchHeld' = batchHeld \o reheldAdd
          /\ batchUndelivered' = batchUndelivered \o deferredAdd \o failedAdd
          /\ failedDests' = failedDests \cup newFailed
          /\ fPC' = "ack_lock"
    /\ UNCHANGED <<spoolFile, deliveryLock, flushLock, authAccount, diskRoute,
                   fAccount, budget, batchEvents, batchConsumed, batchPrefix,
                   cachedRoute, parcelEvents, parcelStateGen, parcelKeyOwner,
                   parcelPC, parcelSendEvents, parcelReheld, parcelOutcome,
                   staleAckSnap, appPC, appPending, appCurrent, appendedIds,
                   delivered, dropped, pruned, extRemoved, envChanges,
                   badCrossAccount, badStaleSignIn>>

\* ackBatch acquires flush.lock (flush.go:218).
\* Under Break = "noFlushLockOnAck", reads spoolFile WITHOUT holding flush.lock
\* so a concurrent Append can land before the atomic replace.
AckAcquireLock ==
    /\ fPC = "ack_lock"
    /\ IF Break = "noFlushLockOnAck" THEN
           /\ staleAckSnap' = spoolFile
           /\ fPC' = "ack_write"
           /\ UNCHANGED flushLock
       ELSE
           /\ flushLock = "none"
           /\ flushLock' = "flusher"
           /\ staleAckSnap' = <<>>
           /\ fPC' = "ack_write"
    /\ UNCHANGED <<spoolFile, deliveryLock, authAccount, diskRoute, fAccount,
                   budget, batchEvents, batchConsumed, batchPrefix, cachedRoute,
                   batchHeld, batchUndelivered, failedDests, parcelEvents,
                   parcelStateGen, parcelKeyOwner, parcelPC, parcelSendEvents,
                   parcelReheld, parcelOutcome, appPC, appPending, appCurrent,
                   appendedIds, delivered, dropped, pruned, extRemoved, envChanges,
                   badCrossAccount, badStaleSignIn>>

\* ackBatch verifies sha256 prefix (flush.go:227), writes tail \o requeue atomically
\* (flush.go:230-239), releases flush.lock, decrements budget (flush.go:133), and
\* checks loop termination (flush.go:134).
AckWriteAndRelease ==
    /\ fPC = "ack_write"
    /\ LET snap == IF Break = "noFlushLockOnAck" THEN staleAckSnap ELSE spoolFile
           prefixOK == Len(snap) >= batchConsumed /\ SubSeq(snap, 1, batchConsumed) = batchPrefix
           requeue == IF Break = "dropUndeliveredOnPartial" THEN batchHeld
                      ELSE batchHeld \o batchUndelivered
           cutAt == Min(batchConsumed, Len(snap))
           newBudget == IF Break = "noBudgetCap" THEN -1 ELSE budget - batchConsumed
           shouldStop == IF Break = "noBudgetCap" THEN Len(batchEvents) < BatchSize
                         ELSE (Len(batchEvents) < BatchSize \/ newBudget <= 0)
       IN IF Break # "noPrefixCheck" /\ ~prefixOK THEN
              \* Prefix changed during delivery: abort without touching spoolFile (flush.go:228).
              /\ flushLock' = IF Break = "noFlushLockOnAck" THEN flushLock ELSE "none"
              /\ deliveryLock' = "none"
              /\ fPC' = "done"
              /\ UNCHANGED <<spoolFile, budget>>
          ELSE
              /\ spoolFile' = SubSeq(snap, cutAt + 1, Len(snap)) \o requeue
              /\ budget' = newBudget
              /\ flushLock' = IF Break = "noFlushLockOnAck" THEN flushLock ELSE "none"
              /\ fPC' = IF shouldStop THEN "done" ELSE "loop_top"
              /\ deliveryLock' = IF shouldStop THEN "none" ELSE deliveryLock
    /\ UNCHANGED <<authAccount, diskRoute, fAccount, batchEvents, batchConsumed,
                   batchPrefix, cachedRoute, batchHeld, batchUndelivered,
                   failedDests, parcelEvents, parcelStateGen, parcelKeyOwner,
                   parcelPC, parcelSendEvents, parcelReheld, parcelOutcome,
                   staleAckSnap, appPC, appPending, appCurrent, appendedIds,
                   delivered, dropped, pruned, extRemoved, envChanges,
                   badCrossAccount, badStaleSignIn>>

\* ---------------------------------------------------------------------------
\* Concurrent hook Append actions (internal/spool/spool.go:117-177)
\* ---------------------------------------------------------------------------

\* appendEvents acquires flush.lock (spool.go:162).
AppendAcquireLock(ev) ==
    /\ appPC = "idle"
    /\ ev \in appPending
    /\ flushLock = "none"
    /\ flushLock' = "appender"
    /\ appCurrent' = ev
    /\ appPC' = "have_lock"
    /\ UNCHANGED <<spoolFile, deliveryLock, authAccount, diskRoute, fPC,
                   fAccount, budget, batchEvents, batchConsumed, batchPrefix,
                   cachedRoute, batchHeld, batchUndelivered, failedDests,
                   parcelEvents, parcelStateGen, parcelKeyOwner, parcelPC,
                   parcelSendEvents, parcelReheld, parcelOutcome, staleAckSnap,
                   appPending, appendedIds, delivered, dropped, pruned, extRemoved,
                   envChanges, badCrossAccount, badStaleSignIn>>

AppendAcquireLockStep == \E ev \in AppendSet : AppendAcquireLock(ev)

\* appendEvents opens events.jsonl O_APPEND, writes line, releases flush.lock (spool.go:167-176).
\* Under Break = "reverseLockOrder", erroneously requires delivery.lock while holding flush.lock
\* (proving Flush's delivery.lock -> flush.lock lock hierarchy prevents deadlock).
AppendWriteAndRelease ==
    /\ appPC = "have_lock"
    /\ (Break # "reverseLockOrder" \/ deliveryLock = "none")
    /\ spoolFile' = Append(spoolFile, appCurrent)
    /\ appendedIds' = appendedIds \cup {appCurrent}
    /\ appPending' = appPending \ {appCurrent}
    /\ appCurrent' = "none"
    /\ flushLock' = "none"
    /\ appPC' = IF appPending \ {appCurrent} = {} THEN "done" ELSE "idle"
    /\ UNCHANGED <<deliveryLock, authAccount, diskRoute, fPC, fAccount, budget,
                   batchEvents, batchConsumed, batchPrefix, cachedRoute,
                   batchHeld, batchUndelivered, failedDests, parcelEvents,
                   parcelStateGen, parcelKeyOwner, parcelPC, parcelSendEvents,
                   parcelReheld, parcelOutcome, staleAckSnap, delivered, dropped,
                   pruned, extRemoved, envChanges, badCrossAccount, badStaleSignIn>>

\* ---------------------------------------------------------------------------
\* Concurrent environment perturbations: sign-in switch, routing change, reset
\* ---------------------------------------------------------------------------

EnvActive == fPC \notin {"init", "done"} /\ envChanges < MaxEnvChanges

\* Step 1 of account switch (signin.go:168-175): disk sign-in switches A -> B
\* before setup Step 4 has replaced routing.State.
EnvSwitchSignIn ==
    /\ AllowSignInSwitch
    /\ EnvActive
    /\ authAccount = "A"
    /\ authAccount' = "B"
    /\ envChanges' = envChanges + 1
    /\ UNCHANGED <<spoolFile, deliveryLock, flushLock, diskRoute, fPC, fAccount,
                   budget, batchEvents, batchConsumed, batchPrefix, cachedRoute,
                   batchHeld, batchUndelivered, failedDests, parcelEvents,
                   parcelStateGen, parcelKeyOwner, parcelPC, parcelSendEvents,
                   parcelReheld, parcelOutcome, staleAckSnap, appPC, appPending,
                   appCurrent, appendedIds, delivered, dropped, pruned, extRemoved,
                   badCrossAccount, badStaleSignIn>>

\* Step 2 of account switch (setup_commit.go:86): routing.Replace writes Account B's state.
EnvSwitchRoutingState ==
    /\ AllowRoutingSwitch
    /\ EnvActive
    /\ diskRoute.account = "A"
    /\ diskRoute' = [
           account |-> "B",
           gen     |-> diskRoute.gen + 1,
           enr     |-> [e \in AllEnrs |-> IF e = "eB1" THEN "active" ELSE "absent"]
       ]
    /\ envChanges' = envChanges + 1
    /\ UNCHANGED <<spoolFile, deliveryLock, flushLock, authAccount, fPC, fAccount,
                   budget, batchEvents, batchConsumed, batchPrefix, cachedRoute,
                   batchHeld, batchUndelivered, failedDests, parcelEvents,
                   parcelStateGen, parcelKeyOwner, parcelPC, parcelSendEvents,
                   parcelReheld, parcelOutcome, staleAckSnap, appPC, appPending,
                   appCurrent, appendedIds, delivered, dropped, pruned, extRemoved,
                   badCrossAccount, badStaleSignIn>>

\* Mid-flush project deselection or refusal (routing.Update / ApplyOrgAccessLost).
EnvDeselectEA2 ==
    /\ AllowDeselect
    /\ EnvActive
    /\ diskRoute.account = "A"
    /\ diskRoute.enr["eA2"] = "active"
    /\ diskRoute' = [
           account |-> "A",
           gen     |-> diskRoute.gen + 1,
           enr     |-> [diskRoute.enr EXCEPT !["eA2"] = "absent"]
       ]
    /\ envChanges' = envChanges + 1
    /\ UNCHANGED <<spoolFile, deliveryLock, flushLock, authAccount, fPC, fAccount,
                   budget, batchEvents, batchConsumed, batchPrefix, cachedRoute,
                   batchHeld, batchUndelivered, failedDests, parcelEvents,
                   parcelStateGen, parcelKeyOwner, parcelPC, parcelSendEvents,
                   parcelReheld, parcelOutcome, staleAckSnap, appPC, appPending,
                   appCurrent, appendedIds, delivered, dropped, pruned, extRemoved,
                   badCrossAccount, badStaleSignIn>>

\* Mid-flush policy expiry / suspension blocking eA2 (routed_admit.go:54-56).
EnvBlockEA2 ==
    /\ AllowBlock
    /\ EnvActive
    /\ diskRoute.account = "A"
    /\ diskRoute.enr["eA2"] = "active"
    /\ diskRoute' = [
           account |-> "A",
           gen     |-> diskRoute.gen + 1,
           enr     |-> [diskRoute.enr EXCEPT !["eA2"] = "blocked"]
       ]
    /\ envChanges' = envChanges + 1
    /\ UNCHANGED <<spoolFile, deliveryLock, flushLock, authAccount, fPC, fAccount,
                   budget, batchEvents, batchConsumed, batchPrefix, cachedRoute,
                   batchHeld, batchUndelivered, failedDests, parcelEvents,
                   parcelStateGen, parcelKeyOwner, parcelPC, parcelSendEvents,
                   parcelReheld, parcelOutcome, staleAckSnap, appPC, appPending,
                   appCurrent, appendedIds, delivered, dropped, pruned, extRemoved,
                   badCrossAccount, badStaleSignIn>>

\* External spool truncation/reset while flush.lock is free (e.g. teardown clearing
\* events.jsonl while Flush is in HTTP delivery, before a new hook append lands).
EnvExternalResetSpool ==
    /\ AllowExternalReset
    /\ EnvActive
    /\ flushLock = "none"
    /\ Len(spoolFile) > 0
    /\ extRemoved' = extRemoved \cup Range(spoolFile)
    /\ spoolFile' = <<>>
    /\ envChanges' = envChanges + 1
    /\ UNCHANGED <<deliveryLock, flushLock, authAccount, diskRoute, fPC, fAccount,
                   budget, batchEvents, batchConsumed, batchPrefix, cachedRoute,
                   batchHeld, batchUndelivered, failedDests, parcelEvents,
                   parcelStateGen, parcelKeyOwner, parcelPC, parcelSendEvents,
                   parcelReheld, parcelOutcome, staleAckSnap, appPC, appPending,
                   appCurrent, appendedIds, delivered, dropped, pruned,
                   badCrossAccount, badStaleSignIn>>

\* Terminal stuttering step so clean completion does not trip NoDeadlock.
Terminated ==
    /\ fPC = "done"
    /\ appPC = "done"
    /\ UNCHANGED vars

Next ==
    \/ FlushReadAccount
    \/ FlushAcquireDeliveryLock
    \/ ReadBatchAcquireLock
    \/ ReadBatchAndRelease
    \/ AdmitBatch
    \/ FetchUserKey
    \/ DeferAllOnHeadroom
    \/ RevalidateParcelStep
    \/ ParcelSendOKStep
    \/ ParcelSendFailStep
    \/ SendParcelsFinish
    \/ CollectOutcomes
    \/ AckAcquireLock
    \/ AckWriteAndRelease
    \/ AppendAcquireLockStep
    \/ AppendWriteAndRelease
    \/ EnvSwitchSignIn
    \/ EnvSwitchRoutingState
    \/ EnvDeselectEA2
    \/ EnvBlockEA2
    \/ EnvExternalResetSpool
    \/ Terminated

Spec == Init /\ [][Next]_vars

\* Liveness fairness: every enabled flusher and appender step eventually runs.
LiveSpec ==
    /\ Spec
    /\ WF_vars(FlushReadAccount)
    /\ WF_vars(FlushAcquireDeliveryLock)
    /\ WF_vars(ReadBatchAcquireLock)
    /\ WF_vars(ReadBatchAndRelease)
    /\ WF_vars(AdmitBatch)
    /\ WF_vars(FetchUserKey)
    /\ WF_vars(RevalidateParcelStep)
    /\ WF_vars(ParcelSendOKStep)
    /\ WF_vars(SendParcelsFinish)
    /\ WF_vars(CollectOutcomes)
    /\ WF_vars(AckAcquireLock)
    /\ WF_vars(AckWriteAndRelease)
    /\ WF_vars(AppendAcquireLockStep)
    /\ WF_vars(AppendWriteAndRelease)

\* ---------------------------------------------------------------------------
\* Safety invariants and temporal properties
\* ---------------------------------------------------------------------------

Accounted(ev) ==
    ev \in Range(spoolFile) \cup delivered \cup dropped \cup pruned \cup extRemoved

\* Property 1: Hook appends arriving while Flush releases flush.lock during HTTP
\* delivery are never overwritten or dropped by ackBatch.
NoLostConcurrentAppend ==
    \A ev \in appendedIds : Accounted(ev)

\* Property 2: Mid-flush account switch or routing state change never sends
\* Account A's events under Account B's token or to a deselected/other-account enrollment.
NoCrossAccountDelivery == ~badCrossAccount

\* Stricter finding property (routed.go:85-90 vs routed.go:188): never admit a parcel POST
\* after disk sign-in has already switched away from the token's account.
NoPostWithStaleSignIn == ~badStaleSignIn

\* Property 3: Under PartialDelivery across concurrent parcels (and prune),
\* unsent/held events are requeued cleanly without silent loss.
NoLostUnsentOnPartialDelivery ==
    \A ev \in Range(InitQueue) : Accounted(ev)

\* Property 4 (liveness): Flush terminates under budget with no infinite requeue
\* loop and no deadlock between flush.lock and delivery.lock.
FlushTerminates == <>(fPC = "done" /\ deliveryLock = "none" /\ flushLock = "none")

=============================================================================
