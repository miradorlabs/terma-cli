---------------------------- MODULE RelayFencing ----------------------------
\* Formal model of live relay account-switch fencing, two-file sign-in reads,
\* arrival cutoff dropping, bounded hold/pinned queues, and cross-account
\* outbox token/enrollment isolation in terma-cli.
\*
\* Sync commit: c4832d89fdb67a8bb1509382e79fa69b8a7fc808
\* Covered Go files:
\*   - internal/cli/relay_signin.go (Lane, readLaneAsOne, readAccount, Token)
\*   - internal/cli/pairing.go (pairedLane)
\*   - internal/relay/lane.go (arrivalLane, laneState, observeOnce, activate,
\*       staleLane, confirmLane, bindable, mayLeaveAccount, laneActive)
\*   - internal/relay/relay.go (export)
\*   - internal/relay/cutoff.go (dropBeforeLane)
\*   - internal/relay/hold.go (holdInto, evictOldestLocked, sweep, sweepPinned)
\*   - internal/relay/route.go (route, routePiece, deliver)
\*   - internal/relay/projects.go (decideProjects, projectReady)
\*   - internal/relay/projectsender.go (enqueueProject, postBatch lane fence)
\*   - internal/relay/send.go (send Token + pre-send fence)

EXTENDS Naturals, Sequences, FiniteSets, TLC

CONSTANTS
    Workers,              \* Concurrent HTTP export goroutines, e.g. {e1, e2}
    MaxSwitches,          \* Bound on account switch transitions (e.g. 3 for A->out->B->A)
    MaxHeld,              \* Scaled maxHeld record cap across held + pinnedHold (50000 in Go)
    HoldTTL,              \* Scaled Hold timeout ticks before expiry
    MaxGlitches,          \* Bound on transient unreadable credential / lane-file glitches
    MaxRetries,           \* Bound on arrivalLane unreadable retry attempts per export
    MaxTime,              \* Discrete logical clock upper bound
    AllowABA,             \* TRUE allows A -> signed_out -> B -> A and A -> B -> A
    AllowTwoFileSplit,    \* TRUE models non-atomic config.json + credentials.json switches
    AllowPreLaneRecords,  \* TRUE allows exports carrying telemetry timestamped before since
    AllowHoldPin,         \* TRUE models unclaimed hold, pinnedHold, sweep, sweepPinned, eviction
    AllowSendStep,        \* TRUE models outbox Token fetch + postBatch pre-send lane fence
    Break                 \* "none" | "noCutoffDrop" | "noBindableConfirm" | "noRetryGenCheck"
                          \*        | "noTwoFilePairing" | "noSendTokenFence" | "noHoldEviction"

Accounts == {"A", "B"}
DiskAccs == {"A", "B", "none"}
ObsAccs == {"A", "B", "none", "unreadable"}
WorkerPCs == {"idle", "arrival", "post_arrival", "ready_route", "binding", "done"}
LostKinds == {"none", "signed_out", "unreadable"}
JudgeKinds == {"none", "unclaimed", "pinned", "ready"}
SendPCs == {"idle", "have_token"}
DeliverOwners == Workers \cup {"none", "sweep_held", "sweep_pinned"}
MaxGen == 1 + MaxSwitches

VARIABLES
    now,                  \* Discrete logical clock (Relay.opts.Now)
    diskCredAcc,          \* credentials.json account ("A" | "B" | "none")
    diskCredGen,          \* credentials.json monotonic Generation (auth/store.go:111-113)
    diskCfgAcc,           \* config.json profile Account (paired via pairing.go:11-16)
    diskGlitch,           \* Transient unreadable credentials / unwritable relay-lane.json
    laneActiveSince,      \* Ground-truth timestamp when current paired sign-in began
    switchesLeft,
    glitchesLeft,

    \* Relay.lanes (internal/relay/lane.go:104-119)
    laneLast,             \* l.last ("none" | "A" | "B")
    laneGen,              \* l.gen
    laneSince,            \* l.since
    laneChanges,          \* l.changes
    persisted,            \* relay-lane.json: [acc, gen, since]

    \* Relay.deliverMu serialization owner (relay.go:58)
    deliverOwner,

    \* Per-export worker state (relay.go:202-298, lane.go:54-93, route.go:116-166)
    wPC,
    wOrigAcc,             \* Ground-truth account active when record was created
    wOrigGen,             \* Ground-truth generation when record was created
    wRecTs,               \* Record timestamp checked against cutoff (cutoff.go:22-54)
    wUnnamed,             \* TRUE = trace:/proc: unnamed key (evicted first, hold.go:95)
    wStartLane,           \* arrivalLane snapshot startLane (lane.go:56)
    wStartGen,            \* arrivalLane snapshot startGen (lane.go:56)
    wStartChanges,        \* arrivalLane snapshot startChanges (lane.go:56)
    wRetried,             \* arrivalLane retried flag (lane.go:63)
    wRetriesLeft,
    wLaneAcc,             \* observed.account returned by arrivalLane
    wLaneGen,             \* observed.gen returned by arrivalLane
    wLaneSince,           \* observed.since returned by arrivalLane
    wLost,                \* lost reason returned by arrivalLane
    wJudge,               \* verdict from judge() held across bindable()

    \* Hold and pinnedHold queues (hold.go:61-64, projects.go:64)
    held,                 \* Sequence of heldPart records in r.held
    pinnedHold,           \* Sequence of heldPart records in r.pinnedHold
    heldN,                \* r.heldN counter (hold.go:62)
    sweepItem,            \* Currently judged item during sweep/sweepPinned bind window
    sweepJudge,           \* Verdict ("pinned" | "ready") for sweepItem

    \* Project outbox & sender token/fence step (projectsender.go:34,250, send.go:29-51)
    outbox,               \* Set of admitted project outbox entries
    sendPC,               \* "idle" | "have_token"
    sendEntry,            \* Outbox entry currently in send()
    sendTokenAcc,         \* Account whose token SignIn.Token returned (send.go:31)

    \* Safety violation latches
    badCrossAccountSend,
    badStaleGenBind,
    badUnpairedActivation,
    badPreLaneAdmit,
    badStaleHoldRelease

vars == <<now, diskCredAcc, diskCredGen, diskCfgAcc, diskGlitch, laneActiveSince,
          switchesLeft, glitchesLeft,
          laneLast, laneGen, laneSince, laneChanges, persisted, deliverOwner,
          wPC, wOrigAcc, wOrigGen, wRecTs, wUnnamed,
          wStartLane, wStartGen, wStartChanges, wRetried, wRetriesLeft,
          wLaneAcc, wLaneGen, wLaneSince, wLost, wJudge,
          held, pinnedHold, heldN, sweepItem, sweepJudge,
          outbox, sendPC, sendEntry, sendTokenAcc,
          badCrossAccountSend, badStaleGenBind, badUnpairedActivation,
          badPreLaneAdmit, badStaleHoldRelease>>

Perms == Permutations(Workers)

NoItem == [acc |-> "none", gen |-> 0, origAcc |-> "none", origGen |-> 0,
           recTs |-> 0, laneSince |-> 0, at |-> 0, unnamed |-> FALSE]

