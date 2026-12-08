------------------------- MODULE RelayOutboxSender -------------------------
\* Formal model of the project outbox sender loop, nextBatch scanAfter cursor,
\* buffered-1 stateChange/wake channels, policy-narrowing generation/StateID
\* pre-send fence, deselection/OrgAccessLost discard, and Projects.owner
\* multi-profile resolution in terma-cli.
\*
\* Sync commit: c4832d89fdb67a8bb1509382e79fa69b8a7fc808 plus the Finding F1 fix
\* (profileRoute.mayHold); the covered files did not otherwise change through e9cf8c14.
\* Covered Go files:
\*   - internal/relay/forward.go (sender.loop, resetScan, sleep, filterQueued, setKeyless)
\*   - internal/relay/projectsender.go (enqueueProject, checkEntry, checkProjectWaits,
\*       nextAfter, nextBatch, resolveBatchPolicy, postBatch fence, dropDeselected)
\*   - internal/relay/send.go (send, Token, pre-send fence, 401/403/retired, nudgeRefresh)
\*   - internal/relay/projects.go (projectReady, invalidateProjectPolicy, OnStateChange)
\*   - internal/relay/daemon/projects.go (Recheck, ProjectWaits, Entry, Selected, Resolve)
\*   - internal/relay/daemon/projectprofiles.go (owner, route, Invalidate)
\*   - internal/relay/daemon/projectrefresh.go (BindProjects, refreshProject)
\*   - internal/routing/recheck.go (Router.Recheck)
\*   - internal/routing/state.go (StateAt, ApplyRefresh, ApplyOrgAccessLost, Deselect)
\*   - internal/routing/store.go (Update monotonic Generation, Replace new StateID)

EXTENDS Naturals, Sequences, FiniteSets, TLC

CONSTANTS
    MaxEntries,          \* Ordered outbox entries 1..MaxEntries (lexicographic names)
    ScanCap,             \* Scaled max(limit*4, maxMergeFiles) scan budget per nextBatch call
    MaxBatch,            \* Scaled maxMergeFiles batch size
    MaxChanges,          \* Bound on background routing/policy/account updates
    OtherProfile,        \* "none" | "otherAccount" | "sameAccountUnknown": what another
                         \*   profile in config.json is to account A. "otherAccount": bound to
                         \*   another account (or signed out) by its config and any readable
                         \*   routing state. "sameAccountUnknown": may hold A's projects but its
                         \*   config or routing state is missing or unreadable
                         \*   (profileRoute.mayHold, daemon/projectprofiles.go)
    InitBlocked,         \* TRUE: project starts blocked (Expired/Suspended/SignInNeeded)
    AllowPolicyNarrow,   \* TRUE: background refresh can narrow IncludePrompts: TRUE -> FALSE
    AllowStateReplace,   \* TRUE: routing.Replace can swap StateID with same Generation
    AllowDeselect,       \* TRUE: project can be deselected from active profile
    AllowOrgAccessLost,  \* TRUE: OrgAccessLost can commit (proactively or via 403 nudge)
    AllowAccountSwitch,  \* TRUE: active sign-in can switch A -> B -> A
    AllowEntryWait,      \* TRUE: entry 1 starts Wait while later entries are SendNow
    AllowTransientHTTP,  \* TRUE: bounded 403 ORG_NOT_ACCESSIBLE / 503 retries
    AllowTimerWake,      \* TRUE: sleep() timer <-t.C may wake; FALSE tests pure event wakeup
    AllowEnqueue,        \* TRUE: enqueueProject pushes MaxEntries concurrently
    Break                \* "none" | "noGenCheckInFence" | "noStateIDCheckInFence"
                         \*        | "noFenceDeselectCheck" | "noFenceLaneCheck"
                         \*        | "noRetiredSessionMatch"
                         \*        | "noScanAfterReset" | "noStateChangeWake" | "noPokeOnEnqueue"
                         \*        | "otherAccountWaits" | "unknownOwnerDiscards"

ASSUME OtherProfile \in {"none", "otherAccount", "sameAccountUnknown"}

Entries == 1..MaxEntries
Accounts == {"A", "B", "none"}
ProjStatuses == {"active", "blocked", "refused", "deselected"}
EntryStates == {"wait", "send"}
SenderPCs == {"top", "nb_set_keyless", "resolve_policy", "filter_queued",
              "fetch_token", "pre_send_fence", "http_do", "sleeping"}
SleepKinds == {"none", "idle", "keyless", "backoff"}
MaxGen == 1 + MaxChanges + 5

VARIABLES
    \* Disk routing state & sign-in environment (account A owns this project sender)
    activeAcc,           \* Current active sign-in ("A" | "B" | "none")
    stateID,             \* routing.State.StateID (1 or 2)
    stateGen,            \* routing.State.Generation (monotonic on Update)
    projStatus,          \* "active" | "blocked" | "refused" (OrgAccessLost) | "deselected"
    includePrompts,      \* Policy.IncludePrompts (TRUE -> FALSE narrows content policy)
    entryReady,          \* Per-entry Recheck verdict when projStatus = "active"
    diskChangesLeft,
    retriesLeft,
    enqueuedExtra,

    \* Outbox & sender state (internal/relay/forward.go:26-46, projectsender.go)
    queue,               \* Subset of Entries currently in s.queue / outbox
    sentEntries,         \* Subset of Entries delivered with HTTP 200
    discardedEntries,    \* Subset of Entries removed via Discard or dropDeselected
    pc,
    sStateID,            \* s.stateID captured in nextBatch (projectsender.go:173)
    sGen,                \* s.gen captured in nextBatch (projectsender.go:173)
    sScanAfter,          \* s.scanAfter cursor (0 = nil, else last skipped entry id)
    sScanFound,          \* s.scanFound (projectsender.go:44)
    sScanWait,           \* s.scanWait (projectsender.go:45)
    sBlocked,            \* s.blocked (forward.go:40)
    sKeyless,            \* s.keyless (forward.go:34)
    sBackoff,            \* backoff > 0 (forward.go:109)
    sWake,               \* buffered-1 s.wake channel
    sStateChange,        \* buffered-1 s.stateChange channel
    sSleepKind,
    batch,               \* Entries selected by nextBatch for current send attempt
    polPrompts,          \* pol.IncludePrompts resolved at resolveBatchPolicy (forward.go:177)
    filteredPrompts,     \* TRUE if marshaled body after filterQueued still contains prompts
    tokenAcc,            \* Account whose token SignIn.Token returned (send.go:31)
    retiredAcc,          \* Account marked retired by SignIn.Retired (relay_signin.go:192-206)
    nudgePending,        \* Coalesced r.nudging[enrollment] (send.go:81-95)
    pendingOnStateChange,\* Disk update committed; OnStateChange callback not yet invoked

    \* Safety violation latches (checked at postBatch pre-send fence admission, send.go:45)
    badCrossAccountSend,
    badSendAfterDeselectOrOrgLoss,
    badContentLeak