NoEntry == [outboxAcc |-> "none", enrollmentAcc |-> "none",
            origAcc |-> "none", origGen |-> 0, admittedGen |-> 0,
            recTs |-> 0, laneSince |-> 0]

HeldItemSet == [acc: Accounts, gen: 1..MaxGen, origAcc: DiskAccs, origGen: 0..MaxGen,
                recTs: 1..MaxTime, laneSince: 1..MaxTime, at: 1..MaxTime, unnamed: BOOLEAN]

OutboxEntrySet == [outboxAcc: Accounts, enrollmentAcc: Accounts,
                   origAcc: DiskAccs, origGen: 0..MaxGen, admittedGen: 1..MaxGen,
                   recTs: 1..MaxTime, laneSince: 1..MaxTime]

\* ---------------------------------------------------------------------------
\* Helpers mirroring internal/cli/relay_signin.go & internal/relay/lane.go
\* ---------------------------------------------------------------------------

\* signInSource.Lane() -> readLaneAsOne -> readAccount -> pairedLane
\* (internal/cli/relay_signin.go:60-111, internal/cli/pairing.go:11-16)
EffectiveDiskLane ==
    IF diskGlitch THEN [acc |-> "unreadable", gen |-> 0]
    ELSE IF diskCredAcc = "none" THEN [acc |-> "none", gen |-> diskCredGen]
    ELSE IF Break # "noTwoFilePairing" /\ diskCredAcc # diskCfgAcc
         THEN [acc |-> "unreadable", gen |-> 0]
    ELSE [acc |-> diskCredAcc, gen |-> diskCredGen]

\* Relay.laneActive(account) (internal/relay/lane.go:341-343)
LaneActive(acc) ==
    EffectiveDiskLane.acc = acc /\ acc \in Accounts

\* Relay.staleLane(account, gen) (internal/relay/lane.go:288-295)
StaleLane(lLast, lGen, acc, gen) ==
    lLast # "none" /\ (lLast # acc \/ lGen # gen)

\* Relay.observeOnce() + activate() (internal/relay/lane.go:182-254)
\* Returns record of resulting [acc, gen, since, changes, newLast, newGen, newSince, newChanges, newPersisted, unpaired]
ObserveResult ==
    LET d == EffectiveDiskLane IN
    IF d.acc \in {"none", "unreadable"} THEN
        [acc |-> d.acc, gen |-> 0, since |-> 0, changes |-> 0,
         newLast |-> laneLast, newGen |-> laneGen, newSince |-> laneSince,
         newChanges |-> laneChanges, newPersisted |-> persisted,
         unpaired |-> FALSE]
    ELSE IF laneLast = d.acc /\ laneGen = d.gen THEN
        \* Fast path (lane.go:193-202)
        [acc |-> d.acc, gen |-> d.gen, since |-> laneSince, changes |-> laneChanges,
         newLast |-> laneLast, newGen |-> laneGen, newSince |-> laneSince,
         newChanges |-> laneChanges, newPersisted |-> persisted,
         unpaired |-> (diskCredAcc # diskCfgAcc)]
    ELSE
        \* Slow path: activate() + applyLocked() (lane.go:205-219, 222-254)
        LET reuseSaved == persisted.acc = d.acc /\ persisted.gen = d.gen /\ persisted.since > 0
            s == IF reuseSaved THEN persisted.since ELSE now
            p == [acc |-> d.acc, gen |-> d.gen, since |-> s]
        IN [acc |-> d.acc, gen |-> d.gen, since |-> s, changes |-> laneChanges,
            newLast |-> d.acc, newGen |-> d.gen, newSince |-> s,
            newChanges |-> laneChanges + 1, newPersisted |-> p,
            unpaired |-> (diskCredAcc # diskCfgAcc)]

\* Remove element at index idx from sequence seq
RemoveAt(seq, idx) ==
    SubSeq(seq, 1, idx - 1) \o SubSeq(seq, idx + 1, Len(seq))

\* First index in seq satisfying unnamed = TRUE, or 0 if none
FirstUnnamedIdx(seq) ==
    IF \E i \in 1..Len(seq) : seq[i].unnamed
    THEN CHOOSE i \in 1..Len(seq) : seq[i].unnamed /\ \A j \in 1..(i - 1) : ~seq[j].unnamed
    ELSE 0

\* Relay.holdInto() + evictOldestLocked() (internal/relay/hold.go:55-122)
\* Priority: (0) oldest unnamed in held, (1) oldest any in held, (2) oldest in pinnedHold.
HoldInsert(hSeq, pSeq, curN, item, isPinned) ==
    LET needEvict == Break # "noHoldEviction" /\ curN >= MaxHeld
        uIdx == FirstUnnamedIdx(hSeq)
        afterEvict ==
            IF ~needEvict THEN [h |-> hSeq, p |-> pSeq, n |-> curN]
            ELSE IF uIdx > 0 THEN [h |-> RemoveAt(hSeq, uIdx), p |-> pSeq, n |-> curN - 1]
            ELSE IF Len(hSeq) > 0 THEN [h |-> Tail(hSeq), p |-> pSeq, n |-> curN - 1]
            ELSE IF Len(pSeq) > 0 THEN [h |-> hSeq, p |-> Tail(pSeq), n |-> curN - 1]
            ELSE [h |-> hSeq, p |-> pSeq, n |-> curN]
    IN IF isPinned THEN
           [h |-> afterEvict.h, p |-> Append(afterEvict.p, item), n |-> afterEvict.n + 1]
       ELSE
           [h |-> Append(afterEvict.h, item), p |-> afterEvict.p, n |-> afterEvict.n + 1]

\* ---------------------------------------------------------------------------
\* Initial State (mirrors Relay.New -> seedLane -> observeLane, relay.go:121)
\* ---------------------------------------------------------------------------
Init ==
    /\ now = 2
    /\ diskCredAcc = "A"
    /\ diskCredGen = 1
    /\ diskCfgAcc = "A"
    /\ diskGlitch = FALSE
    /\ laneActiveSince = 2
    /\ switchesLeft = MaxSwitches
    /\ glitchesLeft = MaxGlitches
    /\ laneLast = "A"
    /\ laneGen = 1
    /\ laneSince = 2
    /\ laneChanges = 1
    /\ persisted = [acc |-> "A", gen |-> 1, since |-> 2]
    /\ deliverOwner = "none"
    /\ wPC = [w \in Workers |-> "idle"]
    /\ wOrigAcc = [w \in Workers |-> "none"]
    /\ wOrigGen = [w \in Workers |-> 0]
    /\ wRecTs = [w \in Workers |-> 1]
    /\ wUnnamed = [w \in Workers |-> FALSE]
    /\ wStartLane = [w \in Workers |-> "none"]
    /\ wStartGen = [w \in Workers |-> 0]
    /\ wStartChanges = [w \in Workers |-> 0]
    /\ wRetried = [w \in Workers |-> FALSE]
    /\ wRetriesLeft = [w \in Workers |-> 0]
    /\ wLaneAcc = [w \in Workers |-> "none"]
    /\ wLaneGen = [w \in Workers |-> 0]
    /\ wLaneSince = [w \in Workers |-> 0]
    /\ wLost = [w \in Workers |-> "none"]
    /\ wJudge = [w \in Workers |-> "none"]
    /\ held = <<>>
    /\ pinnedHold = <<>>
    /\ heldN = 0
    /\ sweepItem = NoItem
    /\ sweepJudge = "none"
    /\ outbox = {}
    /\ sendPC = "idle"
    /\ sendEntry = NoEntry
    /\ sendTokenAcc = "none"
    /\ badCrossAccountSend = FALSE
    /\ badStaleGenBind = FALSE
    /\ badUnpairedActivation = FALSE
    /\ badPreLaneAdmit = FALSE
    /\ badStaleHoldRelease = FALSE

\* ---------------------------------------------------------------------------
\* Environment Actions: Account Switches, Two-File Splits, Glitches, Clock
\* ---------------------------------------------------------------------------

\* Atomic account switch or sign-out (auth/store.go:111-113 bumps Generation).
SwitchAccountAtomic ==
    /\ switchesLeft > 0
    /\ ~diskGlitch
    /\ diskCredAcc = diskCfgAcc \/ diskCredAcc = "none"
    /\ now < MaxTime
    /\ \E nextAcc \in DiskAccs \ {diskCredAcc} :
        /\ (AllowABA \/ nextAcc # "A")
        /\ now' = now + 1
        /\ diskCredAcc' = nextAcc
        /\ diskCredGen' = diskCredGen + 1
        /\ diskCfgAcc' = IF nextAcc \in Accounts THEN nextAcc ELSE diskCfgAcc
        /\ laneActiveSince' = IF nextAcc \in Accounts THEN now + 1 ELSE laneActiveSince
        /\ switchesLeft' = switchesLeft - 1
    /\ UNCHANGED <<diskGlitch, glitchesLeft,
                   laneLast, laneGen, laneSince, laneChanges, persisted, deliverOwner,
                   wPC, wOrigAcc, wOrigGen, wRecTs, wUnnamed,
                   wStartLane, wStartGen, wStartChanges, wRetried, wRetriesLeft,
                   wLaneAcc, wLaneGen, wLaneSince, wLost, wJudge,
                   held, pinnedHold, heldN, sweepItem, sweepJudge,
                   outbox, sendPC, sendEntry, sendTokenAcc,
                   badCrossAccountSend, badStaleGenBind, badUnpairedActivation,
                   badPreLaneAdmit, badStaleHoldRelease>>

\* Two-file non-atomic switch step 1: credentials.json updates before config.json
\* (internal/cli/relay_signin.go:76-111, internal/cli/pairing.go:11-16).
SwitchTwoFileStep1 ==
    /\ AllowTwoFileSplit
    /\ switchesLeft > 0
    /\ ~diskGlitch
    /\ diskCredAcc \in Accounts
    /\ diskCredAcc = diskCfgAcc
    /\ now < MaxTime
    /\ \E nextAcc \in Accounts \ {diskCredAcc} :
        /\ (AllowABA \/ nextAcc # "A")
        /\ diskCredAcc' = nextAcc
        /\ diskCredGen' = diskCredGen + 1
        /\ switchesLeft' = switchesLeft - 1
    /\ UNCHANGED <<now, diskCfgAcc, diskGlitch, laneActiveSince, glitchesLeft,
                   laneLast, laneGen, laneSince, laneChanges, persisted, deliverOwner,
                   wPC, wOrigAcc, wOrigGen, wRecTs, wUnnamed,
                   wStartLane, wStartGen, wStartChanges, wRetried, wRetriesLeft,
                   wLaneAcc, wLaneGen, wLaneSince, wLost, wJudge,
                   held, pinnedHold, heldN, sweepItem, sweepJudge,
                   outbox, sendPC, sendEntry, sendTokenAcc,
                   badCrossAccountSend, badStaleGenBind, badUnpairedActivation,
                   badPreLaneAdmit, badStaleHoldRelease>>

\* Two-file non-atomic switch step 2: config.json pairs with credentials.json.
SwitchTwoFileStep2 ==
    /\ diskCredAcc \in Accounts
    /\ diskCredAcc # diskCfgAcc
    /\ now < MaxTime
    /\ now' = now + 1
    /\ diskCfgAcc' = diskCredAcc
    /\ laneActiveSince' = now + 1
    /\ UNCHANGED <<diskCredAcc, diskCredGen, diskGlitch, switchesLeft, glitchesLeft,
                   laneLast, laneGen, laneSince, laneChanges, persisted, deliverOwner,
                   wPC, wOrigAcc, wOrigGen, wRecTs, wUnnamed,
                   wStartLane, wStartGen, wStartChanges, wRetried, wRetriesLeft,
                   wLaneAcc, wLaneGen, wLaneSince, wLost, wJudge,
                   held, pinnedHold, heldN, sweepItem, sweepJudge,
                   outbox, sendPC, sendEntry, sendTokenAcc,
                   badCrossAccountSend, badStaleGenBind, badUnpairedActivation,
                   badPreLaneAdmit, badStaleHoldRelease>>

\* Transient unreadable credentials / unwritable relay-lane.json glitch.
StartGlitch ==
    /\ glitchesLeft > 0
    /\ ~diskGlitch
    /\ diskGlitch' = TRUE
    /\ glitchesLeft' = glitchesLeft - 1
    /\ UNCHANGED <<now, diskCredAcc, diskCredGen, diskCfgAcc, laneActiveSince, switchesLeft,
                   laneLast, laneGen, laneSince, laneChanges, persisted, deliverOwner,
                   wPC, wOrigAcc, wOrigGen, wRecTs, wUnnamed,
                   wStartLane, wStartGen, wStartChanges, wRetried, wRetriesLeft,
                   wLaneAcc, wLaneGen, wLaneSince, wLost, wJudge,
                   held, pinnedHold, heldN, sweepItem, sweepJudge,
                   outbox, sendPC, sendEntry, sendTokenAcc,
                   badCrossAccountSend, badStaleGenBind, badUnpairedActivation,
                   badPreLaneAdmit, badStaleHoldRelease>>

EndGlitch ==
    /\ diskGlitch
    /\ diskGlitch' = FALSE
    /\ UNCHANGED <<now, diskCredAcc, diskCredGen, diskCfgAcc, laneActiveSince,
                   switchesLeft, glitchesLeft,
                   laneLast, laneGen, laneSince, laneChanges, persisted, deliverOwner,
                   wPC, wOrigAcc, wOrigGen, wRecTs, wUnnamed,
                   wStartLane, wStartGen, wStartChanges, wRetried, wRetriesLeft,
                   wLaneAcc, wLaneGen, wLaneSince, wLost, wJudge,
                   held, pinnedHold, heldN, sweepItem, sweepJudge,
                   outbox, sendPC, sendEntry, sendTokenAcc,
                   badCrossAccountSend, badStaleGenBind, badUnpairedActivation,
                   badPreLaneAdmit, badStaleHoldRelease>>

\* Advance logical clock so held/pinned parts can expire during sweep.
Tick ==
    /\ now < MaxTime
    /\ (Len(held) > 0 \/ Len(pinnedHold) > 0)
    /\ deliverOwner = "none"
    /\ (diskCredAcc = diskCfgAcc \/ diskCredAcc = "none")
    /\ now' = now + 1
    /\ UNCHANGED <<diskCredAcc, diskCredGen, diskCfgAcc, diskGlitch, laneActiveSince,
                   switchesLeft, glitchesLeft,
                   laneLast, laneGen, laneSince, laneChanges, persisted, deliverOwner,
                   wPC, wOrigAcc, wOrigGen, wRecTs, wUnnamed,
                   wStartLane, wStartGen, wStartChanges, wRetried, wRetriesLeft,
                   wLaneAcc, wLaneGen, wLaneSince, wLost, wJudge,
                   held, pinnedHold, heldN, sweepItem, sweepJudge,
                   outbox, sendPC, sendEntry, sendTokenAcc,
                   badCrossAccountSend, badStaleGenBind, badUnpairedActivation,
                   badPreLaneAdmit, badStaleHoldRelease>>

\* ---------------------------------------------------------------------------
\* Export Pipeline Actions (relay.go:202-298, lane.go:54-93, route.go:116-166)
\* ---------------------------------------------------------------------------

\* HTTP POST arrives and enters arrivalLane: snapshots laneState (lane.go:56).
StartExportW(w) ==
    /\ wPC[w] = "idle"
    /\ \E isPreLane \in (IF AllowPreLaneRecords /\ laneActiveSince > 1 THEN {FALSE, TRUE} ELSE {FALSE}),
          isUnnamed \in (IF AllowHoldPin THEN {FALSE, TRUE} ELSE {FALSE}) :
        LET origA == IF isPreLane THEN (IF diskCredAcc = "A" THEN "B" ELSE "A")
                     ELSE IF diskCredAcc = diskCfgAcc THEN diskCredAcc
                     ELSE "none"
            origG == IF isPreLane THEN diskCredGen - 1 ELSE diskCredGen
            ts    == IF isPreLane THEN laneActiveSince - 1 ELSE now
        IN /\ wPC' = [wPC EXCEPT ![w] = "arrival"]
           /\ wOrigAcc' = [wOrigAcc EXCEPT ![w] = origA]
           /\ wOrigGen' = [wOrigGen EXCEPT ![w] = origG]
           /\ wRecTs' = [wRecTs EXCEPT ![w] = ts]
           /\ wUnnamed' = [wUnnamed EXCEPT ![w] = isUnnamed]
           /\ wStartLane' = [wStartLane EXCEPT ![w] = laneLast]
           /\ wStartGen' = [wStartGen EXCEPT ![w] = laneGen]
           /\ wStartChanges' = [wStartChanges EXCEPT ![w] = laneChanges]
           /\ wRetried' = [wRetried EXCEPT ![w] = FALSE]
           /\ wRetriesLeft' = [wRetriesLeft EXCEPT ![w] = MaxRetries]
    /\ UNCHANGED <<now, diskCredAcc, diskCredGen, diskCfgAcc, diskGlitch, laneActiveSince,
                   switchesLeft, glitchesLeft,
                   laneLast, laneGen, laneSince, laneChanges, persisted, deliverOwner,
                   wLaneAcc, wLaneGen, wLaneSince, wLost, wJudge,
                   held, pinnedHold, heldN, sweepItem, sweepJudge,
                   outbox, sendPC, sendEntry, sendTokenAcc,
                   badCrossAccountSend, badStaleGenBind, badUnpairedActivation,
                   badPreLaneAdmit, badStaleHoldRelease>>

StartExport == \E w \in Workers : StartExportW(w)

\* One iteration of arrivalLane loop calling observeOnce() (lane.go:63-92).
ArrivalObserveW(w) ==
    /\ wPC[w] = "arrival"
    /\ LET o == ObserveResult IN
       /\ laneLast' = o.newLast
       /\ laneGen' = o.newGen
       /\ laneSince' = o.newSince
       /\ laneChanges' = o.newChanges
       /\ persisted' = o.newPersisted
       /\ badUnpairedActivation' = (badUnpairedActivation \/ o.unpaired)
       /\ IF o.acc = "none" THEN
              /\ wLost' = [wLost EXCEPT ![w] = "signed_out"]
              /\ wPC' = [wPC EXCEPT ![w] = "post_arrival"]
              /\ UNCHANGED <<wRetried, wRetriesLeft, wLaneAcc, wLaneGen, wLaneSince, badStaleGenBind>>
          ELSE IF o.acc = "unreadable" THEN
              IF wRetriesLeft[w] > 0 THEN
                  /\ wRetried' = [wRetried EXCEPT ![w] = TRUE]
                  /\ wRetriesLeft' = [wRetriesLeft EXCEPT ![w] = wRetriesLeft[w] - 1]
                  /\ UNCHANGED <<wPC, wLaneAcc, wLaneGen, wLaneSince, wLost, badStaleGenBind>>
              ELSE
                  /\ wLost' = [wLost EXCEPT ![w] = "unreadable"]
                  /\ wPC' = [wPC EXCEPT ![w] = "post_arrival"]
                  /\ UNCHANGED <<wRetried, wRetriesLeft, wLaneAcc, wLaneGen, wLaneSince, badStaleGenBind>>
          ELSE
              \* Line 73 of lane.go:
              \* if retried && (o.changes != startChanges || startLane != "" && (startLane != o.account || startGen != o.gen))
              LET genMismatch == wStartLane[w] # "none" /\ wStartGen[w] # o.gen
                  accMismatch == wStartLane[w] # "none" /\ wStartLane[w] # o.acc
                  retryReject == wRetried[w] /\ (o.changes # wStartChanges[w] \/ accMismatch \/ (Break # "noRetryGenCheck" /\ genMismatch))
                  missedABA   == wRetried[w] /\ genMismatch /\ ~retryReject
              IN IF retryReject THEN
                     /\ wLost' = [wLost EXCEPT ![w] = "unreadable"]
                     /\ wPC' = [wPC EXCEPT ![w] = "post_arrival"]
                     /\ UNCHANGED <<wRetried, wRetriesLeft, wLaneAcc, wLaneGen, wLaneSince, badStaleGenBind>>
                 ELSE
                     /\ wLaneAcc' = [wLaneAcc EXCEPT ![w] = o.acc]
                     /\ wLaneGen' = [wLaneGen EXCEPT ![w] = o.gen]
                     /\ wLaneSince' = [wLaneSince EXCEPT ![w] = o.since]
                     /\ wLost' = [wLost EXCEPT ![w] = "none"]
                     /\ wPC' = [wPC EXCEPT ![w] = "post_arrival"]
                     /\ badStaleGenBind' = (badStaleGenBind \/ missedABA)
                     /\ UNCHANGED <<wRetried, wRetriesLeft>>
    /\ UNCHANGED <<now, diskCredAcc, diskCredGen, diskCfgAcc, diskGlitch, laneActiveSince,
                   switchesLeft, glitchesLeft, deliverOwner,
                   wOrigAcc, wOrigGen, wRecTs, wUnnamed,
                   wStartLane, wStartGen, wStartChanges, wJudge,
                   held, pinnedHold, heldN, sweepItem, sweepJudge,
                   outbox, sendPC, sendEntry, sendTokenAcc,
                   badCrossAccountSend, badPreLaneAdmit, badStaleHoldRelease>>

ArrivalObserve == \E w \in Workers : ArrivalObserveW(w)

\* Post-read observeLane + staleLane + decode(cutoff) (relay.go:240-273, cutoff.go:22-54).
DecodeAndCutoffW(w) ==
    /\ wPC[w] = "post_arrival"
    /\ IF wLost[w] # "none" THEN
           \* Project mode route.go:119 immediately loses lost parts; never enters hold or outbox.
           /\ wPC' = [wPC EXCEPT ![w] = "done"]
           /\ UNCHANGED <<laneLast, laneGen, laneSince, laneChanges, persisted, badUnpairedActivation>>
       ELSE
           LET o == ObserveResult
               stale == StaleLane(o.newLast, o.newGen, wLaneAcc[w], wLaneGen[w])
               beforeCutoff == Break # "noCutoffDrop" /\ wRecTs[w] < wLaneSince[w]
           IN /\ laneLast' = o.newLast
              /\ laneGen' = o.newGen
              /\ laneSince' = o.newSince
              /\ laneChanges' = o.newChanges
              /\ persisted' = o.newPersisted
              /\ badUnpairedActivation' = (badUnpairedActivation \/ o.unpaired)
              /\ wPC' = [wPC EXCEPT ![w] = IF stale \/ beforeCutoff THEN "done" ELSE "ready_route"]
    /\ UNCHANGED <<now, diskCredAcc, diskCredGen, diskCfgAcc, diskGlitch, laneActiveSince,
                   switchesLeft, glitchesLeft, deliverOwner,
                   wOrigAcc, wOrigGen, wRecTs, wUnnamed,
                   wStartLane, wStartGen, wStartChanges, wRetried, wRetriesLeft,
                   wLaneAcc, wLaneGen, wLaneSince, wLost, wJudge,
                   held, pinnedHold, heldN, sweepItem, sweepJudge,
                   outbox, sendPC, sendEntry, sendTokenAcc,
                   badCrossAccountSend, badStaleGenBind, badPreLaneAdmit, badStaleHoldRelease>>

DecodeAndCutoff == \E w \in Workers : DecodeAndCutoffW(w)

\* route() acquires deliverMu, checks staleLane, and runs judge() (route.go:116-138).
RouteJudgeW(w) ==
    /\ wPC[w] = "ready_route"
    /\ deliverOwner = "none"
    /\ IF StaleLane(laneLast, laneGen, wLaneAcc[w], wLaneGen[w]) THEN
           /\ wPC' = [wPC EXCEPT ![w] = "done"]
           /\ UNCHANGED <<deliverOwner, wJudge, held, pinnedHold, heldN>>
       ELSE
           \E j \in (IF AllowHoldPin THEN {"unclaimed", "pinned", "ready"} ELSE {"ready"}) :
               IF j = "unclaimed" THEN
                   \* route.go:164: unclaimed goes directly to r.hold without bindable()
                   LET item == [acc |-> wLaneAcc[w], gen |-> wLaneGen[w],
                                origAcc |-> wOrigAcc[w], origGen |-> wOrigGen[w],
                                recTs |-> wRecTs[w], laneSince |-> wLaneSince[w],
                                at |-> now, unnamed |-> wUnnamed[w]]
                       ins  == HoldInsert(held, pinnedHold, heldN, item, FALSE)
                   IN /\ held' = ins.h
                      /\ pinnedHold' = ins.p
                      /\ heldN' = ins.n
                      /\ wPC' = [wPC EXCEPT ![w] = "done"]
                      /\ UNCHANGED <<deliverOwner, wJudge>>
               ELSE
                   \* Acquire deliverMu and pause right before bindable() (models testAfterJudge window)
                   /\ deliverOwner' = w
                   /\ wJudge' = [wJudge EXCEPT ![w] = j]
                   /\ wPC' = [wPC EXCEPT ![w] = "binding"]
                   /\ UNCHANGED <<held, pinnedHold, heldN>>
    /\ UNCHANGED <<now, diskCredAcc, diskCredGen, diskCfgAcc, diskGlitch, laneActiveSince,
                   switchesLeft, glitchesLeft,
                   laneLast, laneGen, laneSince, laneChanges, persisted,
                   wOrigAcc, wOrigGen, wRecTs, wUnnamed,
                   wStartLane, wStartGen, wStartChanges, wRetried, wRetriesLeft,
                   wLaneAcc, wLaneGen, wLaneSince, wLost,
                   sweepItem, sweepJudge,
                   outbox, sendPC, sendEntry, sendTokenAcc,
                   badCrossAccountSend, badStaleGenBind, badUnpairedActivation,
                   badPreLaneAdmit, badStaleHoldRelease>>

RouteJudge == \E w \in Workers : RouteJudgeW(w)

\* routePiece() runs bindable() -> confirmLane(), then delivers or holds (route.go:139-173).
RouteBindW(w) ==
    /\ wPC[w] = "binding"
    /\ deliverOwner = w
    /\ LET item == [acc |-> wLaneAcc[w], gen |-> wLaneGen[w],
                    origAcc |-> wOrigAcc[w], origGen |-> wOrigGen[w],
                    recTs |-> wRecTs[w], laneSince |-> wLaneSince[w],
                    at |-> now, unnamed |-> wUnnamed[w]]
           o == ObserveResult
           confirm == IF Break = "noBindableConfirm" THEN "confirmed"
                      ELSE IF o.acc \in {"none", "unreadable"} THEN "uncertain"
                      ELSE IF o.acc # wLaneAcc[w] \/ o.gen # wLaneGen[w] THEN "stale"
                      ELSE "confirmed"
       IN /\ IF Break = "noBindableConfirm" THEN
                 UNCHANGED <<laneLast, laneGen, laneSince, laneChanges, persisted, badUnpairedActivation>>
             ELSE
                 /\ laneLast' = o.newLast
                 /\ laneGen' = o.newGen
                 /\ laneSince' = o.newSince
                 /\ laneChanges' = o.newChanges
                 /\ persisted' = o.newPersisted
                 /\ badUnpairedActivation' = (badUnpairedActivation \/ o.unpaired)
          /\ deliverOwner' = "none"
          /\ wPC' = [wPC EXCEPT ![w] = "done"]
          /\ wJudge' = [wJudge EXCEPT ![w] = "none"]
          /\ IF confirm = "stale" THEN
                 UNCHANGED <<held, pinnedHold, heldN, outbox,
                             badStaleGenBind, badPreLaneAdmit, badStaleHoldRelease>>
             ELSE IF confirm = "uncertain" THEN
                 \* route.go:144: r.hold(p, true)
                 LET ins == HoldInsert(held, pinnedHold, heldN, item, FALSE) IN
                 /\ held' = ins.h
                 /\ pinnedHold' = ins.p
                 /\ heldN' = ins.n
                 /\ UNCHANGED <<outbox, badStaleGenBind, badPreLaneAdmit, badStaleHoldRelease>>
             ELSE IF wJudge[w] = "pinned" THEN
                 \* route.go:162: r.holdInto(p, ..., pin)
                 LET ins == HoldInsert(held, pinnedHold, heldN, item, TRUE) IN
                 /\ held' = ins.h
                 /\ pinnedHold' = ins.p
                 /\ heldN' = ins.n
                 /\ badStaleGenBind' = (badStaleGenBind \/ diskCredAcc # wLaneAcc[w] \/ diskCredGen # wLaneGen[w])
                 /\ UNCHANGED <<outbox, badPreLaneAdmit, badStaleHoldRelease>>
             ELSE
                 \* route.go:158 -> deliver -> enqueueProject (outbox admission)
                 LET entry == [outboxAcc |-> wLaneAcc[w], enrollmentAcc |-> wLaneAcc[w],
                               origAcc |-> wOrigAcc[w], origGen |-> wOrigGen[w],
                               admittedGen |-> wLaneGen[w],
                               recTs |-> wRecTs[w], laneSince |-> wLaneSince[w]]
                 IN /\ outbox' = outbox \cup {entry}
                    /\ badPreLaneAdmit' = (badPreLaneAdmit \/ wRecTs[w] < wLaneSince[w] \/ wRecTs[w] < laneActiveSince)
                    /\ badStaleGenBind' = (badStaleGenBind \/ diskCredAcc # wLaneAcc[w] \/ diskCredGen # wLaneGen[w]
                                          \/ wOrigAcc[w] # wLaneAcc[w] \/ wOrigGen[w] # wLaneGen[w])
                    /\ badStaleHoldRelease' = (badStaleHoldRelease \/ StaleLane(o.newLast, o.newGen, wLaneAcc[w], wLaneGen[w]))
                    /\ UNCHANGED <<held, pinnedHold, heldN>>
    /\ UNCHANGED <<now, diskCredAcc, diskCredGen, diskCfgAcc, diskGlitch, laneActiveSince,
                   switchesLeft, glitchesLeft,
                   wOrigAcc, wOrigGen, wRecTs, wUnnamed,
                   wStartLane, wStartGen, wStartChanges, wRetried, wRetriesLeft,
                   wLaneAcc, wLaneGen, wLaneSince, wLost,
                   sweepItem, sweepJudge,
                   sendPC, sendEntry, sendTokenAcc, badCrossAccountSend>>

RouteBind == \E w \in Workers : RouteBindW(w)

\* ---------------------------------------------------------------------------
\* Sweep & SweepPinned Actions (internal/relay/hold.go:124-380)
\* ---------------------------------------------------------------------------

\* sweep() step 1: observeLane (hold.go:126), inspect head of r.held, drop stale or expired,
\* or judge ready/pinned and pause before bindable() (hold.go:164-192).
SweepHeldStart ==
    /\ AllowHoldPin
    /\ deliverOwner = "none"
    /\ Len(held) > 0
    /\ LET o == ObserveResult
           h == Head(held)
       IN /\ laneLast' = o.newLast
          /\ laneGen' = o.newGen
          /\ laneSince' = o.newSince
          /\ laneChanges' = o.newChanges
          /\ persisted' = o.newPersisted
          /\ badUnpairedActivation' = (badUnpairedActivation \/ o.unpaired)
          /\ IF StaleLane(o.newLast, o.newGen, h.acc, h.gen) THEN
                 \* hold.go:164-166: drop before_lane
                 /\ held' = Tail(held)
                 /\ heldN' = heldN - 1
                 /\ UNCHANGED <<deliverOwner, pinnedHold, sweepItem, sweepJudge>>
             ELSE IF now - h.at >= HoldTTL THEN
                 \* hold.go:219: expired hold dropped
                 /\ held' = Tail(held)
                 /\ heldN' = heldN - 1
                 /\ UNCHANGED <<deliverOwner, pinnedHold, sweepItem, sweepJudge>>
             ELSE
                 \* hold.go:171: judge() succeeds with ready or pinned; pause before bindable()
                 \E j \in {"pinned", "ready"} :
                     /\ deliverOwner' = "sweep_held"
                     /\ held' = Tail(held)
                     /\ heldN' = heldN - 1
                     /\ sweepItem' = h
                     /\ sweepJudge' = j
                     /\ UNCHANGED <<pinnedHold>>
    /\ UNCHANGED <<now, diskCredAcc, diskCredGen, diskCfgAcc, diskGlitch, laneActiveSince,
                   switchesLeft, glitchesLeft,
                   wPC, wOrigAcc, wOrigGen, wRecTs, wUnnamed,
                   wStartLane, wStartGen, wStartChanges, wRetried, wRetriesLeft,
                   wLaneAcc, wLaneGen, wLaneSince, wLost, wJudge,
                   outbox, sendPC, sendEntry, sendTokenAcc,
                   badCrossAccountSend, badStaleGenBind, badPreLaneAdmit, badStaleHoldRelease>>

\* sweep() step 2: bindable() -> deliver or holdInto(pinnedHold) (hold.go:192-254).
SweepHeldBind ==
    /\ deliverOwner = "sweep_held"
    /\ LET h == sweepItem
           o == ObserveResult
           confirm == IF Break = "noBindableConfirm" THEN "confirmed"
                      ELSE IF o.acc \in {"none", "unreadable"} THEN "uncertain"
                      ELSE IF o.acc # h.acc \/ o.gen # h.gen THEN "stale"
                      ELSE "confirmed"
       IN /\ IF Break = "noBindableConfirm" THEN
                 UNCHANGED <<laneLast, laneGen, laneSince, laneChanges, persisted, badUnpairedActivation>>
             ELSE
                 /\ laneLast' = o.newLast
                 /\ laneGen' = o.newGen
                 /\ laneSince' = o.newSince
                 /\ laneChanges' = o.newChanges
                 /\ persisted' = o.newPersisted
                 /\ badUnpairedActivation' = (badUnpairedActivation \/ o.unpaired)
          /\ deliverOwner' = "none"
          /\ sweepItem' = NoItem
          /\ sweepJudge' = "none"
          /\ IF confirm = "stale" THEN
                 UNCHANGED <<held, pinnedHold, heldN, outbox,
                             badStaleGenBind, badPreLaneAdmit, badStaleHoldRelease>>
             ELSE IF confirm = "uncertain" THEN
                 IF now - h.at < HoldTTL THEN
                     \* hold.go:197-198: retain in r.held
                     LET ins == HoldInsert(held, pinnedHold, heldN, h, FALSE) IN
                     /\ held' = ins.h
                     /\ pinnedHold' = ins.p
                     /\ heldN' = ins.n
                     /\ UNCHANGED <<outbox, badStaleGenBind, badPreLaneAdmit, badStaleHoldRelease>>
                 ELSE
                     \* hold.go:200: lostUnreadable
                     UNCHANGED <<held, pinnedHold, heldN, outbox,
                                 badStaleGenBind, badPreLaneAdmit, badStaleHoldRelease>>
             ELSE IF sweepJudge = "pinned" THEN
                 \* hold.go:249: r.holdInto(pn.p, ..., pn.pin)
                 LET pinned == [h EXCEPT !.at = now]
                     ins == HoldInsert(held, pinnedHold, heldN, pinned, TRUE)
                 IN /\ held' = ins.h
                    /\ pinnedHold' = ins.p
                    /\ heldN' = ins.n
                    /\ badStaleHoldRelease' = (badStaleHoldRelease \/ StaleLane(o.newLast, o.newGen, h.acc, h.gen))
                    /\ UNCHANGED <<outbox, badStaleGenBind, badPreLaneAdmit>>
             ELSE
                 \* hold.go:253: r.deliver -> enqueueProject
                 LET entry == [outboxAcc |-> h.acc, enrollmentAcc |-> h.acc,
                               origAcc |-> h.origAcc, origGen |-> h.origGen,
                               admittedGen |-> h.gen,
                               recTs |-> h.recTs, laneSince |-> h.laneSince]
                 IN /\ outbox' = outbox \cup {entry}
                    /\ badPreLaneAdmit' = (badPreLaneAdmit \/ h.recTs < h.laneSince \/ h.recTs < laneActiveSince)
                    /\ badStaleGenBind' = (badStaleGenBind \/ diskCredAcc # h.acc \/ diskCredGen # h.gen
                                          \/ h.origAcc # h.acc \/ h.origGen # h.gen)
                    /\ badStaleHoldRelease' = (badStaleHoldRelease \/ StaleLane(o.newLast, o.newGen, h.acc, h.gen))
                    /\ UNCHANGED <<held, pinnedHold, heldN>>
    /\ UNCHANGED <<now, diskCredAcc, diskCredGen, diskCfgAcc, diskGlitch, laneActiveSince,
                   switchesLeft, glitchesLeft,
                   wPC, wOrigAcc, wOrigGen, wRecTs, wUnnamed,
                   wStartLane, wStartGen, wStartChanges, wRetried, wRetriesLeft,
                   wLaneAcc, wLaneGen, wLaneSince, wLost, wJudge,
                   sendPC, sendEntry, sendTokenAcc, badCrossAccountSend>>

\* sweepPinned() step 1: staleLane (hold.go:297), laneActive (hold.go:302), Recheck+projectReady (hold.go:315-332).
SweepPinnedStart ==
    /\ AllowHoldPin
    /\ deliverOwner = "none"
    /\ Len(pinnedHold) > 0
    /\ LET o == ObserveResult
           h == Head(pinnedHold)
       IN /\ laneLast' = o.newLast
          /\ laneGen' = o.newGen
          /\ laneSince' = o.newSince
          /\ laneChanges' = o.newChanges
          /\ persisted' = o.newPersisted
          /\ badUnpairedActivation' = (badUnpairedActivation \/ o.unpaired)
          /\ IF StaleLane(o.newLast, o.newGen, h.acc, h.gen) THEN
                 \* hold.go:297-299: drop before_lane
                 /\ pinnedHold' = Tail(pinnedHold)
                 /\ heldN' = heldN - 1
                 /\ UNCHANGED <<deliverOwner, sweepItem, sweepJudge>>
             ELSE IF ~LaneActive(h.acc) THEN
                 \* hold.go:302-311: retain if < hold, else drop
                 IF now - h.at >= HoldTTL THEN
                     /\ pinnedHold' = Tail(pinnedHold)
                     /\ heldN' = heldN - 1
                     /\ UNCHANGED <<deliverOwner, sweepItem, sweepJudge>>
                 ELSE
                     /\ FALSE
             ELSE IF now - h.at >= HoldTTL THEN
                 \* hold.go:359-364: expired pinned hold dropped
                 /\ pinnedHold' = Tail(pinnedHold)
                 /\ heldN' = heldN - 1
                 /\ UNCHANGED <<deliverOwner, sweepItem, sweepJudge>>
             ELSE
                 \* hold.go:325-332: SendNow + projectReady -> pause right before bindable()
                 /\ deliverOwner' = "sweep_pinned"
                 /\ pinnedHold' = Tail(pinnedHold)
                 /\ heldN' = heldN - 1
                 /\ sweepItem' = h
                 /\ sweepJudge' = "ready"
    /\ UNCHANGED <<now, diskCredAcc, diskCredGen, diskCfgAcc, diskGlitch, laneActiveSince,
                   switchesLeft, glitchesLeft,
                   wPC, wOrigAcc, wOrigGen, wRecTs, wUnnamed,
                   wStartLane, wStartGen, wStartChanges, wRetried, wRetriesLeft,
                   wLaneAcc, wLaneGen, wLaneSince, wLost, wJudge,
                   held, outbox, sendPC, sendEntry, sendTokenAcc,
                   badCrossAccountSend, badStaleGenBind, badPreLaneAdmit, badStaleHoldRelease>>

\* sweepPinned() step 2: bindable() -> deliver or retain/drop (hold.go:333-378).
SweepPinnedBind ==
    /\ deliverOwner = "sweep_pinned"
    /\ LET h == sweepItem
           o == ObserveResult
           confirm == IF Break = "noBindableConfirm" THEN "confirmed"
                      ELSE IF o.acc \in {"none", "unreadable"} THEN "uncertain"
                      ELSE IF o.acc # h.acc \/ o.gen # h.gen THEN "stale"
                      ELSE "confirmed"
       IN /\ IF Break = "noBindableConfirm" THEN
                 UNCHANGED <<laneLast, laneGen, laneSince, laneChanges, persisted, badUnpairedActivation>>
             ELSE
                 /\ laneLast' = o.newLast
                 /\ laneGen' = o.newGen
                 /\ laneSince' = o.newSince
                 /\ laneChanges' = o.newChanges
                 /\ persisted' = o.newPersisted
                 /\ badUnpairedActivation' = (badUnpairedActivation \/ o.unpaired)
          /\ deliverOwner' = "none"
          /\ sweepItem' = NoItem
          /\ sweepJudge' = "none"
          /\ IF confirm = "stale" THEN
                 UNCHANGED <<held, pinnedHold, heldN, outbox,
                             badStaleGenBind, badPreLaneAdmit, badStaleHoldRelease>>
             ELSE IF confirm = "uncertain" THEN
                 \* hold.go:336-337: retain in pinnedHold
                 LET ins == HoldInsert(held, pinnedHold, heldN, h, TRUE) IN
                 /\ held' = ins.h
                 /\ pinnedHold' = ins.p
                 /\ heldN' = ins.n
                 /\ UNCHANGED <<outbox, badStaleGenBind, badPreLaneAdmit, badStaleHoldRelease>>
             ELSE
                 \* hold.go:339,377: deliver -> enqueueProject
                 LET entry == [outboxAcc |-> h.acc, enrollmentAcc |-> h.acc,
                               origAcc |-> h.origAcc, origGen |-> h.origGen,
                               admittedGen |-> h.gen,
                               recTs |-> h.recTs, laneSince |-> h.laneSince]
                 IN /\ outbox' = outbox \cup {entry}
                    /\ badPreLaneAdmit' = (badPreLaneAdmit \/ h.recTs < h.laneSince \/ h.recTs < laneActiveSince)
                    /\ badStaleGenBind' = (badStaleGenBind \/ diskCredAcc # h.acc \/ diskCredGen # h.gen
                                          \/ h.origAcc # h.acc \/ h.origGen # h.gen)
                    /\ badStaleHoldRelease' = (badStaleHoldRelease \/ StaleLane(o.newLast, o.newGen, h.acc, h.gen))
                    /\ UNCHANGED <<held, pinnedHold, heldN>>
    /\ UNCHANGED <<now, diskCredAcc, diskCredGen, diskCfgAcc, diskGlitch, laneActiveSince,
                   switchesLeft, glitchesLeft,
                   wPC, wOrigAcc, wOrigGen, wRecTs, wUnnamed,
                   wStartLane, wStartGen, wStartChanges, wRetried, wRetriesLeft,
                   wLaneAcc, wLaneGen, wLaneSince, wLost, wJudge,
                   sendPC, sendEntry, sendTokenAcc, badCrossAccountSend>>

\* ---------------------------------------------------------------------------
\* Project Outbox Send Actions (send.go:29-51, projectsender.go:250-253, relay_signin.go:129-162)
\* ---------------------------------------------------------------------------

\* sender.send() calls SignIn.Token(ctx, account) (send.go:31, relay_signin.go:129-162).
SenderFetchToken ==
    /\ AllowSendStep
    /\ sendPC = "idle"
    /\ outbox # {}
    /\ \E e \in outbox :
        IF Break = "noSendTokenFence" THEN
            /\ diskCredAcc \in Accounts
            /\ sendPC' = "have_token"
            /\ sendEntry' = e
            /\ sendTokenAcc' = diskCredAcc
        ELSE
            /\ ~diskGlitch
            /\ diskCredAcc = e.outboxAcc
            /\ sendPC' = "have_token"
            /\ sendEntry' = e
            /\ sendTokenAcc' = diskCredAcc
    /\ UNCHANGED <<now, diskCredAcc, diskCredGen, diskCfgAcc, diskGlitch, laneActiveSince,
                   switchesLeft, glitchesLeft,
                   laneLast, laneGen, laneSince, laneChanges, persisted, deliverOwner,
                   wPC, wOrigAcc, wOrigGen, wRecTs, wUnnamed,
                   wStartLane, wStartGen, wStartChanges, wRetried, wRetriesLeft,
                   wLaneAcc, wLaneGen, wLaneSince, wLost, wJudge,
                   held, pinnedHold, heldN, sweepItem, sweepJudge, outbox,
                   badCrossAccountSend, badStaleGenBind, badUnpairedActivation,
                   badPreLaneAdmit, badStaleHoldRelease>>

\* sender.postBatch() pre-send lane fence + HTTP.Do admission (send.go:44-51, projectsender.go:251).
SenderFenceAndPost ==
    /\ sendPC = "have_token"
    /\ LET e == sendEntry
           passes == Break = "noSendTokenFence" \/ LaneActive(e.outboxAcc)
       IN IF passes THEN
              /\ badCrossAccountSend' = (badCrossAccountSend
                    \/ sendTokenAcc # e.origAcc
                    \/ e.enrollmentAcc # e.origAcc
                    \/ EffectiveDiskLane.acc # e.outboxAcc)
              /\ outbox' = outbox \ {e}
              /\ sendPC' = "idle"
              /\ sendEntry' = NoEntry
              /\ sendTokenAcc' = "none"
          ELSE
              \* Aborted with keyless before HTTP.Do (projectsender.go:252)
              /\ sendPC' = "idle"
              /\ sendEntry' = NoEntry
              /\ sendTokenAcc' = "none"
              /\ UNCHANGED <<outbox, badCrossAccountSend>>
    /\ UNCHANGED <<now, diskCredAcc, diskCredGen, diskCfgAcc, diskGlitch, laneActiveSince,
                   switchesLeft, glitchesLeft,
                   laneLast, laneGen, laneSince, laneChanges, persisted, deliverOwner,
                   wPC, wOrigAcc, wOrigGen, wRecTs, wUnnamed,
                   wStartLane, wStartGen, wStartChanges, wRetried, wRetriesLeft,
                   wLaneAcc, wLaneGen, wLaneSince, wLost, wJudge,
                   held, pinnedHold, heldN, sweepItem, sweepJudge,
                   badStaleGenBind, badUnpairedActivation,
                   badPreLaneAdmit, badStaleHoldRelease>>

\* Clean terminal stuttering when all workers finished and no eligible work remains.
Terminated ==
    /\ \A w \in Workers : wPC[w] = "done"
    /\ deliverOwner = "none"
    /\ sendPC = "idle"
    /\ ~diskGlitch
    /\ (diskCredAcc = diskCfgAcc \/ diskCredAcc = "none")
    /\ (Len(held) = 0 \/ now = MaxTime)
    /\ (Len(pinnedHold) = 0 \/ now = MaxTime)
    /\ (~AllowSendStep \/ \A e \in outbox : e.outboxAcc # diskCredAcc)
    /\ UNCHANGED vars

Next ==
    \/ SwitchAccountAtomic
    \/ SwitchTwoFileStep1
    \/ SwitchTwoFileStep2
    \/ StartGlitch
    \/ EndGlitch
    \/ Tick
    \/ StartExport
    \/ ArrivalObserve
    \/ DecodeAndCutoff
    \/ RouteJudge
    \/ RouteBind
    \/ SweepHeldStart
    \/ SweepHeldBind
    \/ SweepPinnedStart
    \/ SweepPinnedBind
    \/ SenderFetchToken
    \/ SenderFenceAndPost
    \/ Terminated

Spec == Init /\ [][Next]_vars

\* ---------------------------------------------------------------------------
\* Invariants
\* ---------------------------------------------------------------------------
TypeOK ==
    /\ now \in 1..MaxTime
    /\ diskCredAcc \in DiskAccs
    /\ diskCredGen \in 1..MaxGen
    /\ diskCfgAcc \in Accounts
    /\ diskGlitch \in BOOLEAN
    /\ laneActiveSince \in 1..MaxTime
    /\ switchesLeft \in 0..MaxSwitches
    /\ glitchesLeft \in 0..MaxGlitches
    /\ laneLast \in DiskAccs
    /\ laneGen \in 0..MaxGen
    /\ laneSince \in 0..MaxTime
    /\ laneChanges \in 0..(MaxGen + 2)
    /\ deliverOwner \in DeliverOwners
    /\ wPC \in [Workers -> WorkerPCs]
    /\ wOrigAcc \in [Workers -> DiskAccs]
    /\ wOrigGen \in [Workers -> 0..MaxGen]
    /\ wRecTs \in [Workers -> 1..MaxTime]
    /\ wUnnamed \in [Workers -> BOOLEAN]
    /\ wLost \in [Workers -> LostKinds]
    /\ wJudge \in [Workers -> JudgeKinds]
    /\ heldN \in 0..(MaxHeld + Cardinality(Workers) + 2)
    /\ sendPC \in SendPCs
    /\ sendTokenAcc \in DiskAccs
    /\ badCrossAccountSend \in BOOLEAN
    /\ badStaleGenBind \in BOOLEAN
    /\ badUnpairedActivation \in BOOLEAN
    /\ badPreLaneAdmit \in BOOLEAN
    /\ badStaleHoldRelease \in BOOLEAN

\* Property 1: Telemetry captured under account A (or generation G) is never sent
\* with account B's token or to account B's enrollment, never bound across ABA
\* generations, and never activated on an unpaired two-file sign-in.
NoCrossAccountSend ==
    /\ ~badCrossAccountSend
    /\ ~badStaleGenBind
    /\ ~badUnpairedActivation

\* Property 4: Telemetry timestamped before the active sign-in's since cutoff
\* is never admitted to the outbox.
NoPreLaneLeak == ~badPreLaneAdmit

\* Property 5 (safety): Hold count stays bounded and matches exact queue lengths.
BoundedHold ==
    /\ heldN <= MaxHeld
    /\ heldN = Len(held) + Len(pinnedHold)

\* Held and pinned items from a superseded lane/generation are never released.
NoStaleHoldRelease == ~badStaleHoldRelease

=============================================================================