vars == <<activeAcc, stateID, stateGen, projStatus, includePrompts, entryReady,
          diskChangesLeft, retriesLeft, enqueuedExtra,
          queue, sentEntries, discardedEntries, pc, sStateID, sGen,
          sScanAfter, sScanFound, sScanWait, sBlocked, sKeyless, sBackoff,
          sWake, sStateChange, sSleepKind, batch, polPrompts, filteredPrompts,
          tokenAcc, retiredAcc, nudgePending, pendingOnStateChange,
          badCrossAccountSend, badSendAfterDeselectOrOrgLoss, badContentLeak>>

\* ---------------------------------------------------------------------------
\* Helpers mirroring daemon/projectprofiles.go, daemon/projects.go, projectsender.go
\* ---------------------------------------------------------------------------

MinOf(S) == CHOOSE x \in S : \A y \in S : x <= y

\* Abstraction of profileRoute.mayHold() and the verified-profile check in
\* Projects.owner() (daemon/projectprofiles.go). Account A's active profile stays
\* verified for A here, and OtherProfile is a fixed constant, so the model does
\* not explore a profile switching accounts mid-run or the full mayHold table;
\* Go tests cover those. owner() waits on another profile only while it may
\* still hold A's enrollment, so a profile bound to another account no longer
\* sets waits. Break "otherAccountWaits" restores Finding F1 (c4832d89), where
\* any profile not verified for A set waits = true. Break "unknownOwnerDiscards"
\* drops the wait for a profile that may still hold A's enrollment.
OwnerWaits ==
    \/ (OtherProfile = "sameAccountUnknown" /\ Break # "unknownOwnerDiscards")
    \/ (OtherProfile = "otherAccount" /\ Break = "otherAccountWaits")

\* Abstraction of Projects.owner() (daemon/projectprofiles.go)
\* and Projects.Recheck()/ProjectWaits()/Selected() (daemon/projects.go:124-197).
OwnerRecheck ==
    IF projStatus = "deselected" THEN
        IF OwnerWaits THEN
            \* Not found in A's profile while another profile may still hold it:
            \* waits = true -> Recheck.ok = FALSE and Selected = TRUE, so
            \* ProjectWaits() returns Wait(WhyNoState) and the queue is kept.
            [ok |-> FALSE, projectWaits |-> TRUE, selected |-> TRUE,
             stateID |-> 0, gen |-> 0, routerNil |-> TRUE]
        ELSE
            [ok |-> TRUE, projectWaits |-> FALSE, selected |-> FALSE,
             stateID |-> 0, gen |-> 0, routerNil |-> TRUE]
    ELSE IF projStatus = "blocked" THEN
        [ok |-> TRUE, projectWaits |-> TRUE, selected |-> TRUE,
         stateID |-> stateID, gen |-> stateGen, routerNil |-> FALSE]
    ELSE
        \* "active" or "refused" (OrgAccessLost): ProjectWaits returns false (daemon/projects.go:163)
        [ok |-> TRUE, projectWaits |-> FALSE, selected |-> TRUE,
         stateID |-> stateID, gen |-> stateGen, routerNil |-> FALSE]

\* Mirror of recheck.Entry() (daemon/projects.go:169-192, routing/recheck.go:18-44).
EntryVerdict(rc, e) ==
    IF ~rc.ok THEN "wait"
    ELSE IF rc.routerNil THEN "discard"
    ELSE IF projStatus = "refused" THEN "discard"
    ELSE IF projStatus = "blocked" THEN "wait"
    ELSE entryReady[e]

\* Mirror of nextBatch() inner scan loop (projectsender.go:187-235).
RECURSIVE ScanLoop(_, _, _, _, _, _, _, _)
ScanLoop(after, remCap, batchAcc, discAcc, foundAcc, waitAcc, scanAfterAcc, rc) ==
    IF Cardinality(batchAcc) >= MaxBatch \/ remCap = 0 THEN
        [batch |-> batchAcc, discarded |-> discAcc, found |-> foundAcc,
         waited |-> waitAcc, hitEnd |-> FALSE, after |-> after,
         scanAfter |-> IF batchAcc = {} THEN after ELSE scanAfterAcc]
    ELSE
        LET cand == {e \in (queue \ discAcc) : e > after} IN
        IF cand = {} THEN
            [batch |-> batchAcc, discarded |-> discAcc, found |-> foundAcc,
             waited |-> waitAcc, hitEnd |-> TRUE, after |-> after,
             scanAfter |-> scanAfterAcc]
        ELSE
            LET e == MinOf(cand)
                v == EntryVerdict(rc, e)
                nextSA == IF batchAcc = {} THEN e ELSE scanAfterAcc
            IN IF v = "send" THEN
                   ScanLoop(e, remCap - 1, batchAcc \cup {e}, discAcc, TRUE, waitAcc, scanAfterAcc, rc)
               ELSE IF v = "discard" THEN
                   ScanLoop(e, remCap - 1, batchAcc, discAcc \cup {e}, foundAcc, waitAcc, nextSA, rc)
               ELSE
                   ScanLoop(e, remCap - 1, batchAcc, discAcc, foundAcc, TRUE, nextSA, rc)

\* ---------------------------------------------------------------------------
\* Initial State
\* ---------------------------------------------------------------------------
Init ==
    /\ activeAcc = "A"
    /\ stateID = 1
    /\ stateGen = 1
    /\ projStatus = IF InitBlocked THEN "blocked" ELSE "active"
    /\ includePrompts = TRUE
    /\ entryReady = [e \in Entries |-> IF AllowEntryWait /\ e = 1 THEN "wait" ELSE "send"]
    /\ diskChangesLeft = MaxChanges
    /\ retriesLeft = IF AllowTransientHTTP THEN 1 ELSE 0
    /\ enqueuedExtra = ~AllowEnqueue
    /\ queue = IF AllowEnqueue THEN Entries \ {MaxEntries} ELSE Entries
    /\ sentEntries = {}
    /\ discardedEntries = {}
    /\ pc = "top"
    /\ sStateID = 0
    /\ sGen = 0
    /\ sScanAfter = 0
    /\ sScanFound = FALSE
    /\ sScanWait = FALSE
    /\ sBlocked = FALSE
    /\ sKeyless = FALSE
    /\ sBackoff = FALSE
    /\ sWake = FALSE
    /\ sStateChange = FALSE
    /\ sSleepKind = "none"
    /\ batch = {}
    /\ polPrompts = TRUE
    /\ filteredPrompts = FALSE
    /\ tokenAcc = "none"
    /\ retiredAcc = "none"
    /\ nudgePending = FALSE
    /\ pendingOnStateChange = FALSE
    /\ badCrossAccountSend = FALSE
    /\ badSendAfterDeselectOrOrgLoss = FALSE
    /\ badContentLeak = FALSE

\* ---------------------------------------------------------------------------
\* Sender Loop Actions (forward.go:106-261, projectsender.go:158-277, send.go:20-79)
\* ---------------------------------------------------------------------------

\* Top-of-loop stateChange drain (forward.go:155-159) + nextBatch (projectsender.go:158-238).
NextBatch ==
    /\ pc = "top"
    /\ LET drainSC      == sStateChange
           effBackoff   == IF drainSC THEN FALSE ELSE sBackoff
           effScanAfter == IF drainSC /\ Break # "noScanAfterReset" THEN 0 ELSE sScanAfter
           effScanFound == IF drainSC THEN FALSE ELSE sScanFound
           effScanWait  == IF drainSC THEN FALSE ELSE sScanWait
       IN /\ sStateChange' = FALSE
          /\ sBackoff' = effBackoff
          /\ IF queue = {} THEN
                 \* projectsender.go:162-167: empty queue -> reset scan, sleep(idleWait)
                 /\ sScanAfter' = IF Break = "noScanAfterReset" THEN effScanAfter ELSE 0
                 /\ sScanFound' = FALSE
                 /\ sScanWait' = FALSE
                 /\ pc' = "sleeping"
                 /\ sSleepKind' = "idle"
                 /\ UNCHANGED <<queue, discardedEntries, sStateID, sGen, sBlocked, sKeyless, batch>>
             ELSE IF activeAcc # "A" THEN
                 \* projectsender.go:168-171: !laneActive -> move to nb_set_keyless
                 /\ pc' = "nb_set_keyless"
                 /\ sScanAfter' = effScanAfter
                 /\ sScanFound' = effScanFound
                 /\ sScanWait' = effScanWait
                 /\ UNCHANGED <<queue, discardedEntries, sStateID, sGen, sBlocked, sKeyless, sSleepKind, batch>>
             ELSE
                 LET rc == OwnerRecheck IN
                 /\ sStateID' = rc.stateID
                 /\ sGen' = rc.gen
                 /\ IF rc.projectWaits THEN
                        \* projectsender.go:174-177: ProjectWaits -> move to nb_set_keyless
                        /\ pc' = "nb_set_keyless"
                        /\ sScanAfter' = effScanAfter
                        /\ sScanFound' = effScanFound
                        /\ sScanWait' = effScanWait
                        /\ UNCHANGED <<queue, discardedEntries, sBlocked, sKeyless, sSleepKind, batch>>
                    ELSE
                        LET res == ScanLoop(effScanAfter, ScanCap, {}, {}, effScanFound, FALSE, effScanAfter, rc) IN
                        /\ queue' = queue \ res.discarded
                        /\ discardedEntries' = discardedEntries \cup res.discarded
                        /\ IF res.batch # {} THEN
                               \* projectsender.go:236-237: found batch -> setKeyless(false), resolveBatchPolicy
                               /\ batch' = res.batch
                               /\ sScanAfter' = res.scanAfter
                               /\ sScanFound' = res.found
                               /\ sScanWait' = effScanWait
                               /\ sKeyless' = FALSE
                               /\ sBlocked' = FALSE
                               /\ pc' = "resolve_policy"
                               /\ sSleepKind' = "none"
                           ELSE IF res.hitEnd THEN
                               \* projectsender.go:189-209: reached end of queue
                               LET hadWork == res.found
                                   wasWait == res.waited \/ effScanWait
                               IN /\ sScanAfter' = IF Break = "noScanAfterReset" THEN res.scanAfter ELSE 0
                                  /\ sScanFound' = FALSE
                                  /\ sScanWait' = FALSE
                                  /\ IF hadWork THEN
                                         \* projectsender.go:198-200: return nil, 0 (immediate wrap-around)
                                         /\ pc' = "top"
                                         /\ UNCHANGED <<sKeyless, sBlocked, sSleepKind, batch>>
                                     ELSE
                                         \* projectsender.go:201-208: keyless = wasWait, blocked = false
                                         /\ sKeyless' = wasWait
                                         /\ sBlocked' = FALSE
                                         /\ pc' = "sleeping"
                                         /\ sSleepKind' = IF wasWait THEN "keyless" ELSE "idle"
                                         /\ batch' = {}
                           ELSE
                               \* projectsender.go:231-235: hit ScanCap -> advance scanAfter, return nil, 0
                               /\ sScanAfter' = res.after
                               /\ sScanFound' = res.found
                               /\ sScanWait' = (effScanWait \/ res.waited)
                               /\ pc' = "top"
                               /\ UNCHANGED <<sKeyless, sBlocked, sSleepKind, batch>>
    /\ UNCHANGED <<activeAcc, stateID, stateGen, projStatus, includePrompts, entryReady,
                   diskChangesLeft, retriesLeft, enqueuedExtra, sentEntries, sWake,
                   polPrompts, filteredPrompts, tokenAcc, retiredAcc, nudgePending, pendingOnStateChange,
                   badCrossAccountSend, badSendAfterDeselectOrOrgLoss, badContentLeak>>

\* Separated setKeyless(true) step in nextBatch (projectsender.go:169,175) so
\* OnStateChange can race between Recheck and setKeyless(true).
NextBatchSetKeyless ==
    /\ pc = "nb_set_keyless"
    /\ sKeyless' = TRUE
    /\ sBlocked' = TRUE
    /\ pc' = "sleeping"
    /\ sSleepKind' = "keyless"
    /\ batch' = {}
    /\ UNCHANGED <<activeAcc, stateID, stateGen, projStatus, includePrompts, entryReady,
                   diskChangesLeft, retriesLeft, enqueuedExtra,
                   queue, sentEntries, discardedEntries, sStateID, sGen,
                   sScanAfter, sScanFound, sScanWait, sBackoff, sWake, sStateChange,
                   polPrompts, filteredPrompts, tokenAcc, retiredAcc, nudgePending, pendingOnStateChange,
                   badCrossAccountSend, badSendAfterDeselectOrOrgLoss, badContentLeak>>

\* resolveBatchPolicy (forward.go:177-185, projectsender.go:244, daemon/projects.go:199-259).
ResolvePolicy ==
    /\ pc = "resolve_policy"
    /\ LET ok == activeAcc = "A" /\ projStatus # "deselected" IN
       IF ~ok THEN
           /\ sKeyless' = TRUE
           /\ sBlocked' = TRUE
           /\ batch' = {}
           /\ pc' = "sleeping"
           /\ sSleepKind' = "keyless"
           /\ UNCHANGED polPrompts
       ELSE
           /\ sKeyless' = FALSE
           /\ sBlocked' = FALSE
           /\ polPrompts' = includePrompts
           /\ pc' = "filter_queued"
           /\ UNCHANGED <<sSleepKind, batch>>
    /\ UNCHANGED <<activeAcc, stateID, stateGen, projStatus, includePrompts, entryReady,
                   diskChangesLeft, retriesLeft, enqueuedExtra,
                   queue, sentEntries, discardedEntries, sStateID, sGen,
                   sScanAfter, sScanFound, sScanWait, sBackoff, sWake, sStateChange,
                   filteredPrompts, tokenAcc, retiredAcc, nudgePending, pendingOnStateChange,
                   badCrossAccountSend, badSendAfterDeselectOrOrgLoss, badContentLeak>>

\* filterQueued (forward.go:200, send_policy.go:28-65): filters body under resolved pol.
FilterQueued ==
    /\ pc = "filter_queued"
    /\ filteredPrompts' = polPrompts
    /\ pc' = "fetch_token"
    /\ UNCHANGED <<activeAcc, stateID, stateGen, projStatus, includePrompts, entryReady,
                   diskChangesLeft, retriesLeft, enqueuedExtra,
                   queue, sentEntries, discardedEntries, sStateID, sGen,
                   sScanAfter, sScanFound, sScanWait, sBlocked, sKeyless, sBackoff,
                   sWake, sStateChange, sSleepKind, batch, polPrompts, tokenAcc,
                   retiredAcc, nudgePending, pendingOnStateChange,
                   badCrossAccountSend, badSendAfterDeselectOrOrgLoss, badContentLeak>>

\* SignIn.Token(ctx, account) (send.go:31-40, relay_signin.go:129-162).
FetchToken ==
    /\ pc = "fetch_token"
    /\ IF activeAcc = "A" /\ retiredAcc # "A" THEN
           /\ tokenAcc' = "A"
           /\ pc' = "pre_send_fence"
           /\ UNCHANGED <<sKeyless, sBlocked, sBackoff, sSleepKind, batch>>
       ELSE
           /\ sKeyless' = TRUE
           /\ sBlocked' = TRUE
           /\ sBackoff' = FALSE
           /\ batch' = {}
           /\ tokenAcc' = "none"
           /\ pc' = "sleeping"
           /\ sSleepKind' = "keyless"
    /\ UNCHANGED <<activeAcc, stateID, stateGen, projStatus, includePrompts, entryReady,
                   diskChangesLeft, retriesLeft, enqueuedExtra,
                   queue, sentEntries, discardedEntries, sStateID, sGen,
                   sScanAfter, sScanFound, sScanWait, sWake, sStateChange,
                   polPrompts, filteredPrompts, retiredAcc, nudgePending, pendingOnStateChange,
                   badCrossAccountSend, badSendAfterDeselectOrOrgLoss, badContentLeak>>

\* postBatch pre-send fence (send.go:44-48, projectsender.go:250-276).
PreSendFence ==
    /\ pc = "pre_send_fence"
    /\ LET laneOK == Break = "noFenceLaneCheck" \/ activeAcc = "A" IN
       IF ~laneOK THEN
           /\ sKeyless' = TRUE
           /\ sBlocked' = TRUE
           /\ sBackoff' = FALSE
           /\ batch' = {}
           /\ tokenAcc' = "none"
           /\ pc' = "sleeping"
           /\ sSleepKind' = "keyless"
           /\ UNCHANGED <<queue, discardedEntries, badCrossAccountSend,
                          badSendAfterDeselectOrOrgLoss, badContentLeak>>
       ELSE
           LET rc == OwnerRecheck
               projWaits == Break # "noFenceDeselectCheck" /\ rc.projectWaits
           IN IF projWaits THEN
                  /\ sKeyless' = TRUE
                  /\ sBlocked' = TRUE
                  /\ sBackoff' = FALSE
                  /\ batch' = {}
                  /\ tokenAcc' = "none"
                  /\ pc' = "sleeping"
                  /\ sSleepKind' = "keyless"
                  /\ UNCHANGED <<queue, discardedEntries, badCrossAccountSend,
                                 badSendAfterDeselectOrOrgLoss, badContentLeak>>
              ELSE
                  LET discSet == IF Break = "noFenceDeselectCheck" THEN {}
                                 ELSE {e \in batch : EntryVerdict(rc, e) = "discard"}
                      waitSet == IF Break = "noFenceDeselectCheck" THEN {}
                                 ELSE {e \in batch : EntryVerdict(rc, e) = "wait"}
                      genMismatch == Break # "noGenCheckInFence" /\ rc.gen # sGen
                      idMismatch  == Break # "noStateIDCheckInFence" /\ rc.stateID # sStateID
                      skipDeselectGen == Break = "noFenceDeselectCheck" /\ projStatus \in {"deselected", "refused"}
                      abort == (discSet # {}) \/ (~skipDeselectGen /\ (genMismatch \/ idMismatch))
                  IN /\ queue' = queue \ discSet
                     /\ discardedEntries' = discardedEntries \cup discSet
                     /\ IF abort THEN
                            \* projectsender.go:266-271, forward.go:224: case aborted: continue
                            /\ batch' = {}
                            /\ tokenAcc' = "none"
                            /\ pc' = "top"
                            /\ UNCHANGED <<sKeyless, sBlocked, sBackoff, sSleepKind,
                                           badCrossAccountSend, badSendAfterDeselectOrOrgLoss, badContentLeak>>
                        ELSE IF waitSet # {} THEN
                            \* projectsender.go:272-274, forward.go:235: keyless
                            /\ sKeyless' = TRUE
                            /\ sBlocked' = TRUE
                            /\ sBackoff' = FALSE
                            /\ batch' = {}
                            /\ tokenAcc' = "none"
                            /\ pc' = "sleeping"
                            /\ sSleepKind' = "keyless"
                            /\ UNCHANGED <<badCrossAccountSend, badSendAfterDeselectOrOrgLoss, badContentLeak>>
                        ELSE
                            \* Admitted past pre-send fence to HTTP.Do (send.go:51)!
                            /\ badCrossAccountSend' = (badCrossAccountSend \/ tokenAcc # "A" \/ activeAcc # "A")
                            /\ badSendAfterDeselectOrOrgLoss' = (badSendAfterDeselectOrOrgLoss
                                  \/ projStatus \in {"deselected", "refused"})
                            /\ badContentLeak' = (badContentLeak \/ (filteredPrompts /\ ~includePrompts))
                            /\ pc' = "http_do"
                            /\ UNCHANGED <<sKeyless, sBlocked, sBackoff, sSleepKind, batch, tokenAcc>>
    /\ UNCHANGED <<activeAcc, stateID, stateGen, projStatus, includePrompts, entryReady,
                   diskChangesLeft, retriesLeft, enqueuedExtra, sentEntries,
                   sStateID, sGen, sScanAfter, sScanFound, sScanWait, sWake, sStateChange,
                   polPrompts, filteredPrompts, retiredAcc, nudgePending, pendingOnStateChange>>

\* Upstream HTTP 200 OK (send.go:58-59, forward.go:212-223).
HTTP200Sent ==
    /\ pc = "http_do"
    /\ queue' = queue \ batch
    /\ sentEntries' = sentEntries \cup batch
    /\ sBackoff' = FALSE
    /\ batch' = {}
    /\ tokenAcc' = "none"
    /\ pc' = "top"
    /\ UNCHANGED <<activeAcc, stateID, stateGen, projStatus, includePrompts, entryReady,
                   diskChangesLeft, retriesLeft, enqueuedExtra, discardedEntries,
                   sStateID, sGen, sScanAfter, sScanFound, sScanWait, sBlocked, sKeyless,
                   sWake, sStateChange, sSleepKind, polPrompts, filteredPrompts,
                   retiredAcc, nudgePending, pendingOnStateChange,
                   badCrossAccountSend, badSendAfterDeselectOrOrgLoss, badContentLeak>>

\* Upstream HTTP 403 ORG_NOT_ACCESSIBLE: nudges refresh + enters refusedBackoff
\* (send.go:66-71, forward.go:246-259).
HTTP403OrgNotAccessible ==
    /\ pc = "http_do"
    /\ AllowTransientHTTP
    /\ AllowOrgAccessLost
    /\ retriesLeft > 0
    /\ projStatus = "active"
    /\ retriesLeft' = retriesLeft - 1
    /\ nudgePending' = TRUE
    /\ sBackoff' = TRUE
    /\ batch' = {}
    /\ tokenAcc' = "none"
    /\ pc' = "sleeping"
    /\ sSleepKind' = "backoff"
    /\ UNCHANGED <<activeAcc, stateID, stateGen, projStatus, includePrompts, entryReady,
                   diskChangesLeft, enqueuedExtra, queue, sentEntries, discardedEntries,
                   sStateID, sGen, sScanAfter, sScanFound, sScanWait, sBlocked, sKeyless,
                   sWake, sStateChange, polPrompts, filteredPrompts, retiredAcc, pendingOnStateChange,
                   badCrossAccountSend, badSendAfterDeselectOrOrgLoss, badContentLeak>>

\* Upstream HTTP 401: calls SignIn.Refused(ctx, bearer) and retries with minBackoff
\* (send.go:63-65, relay_signin.go:183-190).
HTTP401Refused ==
    /\ pc = "http_do"
    /\ AllowTransientHTTP
    /\ AllowAccountSwitch
    /\ retriesLeft > 0
    /\ retriesLeft' = retriesLeft - 1
    /\ sBackoff' = TRUE
    /\ batch' = {}
    /\ tokenAcc' = "none"
    /\ pc' = "sleeping"
    /\ sSleepKind' = "backoff"
    /\ UNCHANGED <<activeAcc, stateID, stateGen, projStatus, includePrompts, entryReady,
                   diskChangesLeft, enqueuedExtra, queue, sentEntries, discardedEntries,
                   sStateID, sGen, sScanAfter, sScanFound, sScanWait, sBlocked, sKeyless,
                   sWake, sStateChange, polPrompts, filteredPrompts, retiredAcc,
                   nudgePending, pendingOnStateChange,
                   badCrossAccountSend, badSendAfterDeselectOrOrgLoss, badContentLeak>>

\* Upstream SIGN_IN_RETIRED: calls SignIn.Retired(bearer) and enters keyless wait
\* (send.go:60-62, relay_signin.go:192-206). Retired() checks session/token identity so
\* an in-flight request from account A never retires account B after a switch.
HTTPSignInRetired ==
    /\ pc = "http_do"
    /\ AllowTransientHTTP
    /\ AllowAccountSwitch
    /\ retriesLeft > 0
    /\ retriesLeft' = retriesLeft - 1
    /\ retiredAcc' = IF Break = "noRetiredSessionMatch" \/ activeAcc = tokenAcc
                     THEN activeAcc ELSE retiredAcc
    /\ sKeyless' = TRUE
    /\ sBlocked' = TRUE
    /\ sBackoff' = FALSE
    /\ batch' = {}
    /\ tokenAcc' = "none"
    /\ pc' = "sleeping"
    /\ sSleepKind' = "keyless"
    /\ UNCHANGED <<activeAcc, stateID, stateGen, projStatus, includePrompts, entryReady,
                   diskChangesLeft, enqueuedExtra, queue, sentEntries, discardedEntries,
                   sStateID, sGen, sScanAfter, sScanFound, sScanWait,
                   sWake, sStateChange, polPrompts, filteredPrompts,
                   nudgePending, pendingOnStateChange,
                   badCrossAccountSend, badSendAfterDeselectOrOrgLoss, badContentLeak>>

\* sleep() wakes on <-s.stateChange and runs resetScan() (forward.go:123-128, 145-146).
WakeByStateChange ==
    /\ pc = "sleeping"
    /\ sStateChange
    /\ Break # "noStateChangeWake"
    /\ sStateChange' = FALSE
    /\ sBackoff' = FALSE
    /\ sScanAfter' = IF Break = "noScanAfterReset" THEN sScanAfter ELSE 0
    /\ sScanFound' = FALSE
    /\ sScanWait' = FALSE
    /\ pc' = "top"
    /\ sSleepKind' = "none"
    /\ UNCHANGED <<activeAcc, stateID, stateGen, projStatus, includePrompts, entryReady,
                   diskChangesLeft, retriesLeft, enqueuedExtra,
                   queue, sentEntries, discardedEntries, sStateID, sGen,
                   sBlocked, sKeyless, sWake, batch, polPrompts, filteredPrompts,
                   tokenAcc, retiredAcc, nudgePending, pendingOnStateChange,
                   badCrossAccountSend, badSendAfterDeselectOrOrgLoss, badContentLeak>>

\* sleep() wakes on <-wake (disabled when backoff > 0, forward.go:132-135, 144).
WakeByPoke ==
    /\ pc = "sleeping"
    /\ sWake
    /\ ~sBackoff
    /\ sWake' = FALSE
    /\ pc' = "top"
    /\ sSleepKind' = "none"
    /\ UNCHANGED <<activeAcc, stateID, stateGen, projStatus, includePrompts, entryReady,
                   diskChangesLeft, retriesLeft, enqueuedExtra,
                   queue, sentEntries, discardedEntries, sStateID, sGen,
                   sScanAfter, sScanFound, sScanWait, sBlocked, sKeyless, sBackoff,
                   sStateChange, batch, polPrompts, filteredPrompts,
                   tokenAcc, retiredAcc, nudgePending, pendingOnStateChange,
                   badCrossAccountSend, badSendAfterDeselectOrOrgLoss, badContentLeak>>

\* sleep() wakes on fallback timer <-t.C (forward.go:143).
WakeByTimer ==
    /\ pc = "sleeping"
    /\ AllowTimerWake
    /\ queue # {}
    /\ pc' = "top"
    /\ sSleepKind' = "none"
    /\ UNCHANGED <<activeAcc, stateID, stateGen, projStatus, includePrompts, entryReady,
                   diskChangesLeft, retriesLeft, enqueuedExtra,
                   queue, sentEntries, discardedEntries, sStateID, sGen,
                   sScanAfter, sScanFound, sScanWait, sBlocked, sKeyless, sBackoff,
                   sWake, sStateChange, batch, polPrompts, filteredPrompts,
                   tokenAcc, retiredAcc, nudgePending, pendingOnStateChange,
                   badCrossAccountSend, badSendAfterDeselectOrOrgLoss, badContentLeak>>

\* ---------------------------------------------------------------------------
\* Concurrent Background Actions (projectrefresh.go, projects.go, projectsender.go)
\* ---------------------------------------------------------------------------

\* Policy refresh narrows IncludePrompts: TRUE -> FALSE, bumping routing.State.Generation
\* (daemon/projectrefresh.go:228-245, routing/store.go:143).
CommitPolicyNarrow ==
    /\ AllowPolicyNarrow
    /\ diskChangesLeft > 0
    /\ projStatus = "active"
    /\ includePrompts
    /\ includePrompts' = FALSE
    /\ stateGen' = stateGen + 1
    /\ diskChangesLeft' = diskChangesLeft - 1
    /\ pendingOnStateChange' = TRUE
    /\ UNCHANGED <<activeAcc, stateID, projStatus, entryReady, retriesLeft, enqueuedExtra,
                   queue, sentEntries, discardedEntries, pc, sStateID, sGen,
                   sScanAfter, sScanFound, sScanWait, sBlocked, sKeyless, sBackoff,
                   sWake, sStateChange, sSleepKind, batch, polPrompts, filteredPrompts,
                   tokenAcc, retiredAcc, nudgePending,
                   badCrossAccountSend, badSendAfterDeselectOrOrgLoss, badContentLeak>>

\* routing.Replace writes a fresh StateID with Generation reset to 1 and narrowed policy
\* (routing/store.go:174-208, projects_test.go:1434).
CommitStateReplaceNarrow ==
    /\ AllowStateReplace
    /\ diskChangesLeft > 0
    /\ projStatus = "active"
    /\ includePrompts
    /\ stateID = 1
    /\ stateID' = 2
    /\ stateGen' = 1
    /\ includePrompts' = FALSE
    /\ diskChangesLeft' = diskChangesLeft - 1
    /\ pendingOnStateChange' = TRUE
    /\ UNCHANGED <<activeAcc, projStatus, entryReady, retriesLeft, enqueuedExtra,
                   queue, sentEntries, discardedEntries, pc, sStateID, sGen,
                   sScanAfter, sScanFound, sScanWait, sBlocked, sKeyless, sBackoff,
                   sWake, sStateChange, sSleepKind, batch, polPrompts, filteredPrompts,
                   tokenAcc, retiredAcc, nudgePending,
                   badCrossAccountSend, badSendAfterDeselectOrOrgLoss, badContentLeak>>

\* Background policy refresh unblocks project (blocked -> active) and queues OnStateChange.
CommitUnblockProject ==
    /\ projStatus = "blocked"
    /\ projStatus' = "active"
    /\ stateGen' = stateGen + 1
    /\ pendingOnStateChange' = TRUE
    /\ UNCHANGED <<activeAcc, stateID, includePrompts, entryReady, diskChangesLeft,
                   retriesLeft, enqueuedExtra,
                   queue, sentEntries, discardedEntries, pc, sStateID, sGen,
                   sScanAfter, sScanFound, sScanWait, sBlocked, sKeyless, sBackoff,
                   sWake, sStateChange, sSleepKind, batch, polPrompts, filteredPrompts,
                   tokenAcc, retiredAcc, nudgePending,
                   badCrossAccountSend, badSendAfterDeselectOrOrgLoss, badContentLeak>>

\* Entry 1 transitions from Wait -> SendNow via policy refresh + OnStateChange.
CommitUnblockEntry ==
    /\ AllowEntryWait
    /\ projStatus = "active"
    /\ entryReady[1] = "wait"
    /\ entryReady' = [entryReady EXCEPT ![1] = "send"]
    /\ stateGen' = stateGen + 1
    /\ pendingOnStateChange' = TRUE
    /\ UNCHANGED <<activeAcc, stateID, projStatus, includePrompts, diskChangesLeft,
                   retriesLeft, enqueuedExtra,
                   queue, sentEntries, discardedEntries, pc, sStateID, sGen,
                   sScanAfter, sScanFound, sScanWait, sBlocked, sKeyless, sBackoff,
                   sWake, sStateChange, sSleepKind, batch, polPrompts, filteredPrompts,
                   tokenAcc, retiredAcc, nudgePending,
                   badCrossAccountSend, badSendAfterDeselectOrOrgLoss, badContentLeak>>

\* OrgAccessLost commits (routing/state.go:156-187, daemon/projectrefresh.go:213-225).
CommitOrgAccessLost ==
    /\ AllowOrgAccessLost
    /\ projStatus \in {"active", "blocked"}
    /\ (diskChangesLeft > 0 \/ nudgePending)
    /\ projStatus' = "refused"
    /\ stateGen' = stateGen + 1
    /\ diskChangesLeft' = IF diskChangesLeft > 0 THEN diskChangesLeft - 1 ELSE 0
    /\ nudgePending' = FALSE
    /\ pendingOnStateChange' = TRUE
    /\ UNCHANGED <<activeAcc, stateID, includePrompts, entryReady, retriesLeft, enqueuedExtra,
                   queue, sentEntries, discardedEntries, pc, sStateID, sGen,
                   sScanAfter, sScanFound, sScanWait, sBlocked, sKeyless, sBackoff,
                   sWake, sStateChange, sSleepKind, batch, polPrompts, filteredPrompts,
                   tokenAcc,
                   retiredAcc,
                   badCrossAccountSend, badSendAfterDeselectOrOrgLoss, badContentLeak>>

\* Project deselected from active profile (routing/state.go:243-251).
CommitDeselect ==
    /\ AllowDeselect
    /\ projStatus \in {"active", "blocked"}
    /\ diskChangesLeft > 0
    /\ projStatus' = "deselected"
    /\ stateGen' = stateGen + 1
    /\ diskChangesLeft' = diskChangesLeft - 1
    /\ pendingOnStateChange' = TRUE
    /\ UNCHANGED <<activeAcc, stateID, includePrompts, entryReady, retriesLeft, enqueuedExtra,
                   queue, sentEntries, discardedEntries, pc, sStateID, sGen,
                   sScanAfter, sScanFound, sScanWait, sBlocked, sKeyless, sBackoff,
                   sWake, sStateChange, sSleepKind, batch, polPrompts, filteredPrompts,
                   tokenAcc, retiredAcc, nudgePending,
                   badCrossAccountSend, badSendAfterDeselectOrOrgLoss, badContentLeak>>

\* Relay.OnStateChange(enrollment) (projects.go:264-276): clears keyless/blocked,
\* non-blocking send to buffered-1 stateChange, calls poke().
DeliverOnStateChange ==
    /\ pendingOnStateChange
    /\ pendingOnStateChange' = FALSE
    /\ sKeyless' = FALSE
    /\ sBlocked' = FALSE
    /\ sStateChange' = TRUE
    /\ sWake' = TRUE
    /\ UNCHANGED <<activeAcc, stateID, stateGen, projStatus, includePrompts, entryReady,
                   diskChangesLeft, retriesLeft, enqueuedExtra,
                   queue, sentEntries, discardedEntries, pc, sStateID, sGen,
                   sScanAfter, sScanFound, sScanWait, sBackoff, sSleepKind,
                   batch, polPrompts, filteredPrompts, tokenAcc, retiredAcc, nudgePending,
                   badCrossAccountSend, badSendAfterDeselectOrOrgLoss, badContentLeak>>

\* Relay.dropDeselected() called from sweep() (hold.go:143, projectsender.go:279-287).
SweepDropDeselected ==
    /\ activeAcc = "A"
    /\ queue # {}
    /\ ~OwnerRecheck.selected
    /\ discardedEntries' = discardedEntries \cup queue
    /\ queue' = {}
    /\ UNCHANGED <<activeAcc, stateID, stateGen, projStatus, includePrompts, entryReady,
                   diskChangesLeft, retriesLeft, enqueuedExtra, sentEntries,
                   pc, sStateID, sGen, sScanAfter, sScanFound, sScanWait,
                   sBlocked, sKeyless, sBackoff, sWake, sStateChange, sSleepKind,
                   batch, polPrompts, filteredPrompts, tokenAcc, retiredAcc, nudgePending,
                   pendingOnStateChange,
                   badCrossAccountSend, badSendAfterDeselectOrOrgLoss, badContentLeak>>

\* Relay.enqueueProject() pushes MaxEntries and pokes iff !s.blocked (projectsender.go:49-57).
EnqueueNewEntry ==
    /\ AllowEnqueue
    /\ ~enqueuedExtra
    /\ enqueuedExtra' = TRUE
    /\ queue' = queue \cup {MaxEntries}
    /\ sKeyless' = (sKeyless /\ sBlocked)
    /\ sWake' = IF ~sBlocked /\ Break # "noPokeOnEnqueue" THEN TRUE ELSE sWake
    /\ UNCHANGED <<activeAcc, stateID, stateGen, projStatus, includePrompts, entryReady,
                   diskChangesLeft, retriesLeft, sentEntries, discardedEntries,
                   pc, sStateID, sGen, sScanAfter, sScanFound, sScanWait,
                   sBlocked, sBackoff, sStateChange, sSleepKind,
                   batch, polPrompts, filteredPrompts, tokenAcc, retiredAcc, nudgePending,
                   pendingOnStateChange,
                   badCrossAccountSend, badSendAfterDeselectOrOrgLoss, badContentLeak>>

\* Account switches A -> B and B -> A.
AccountSwitchAway ==
    /\ AllowAccountSwitch
    /\ activeAcc = "A"
    /\ diskChangesLeft > 0
    /\ activeAcc' = "B"
    /\ diskChangesLeft' = diskChangesLeft - 1
    /\ UNCHANGED <<stateID, stateGen, projStatus, includePrompts, entryReady,
                   retriesLeft, enqueuedExtra, queue, sentEntries, discardedEntries,
                   pc, sStateID, sGen, sScanAfter, sScanFound, sScanWait,
                   sBlocked, sKeyless, sBackoff, sWake, sStateChange, sSleepKind,
                   batch, polPrompts, filteredPrompts, tokenAcc, retiredAcc, nudgePending,
                   pendingOnStateChange,
                   badCrossAccountSend, badSendAfterDeselectOrOrgLoss, badContentLeak>>

AccountSwitchBack ==
    /\ AllowAccountSwitch
    /\ activeAcc = "B"
    /\ activeAcc' = "A"
    /\ retiredAcc' = IF retiredAcc = "A" THEN "none" ELSE retiredAcc
    /\ UNCHANGED <<stateID, stateGen, projStatus, includePrompts, entryReady,
                   diskChangesLeft, retriesLeft, enqueuedExtra, queue, sentEntries, discardedEntries,
                   pc, sStateID, sGen, sScanAfter, sScanFound, sScanWait,
                   sBlocked, sKeyless, sBackoff, sWake, sStateChange, sSleepKind,
                   batch, polPrompts, filteredPrompts, tokenAcc,
                   nudgePending, pendingOnStateChange,
                   badCrossAccountSend, badSendAfterDeselectOrOrgLoss, badContentLeak>>

\* Nudge refresh finishes as a no-op when enrollment is already gone/refused
\* (daemon/projectrefresh.go:96-99, send.go:91 defer delete(r.nudging, enrollment)).
NudgeDismissWhenGone ==
    /\ nudgePending
    /\ projStatus \in {"deselected", "refused"}
    /\ nudgePending' = FALSE
    /\ UNCHANGED <<activeAcc, stateID, stateGen, projStatus, includePrompts, entryReady,
                   diskChangesLeft, retriesLeft, enqueuedExtra,
                   queue, sentEntries, discardedEntries, pc, sStateID, sGen,
                   sScanAfter, sScanFound, sScanWait, sBlocked, sKeyless, sBackoff,
                   sWake, sStateChange, sSleepKind, batch, polPrompts, filteredPrompts,
                   tokenAcc, retiredAcc, pendingOnStateChange,
                   badCrossAccountSend, badSendAfterDeselectOrOrgLoss, badContentLeak>>

NudgeCommitOrgAccessLost == nudgePending /\ CommitOrgAccessLost

CanWake ==
    \/ (sStateChange /\ Break # "noStateChangeWake")
    \/ (sWake /\ ~sBackoff)
    \/ (AllowTimerWake /\ queue # {})

\* Clean terminal stuttering when sender is idle with no remaining actionable work.
Terminated ==
    /\ pc = "sleeping"
    /\ ~CanWake
    /\ ~pendingOnStateChange
    /\ ~nudgePending
    /\ (~AllowEnqueue \/ enqueuedExtra)
    /\ (queue = {} \/ activeAcc # "A"
        \/ (projStatus = "deselected" /\ OwnerWaits)
        \/ Break # "none")
    /\ UNCHANGED vars

Next ==
    \/ NextBatch
    \/ NextBatchSetKeyless
    \/ ResolvePolicy
    \/ FilterQueued
    \/ FetchToken
    \/ PreSendFence
    \/ HTTP200Sent
    \/ HTTP403OrgNotAccessible
    \/ HTTP401Refused
    \/ HTTPSignInRetired
    \/ WakeByStateChange
    \/ WakeByPoke
    \/ WakeByTimer
    \/ CommitPolicyNarrow
    \/ CommitStateReplaceNarrow
    \/ CommitUnblockProject
    \/ CommitUnblockEntry
    \/ CommitOrgAccessLost
    \/ NudgeDismissWhenGone
    \/ CommitDeselect
    \/ DeliverOnStateChange
    \/ SweepDropDeselected
    \/ EnqueueNewEntry
    \/ AccountSwitchAway
    \/ AccountSwitchBack
    \/ Terminated

Spec == Init /\ [][Next]_vars

\* Fairness for liveness checks (sender loop, OnStateChange delivery, sweep, unblock/nudge).
LiveSpec ==
    /\ Spec
    /\ WF_vars(NextBatch)
    /\ WF_vars(NextBatchSetKeyless)
    /\ WF_vars(ResolvePolicy)
    /\ WF_vars(FilterQueued)
    /\ WF_vars(FetchToken)
    /\ WF_vars(PreSendFence)
    /\ WF_vars(HTTP200Sent)
    /\ WF_vars(WakeByStateChange)
    /\ WF_vars(WakeByPoke)
    /\ WF_vars(WakeByTimer)
    /\ WF_vars(DeliverOnStateChange)
    /\ WF_vars(SweepDropDeselected)
    /\ WF_vars(CommitUnblockProject)
    /\ WF_vars(CommitUnblockEntry)
    /\ WF_vars(EnqueueNewEntry)
    /\ WF_vars(AccountSwitchBack)
    /\ WF_vars(NudgeCommitOrgAccessLost)
    /\ WF_vars(NudgeDismissWhenGone)

\* ---------------------------------------------------------------------------
\* Invariants & Temporal Properties
\* ---------------------------------------------------------------------------
TypeOK ==
    /\ activeAcc \in Accounts
    /\ stateID \in 1..2
    /\ stateGen \in 1..MaxGen
    /\ projStatus \in ProjStatuses
    /\ includePrompts \in BOOLEAN
    /\ entryReady \in [Entries -> EntryStates]
    /\ diskChangesLeft \in 0..MaxChanges
    /\ retriesLeft \in 0..1
    /\ enqueuedExtra \in BOOLEAN
    /\ queue \subseteq Entries
    /\ sentEntries \subseteq Entries
    /\ discardedEntries \subseteq Entries
    /\ pc \in SenderPCs
    /\ sStateID \in 0..2
    /\ sGen \in 0..MaxGen
    /\ sScanAfter \in 0..MaxEntries
    /\ sScanFound \in BOOLEAN
    /\ sScanWait \in BOOLEAN
    /\ sBlocked \in BOOLEAN
    /\ sKeyless \in BOOLEAN
    /\ sBackoff \in BOOLEAN
    /\ sWake \in BOOLEAN
    /\ sStateChange \in BOOLEAN
    /\ sSleepKind \in SleepKinds
    /\ batch \subseteq Entries
    /\ polPrompts \in BOOLEAN
    /\ filteredPrompts \in BOOLEAN
    /\ tokenAcc \in Accounts
    /\ retiredAcc \in Accounts
    /\ nudgePending \in BOOLEAN
    /\ pendingOnStateChange \in BOOLEAN
    /\ badCrossAccountSend \in BOOLEAN
    /\ badSendAfterDeselectOrOrgLoss \in BOOLEAN
    /\ badContentLeak \in BOOLEAN

\* Property 1 (sender): Never passes pre-send fence with mismatched token or inactive lane,
\* and an in-flight SIGN_IN_RETIRED for account A never retires account B's sign-in.
NoCrossAccountSend ==
    /\ ~badCrossAccountSend
    /\ retiredAcc # "B"

\* Property 2 (safety): Once deselected or OrgAccessLost commits before postBatch fence,
\* zero further batches pass the fence.
NoSendAfterDeselectOrOrgLoss == ~badSendAfterDeselectOrOrgLoss

\* Property 3 (safety): If policy narrows between filterQueued and postBatch fence,
\* generation/StateID check aborts send so wider-filtered data never passes the fence.
NoContentLeakOnPolicyNarrowing == ~badContentLeak

\* Fail closed: while another profile may still hold A's enrollment, a project
\* missing from A's active profile keeps its queue.
KeepsQueueWhileOwnerUnknown ==
    (OtherProfile = "sameAccountUnknown" /\ projStatus = "deselected") => discardedEntries = {}

\* Property 2 (liveness): Once deselected or OrgAccessLost commits while account A is active,
\* all queued entries are eventually discarded.
DeselectedOrRefusedEventuallyDiscarded ==
    []((projStatus \in {"deselected", "refused"} /\ activeAcc = "A") => <>(queue = {} \/ activeAcc # "A"))

\* Property 5 (liveness): Eligible queued entries are never permanently stranded after
\* project unblocks or policy refreshes (scanAfter cursor + buffered-1 stateChange/wake).
NoStrandedEntries ==
    []((projStatus = "active" /\ activeAcc = "A" /\ (\A e \in Entries : entryReady[e] = "send")
        /\ (~AllowEnqueue \/ enqueuedExtra))
       => <>(queue = {} \/ projStatus # "active" \/ activeAcc # "A"))

=============================================================================
