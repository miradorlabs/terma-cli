-------------------------- MODULE RoutingStateCAS --------------------------
(*
 * Formal model of terma-cli's multi-writer routing state CAS at sync commit
 * c4832d89fdb67a8bb1509382e79fa69b8a7fc808, plus the Finding 2 fix (setup pins the
 * baseline ConsentGeneration):
 *   - internal/routing/state.go             (State.check, Select, Deselect, ApplyRefresh,
 *                                            ApplyOrgAccessLost, Project.Epoch, Refusals, StateAt)
 *   - internal/routing/store.go             (Update, Create, Replace, ReplaceCorrupt, Delete,
 *                                            Expect, ExpectConsent, consentFingerprint,
 *                                            Generation, ConsentGeneration, StateID)
 *   - internal/cli/setup_commit.go          (commitRoutingStateLocked, verifyActiveLane,
 *                                            checkSetupBaseline, upsertProject, 3-try retry loop)
 *   - internal/cli/setup_projects.go        (loadSetupBaseline)
 *   - internal/relay/daemon/projectrefresh.go (refreshProject, epochs snapshot,
 *                                              ApplyOrgAccessLost, ApplyRefresh)
 *)
EXTENDS Integers, Sequences, FiniteSets

CONSTANTS
    InitMode,                 \* "alice_p1" | "alice_p2" | "bob_p2" | "corrupt" | "empty" | "chart"
    SetupAccount,             \* Account running setup ("A")
    SetupTargetProj,          \* Project ID setup wants ("p1")
    SetupTargetPersonal,      \* BOOLEAN: whether target is personal
    SetupTargetRev,           \* Policy revision setup fetched (1..3)
    AllowDaemonRefresh,       \* Allow daemon refreshProject (policy + failures + OrgAccessLost)
    AllowBackwardsRev,        \* Allow server to hand daemon/setup a backwards policy revision
    AllowBadPolicyPayload,    \* Allow server to hand daemon a global-non-personal or wrong-owner policy
    AllowPeerConsent,         \* Allow concurrent Update(ExpectConsent) Select/Deselect on same StateID
    AllowAccountSwitch,       \* Allow concurrent sign-in switch and/or Account B Replace
    AllowTeardown,            \* Allow concurrent Delete / DeleteCorrupt
    MaxPeerOps,               \* Bound on peer consent/switch/teardown operations
    Break                     \* "none" or a vacuity break name from breaks.tsv

Accounts == {"A", "B"}
Projects == {"p1", "p2"}
Orgs == {"org1", "org2"}
ProjOrg(p) == IF p = "p1" THEN "org1" ELSE "org1"  \* Both in org1 so ApplyOrgAccessLost tests org siblings!

MaxEnrID == 8
MaxStateID == 6
MaxGen == 10
MaxRev == 3
MaxEpoch == 6

\* Project record:
\* [enr: 1..MaxEnrID, proj: Projects, org: Orgs, personal: BOOLEAN,
\*  epoch: 0..MaxEpoch, rev: 1..MaxRev, global: BOOLEAN, policyOwner: Projects,
\*  refusals: 0..2, signInNeeded: BOOLEAN]

MkProj(enr, proj, personal, epoch, rev, global, policyOwner, refusals, signInNeeded) == [
    enr          |-> enr,
    proj         |-> proj,
    org          |-> ProjOrg(proj),
    personal     |-> personal,
    epoch        |-> epoch,
    rev          |-> rev,
    global       |-> global,
    policyOwner  |-> policyOwner,
    refusals     |-> refusals,
    signInNeeded |-> signInNeeded
]

\* Enrollments of accounts whose state was replaced (routing/state.go, State.Departed),
\* reduced to what identifies a project here.
NoDepartures == [a \in Accounts |-> {}]

DeparturesTo(st, acct) ==
    [a \in Accounts |->
        IF a = acct THEN {}
        ELSE IF a = st.account THEN
            {[enr |-> st.projects[i].enr, proj |-> st.projects[i].proj, personal |-> st.projects[i].personal,
              epoch |-> st.projects[i].epoch, rev |-> st.projects[i].rev] : i \in 1..Len(st.projects)}
        ELSE st.departed[a]]

\* Select in a replacing state (routing/state.go, State.enrollmentFor): the returning account's
\* own enrollment one epoch on, or the fresh one t carries. Select refuses an older policy.
NextEpoch(e) == IF e < MaxEpoch THEN e + 1 ELSE e

Mine(st, acct, t) == {d \in st.departed[acct] : d.proj = t.proj /\ d.personal = t.personal}

MayReturn(st, acct, t) ==
    Break = "noRevCheckOnReturn" \/ \A d \in Mine(st, acct, t) : t.rev >= d.rev

Returned(st, acct, t) ==
    IF Mine(st, acct, t) = {} THEN t
    ELSE LET d == CHOOSE d \in Mine(st, acct, t) : TRUE
         IN [t EXCEPT !.enr = d.enr, !.epoch = IF Break = "sameEpochOnReturn" THEN d.epoch ELSE NextEpoch(d.epoch)]

\* Routing State record (routing/state.go:25-34):
MkState(departed, sid, gen, cgen, acct, projs) == [
    departed   |-> departed,
    stateID    |-> sid,
    gen        |-> gen,
    consentGen |-> cgen,
    account    |-> acct,
    projects   |-> projs
]

EmptyState == MkState(NoDepartures, 0, 0, 0, "none", <<>>)

\* consentFingerprint (routing/store.go:262-274):
ConsentFP(projs) ==
    [i \in 1..Len(projs) |-> [
        enr      |-> projs[i].enr,
        org      |-> projs[i].org,
        proj     |-> projs[i].proj,
        personal |-> projs[i].personal
    ]]

\* State.check() (routing/state.go:257-276):
UniqueEnrs(projs) ==
    \A i, j \in 1..Len(projs) : i # j => projs[i].enr # projs[j].enr

PersonalLast(projs) ==
    \A i \in 1..Len(projs) : projs[i].personal => i = Len(projs)

NonPersonalNotGlobal(projs) ==
    \A i \in 1..Len(projs) : projs[i].global => projs[i].personal

PolicyOwned(projs) ==
    \A i \in 1..Len(projs) : projs[i].policyOwner = projs[i].proj

StateCheckValid(st) ==
    /\ st.account \in Accounts
    /\ UniqueEnrs(st.projects)
    /\ (Break = "noPersonalLast" \/ PersonalLast(st.projects))
    /\ (Break = "noGlobalSanitize" \/ NonPersonalNotGlobal(st.projects))
    /\ (Break = "noPolicyOwnershipCheck" \/ PolicyOwned(st.projects))

\* Exact State.check() invariant (always checks ALL four rules, regardless of Break):
TrueStateCheck(st) ==
    /\ st.account \in Accounts
    /\ UniqueEnrs(st.projects)
    /\ PersonalLast(st.projects)
    /\ NonPersonalNotGlobal(st.projects)
    /\ PolicyOwned(st.projects)

\* State.Select helper (routing/state.go:215-241):
CanSelect(projs, t) ==
    /\ (Break = "noPolicyOwnershipCheck" \/ t.policyOwner = t.proj)
    /\ (Break = "noGlobalSanitize" \/ ~(t.global /\ ~t.personal))
    /\ ~\E i \in 1..Len(projs) : projs[i].proj = t.proj
    /\ ~(t.personal /\ \E i \in 1..Len(projs) : projs[i].personal)

InsertSelected(projs, t) ==
    IF Break = "noPersonalLast" THEN
        Append(projs, t)
    ELSE IF t.personal \/ Len(projs) = 0 \/ ~projs[Len(projs)].personal THEN
        Append(projs, t)
    ELSE
        SubSeq(projs, 1, Len(projs) - 1) \o <<t, projs[Len(projs)]>>

\* State.Deselect helper (routing/state.go:243-251):
RemoveEnr(projs, enrID) ==
    SelectSeq(projs, LAMBDA x : x.enr # enrID)

\* sanitizeProjectPolicy (routing/state.go:115-120):
SanitizeGlobal(global, personal) ==
    IF Break = "noGlobalSanitize" THEN global
    ELSE IF global /\ ~personal THEN FALSE
    ELSE global

\* sameSingleProject (cli/setup_commit.go:126-129):
SameSingleProject(st, proj) ==
    Len(st.projects) = 1 /\ st.projects[1].proj = proj

\* Find index of enrollment or project in sequence (0 if absent):
IndexOfEnr(projs, enrID) ==
    IF \E i \in 1..Len(projs) : projs[i].enr = enrID
    THEN CHOOSE i \in 1..Len(projs) : projs[i].enr = enrID
    ELSE 0

IndexOfProj(projs, proj) ==
    IF \E i \in 1..Len(projs) : projs[i].proj = proj
    THEN CHOOSE i \in 1..Len(projs) : projs[i].proj = proj
    ELSE 0

IndexOfPersonal(projs) ==
    IF \E i \in 1..Len(projs) : projs[i].personal
    THEN CHOOSE i \in 1..Len(projs) : projs[i].personal
    ELSE 0

VARIABLES
    diskStatus,        \* "ok" | "absent" | "corrupt"
    disk,              \* Routing State on disk (EmptyState when absent/corrupt)
    liveLane,          \* Active profile lane in config/credentials ("A" | "B")
    nextStateID,       \* Allocator for fresh random StateID (store.go:233)
    nextEnrID,         \* Allocator for fresh random EnrollmentID (state.go:278)

    \* Setup actor (cli/setup_projects.go + cli/setup_commit.go):
    setupPC,           \* "init" | "baseline_ready" | "loaded_existing" | "done"
    setupTry,          \* 0..3 retry counter (setup_commit.go:58)
    bFound,            \* setupBaseline.found
    bCorrupt,          \* setupBaseline.loadErr # nil
    bSameAccount,      \* setupBaseline.sameAccount
    bState,            \* setupBaseline.state
    bHasExpectPrev,    \* setupBaseline.expectPrev # nil
    preEnrID,          \* preFetchTarget enrollment ID (0 if !hadPre)
    preEpoch,          \* preFetchTarget epoch
    hadPre,            \* preFetchTarget ok
    existingStatus,    \* Snapshot loaded at setup_commit.go:62 ("ok"|"absent"|"corrupt")
    existingState,     \* Snapshot loaded at setup_commit.go:62
    setupResult,       \* "pending" | "ok" | "err"

    \* Daemon projectrefresh actor (relay/daemon/projectrefresh.go):
    daemonPC,          \* "idle" | "fetched" | "done"
    dAccount,          \* st.Account snapshotted at refreshProject:200
    dEnrID,            \* t.EnrollmentID snapshotted at refreshProject:201
    dProj,             \* t.ProjectID snapshotted
    dEpoch,            \* t.Epoch snapshotted
    dOrgEpochs,        \* [1..MaxEnrID -> -1..MaxEpoch] org sibling epochs snapshot (line 202-207)

    \* Peer concurrency bound:
    peerOps,           \* 0..MaxPeerOps

    \* Ghost / audit variables:
    hwEpoch,           \* [1..MaxEnrID -> -1..MaxEpoch]: high-water epoch per enrollment ID
    hwRev,             \* [1..MaxEnrID -> 0..MaxRev]: high-water policy revision per enrollment ID
    peerConsentDone,   \* BOOLEAN: TRUE if a peer consent Select/Deselect committed after setup baseline
    badAccountClobber, \* Ghost: TRUE if setup or daemon clobbered another account's state
    badLostConsent,    \* Ghost: TRUE if setup overwrote a concurrent consent change on same StateID
    badStaleEpochWrite \* Ghost: TRUE if stale-epoch refresh/OrgAccessLost mutated a newer epoch/re-enrolled project

vars == <<
    diskStatus, disk, liveLane, nextStateID, nextEnrID,
    setupPC, setupTry, bFound, bCorrupt, bSameAccount, bState, bHasExpectPrev,
    preEnrID, preEpoch, hadPre, existingStatus, existingState, setupResult,
    daemonPC, dAccount, dEnrID, dProj, dEpoch, dOrgEpochs,
    peerOps, hwEpoch, hwRev, peerConsentDone,
    badAccountClobber, badLostConsent, badStaleEpochWrite
>>

InitDiskStatus ==
    CASE InitMode = "corrupt" -> "corrupt"
      [] InitMode = "empty"   -> "absent"
      [] OTHER                -> "ok"

InitDisk ==
    CASE InitMode = "alice_p1" ->
            MkState(NoDepartures, 1, 1, 1, "A", <<MkProj(1, "p1", TRUE, 0, 1, TRUE, "p1", 0, FALSE)>>)
      [] InitMode = "alice_p2" ->
            MkState(NoDepartures, 1, 1, 1, "A", <<MkProj(1, "p2", FALSE, 0, 1, FALSE, "p2", 0, FALSE)>>)
      [] InitMode = "bob_p2" ->
            MkState(NoDepartures, 1, 1, 1, "B", <<MkProj(1, "p2", TRUE, 0, 1, TRUE, "p2", 0, FALSE)>>)
      [] InitMode = "chart" ->
            MkState(NoDepartures, 1, 1, 1, "A", <<MkProj(1, "p1", TRUE, 0, 1, TRUE, "p1", 0, FALSE)>>)
      [] OTHER ->
            EmptyState

NoOrgEpochs == [e \in 1..MaxEnrID |-> -1]

InitHWEpoch ==
    [e \in 1..MaxEnrID |->
        IF InitDiskStatus = "ok" /\ IndexOfEnr(InitDisk.projects, e) > 0
        THEN InitDisk.projects[IndexOfEnr(InitDisk.projects, e)].epoch
        ELSE -1]

InitHWRev ==
    [e \in 1..MaxEnrID |->
        IF InitDiskStatus = "ok" /\ IndexOfEnr(InitDisk.projects, e) > 0
        THEN InitDisk.projects[IndexOfEnr(InitDisk.projects, e)].rev
        ELSE 0]

RecordHW(projs) ==
    /\ hwEpoch' = [e \in 1..MaxEnrID |->
           LET idx == IndexOfEnr(projs, e)
           IN IF idx > 0 /\ projs[idx].epoch > hwEpoch[e] THEN projs[idx].epoch ELSE hwEpoch[e]]
    /\ hwRev' = [e \in 1..MaxEnrID |->
           LET idx == IndexOfEnr(projs, e)
           IN IF idx > 0 /\ projs[idx].rev > hwRev[e] THEN projs[idx].rev ELSE hwRev[e]]

\* A replaced account's enrollments may only return past the epoch they left at.
RecordReplace(projs, departed) ==
    LET left == UNION {departed[a] : a \in Accounts}
    IN /\ hwEpoch' = [e \in 1..MaxEnrID |->
              LET idx == IndexOfEnr(projs, e)
                  gone == {NextEpoch(d.epoch) : d \in {x \in left : x.enr = e}}
                  seen == {hwEpoch[e]} \cup gone \cup (IF idx > 0 THEN {projs[idx].epoch} ELSE {})
              IN CHOOSE m \in seen : \A x \in seen : x <= m]
       /\ hwRev' = [e \in 1..MaxEnrID |->
              LET idx == IndexOfEnr(projs, e)
              IN IF idx > 0 /\ projs[idx].rev > hwRev[e] THEN projs[idx].rev ELSE hwRev[e]]

TypeOK ==
    /\ diskStatus \in {"ok", "absent", "corrupt"}
    /\ liveLane \in Accounts
    /\ nextStateID \in 1..(MaxStateID + 1)
    /\ nextEnrID \in 1..(MaxEnrID + 1)
    /\ setupPC \in {"init", "baseline_ready", "loaded_existing", "done"}
    /\ setupTry \in 0..3
    /\ bFound \in BOOLEAN
    /\ bCorrupt \in BOOLEAN
    /\ bSameAccount \in BOOLEAN
    /\ bHasExpectPrev \in BOOLEAN
    /\ preEnrID \in 0..MaxEnrID
    /\ preEpoch \in 0..MaxEpoch
    /\ hadPre \in BOOLEAN
    /\ existingStatus \in {"ok", "absent", "corrupt"}
    /\ setupResult \in {"pending", "ok", "err"}
    /\ daemonPC \in {"idle", "fetched", "done"}
    /\ dAccount \in Accounts \cup {"none"}
    /\ dEnrID \in 0..MaxEnrID
    /\ dProj \in Projects \cup {"none"}
    /\ dEpoch \in 0..MaxEpoch
    /\ peerOps \in 0..MaxPeerOps
    /\ peerConsentDone \in BOOLEAN
    /\ badAccountClobber \in BOOLEAN
    /\ badLostConsent \in BOOLEAN
    /\ badStaleEpochWrite \in BOOLEAN

Init ==
    /\ diskStatus = InitDiskStatus
    /\ disk = InitDisk
    /\ liveLane = SetupAccount
    /\ nextStateID = IF InitDiskStatus = "ok" THEN 2 ELSE 1
    /\ nextEnrID = IF InitDiskStatus = "ok" THEN 2 ELSE 1
    /\ setupPC = "init"
    /\ setupTry = 0
    /\ bFound = FALSE
    /\ bCorrupt = FALSE
    /\ bSameAccount = FALSE
    /\ bState = EmptyState
    /\ bHasExpectPrev = FALSE
    /\ preEnrID = 0
    /\ preEpoch = 0
    /\ hadPre = FALSE
    /\ existingStatus = "absent"
    /\ existingState = EmptyState
    /\ setupResult = "pending"
    /\ daemonPC = IF AllowDaemonRefresh THEN "idle" ELSE "done"
    /\ dAccount = "none"
    /\ dEnrID = 0
    /\ dProj = "none"
    /\ dEpoch = 0
    /\ dOrgEpochs = NoOrgEpochs
    /\ peerOps = 0
    /\ hwEpoch = InitHWEpoch
    /\ hwRev = InitHWRev
    /\ peerConsentDone = FALSE
    /\ badAccountClobber = FALSE
    /\ badLostConsent = FALSE
    /\ badStaleEpochWrite = FALSE

\* ---------------------------------------------------------------------------
\* Setup actions: setup_projects.go (loadSetupBaseline) + setup_commit.go
\* ---------------------------------------------------------------------------

\* loadSetupBaseline + preFetchTarget (setup_projects.go:84-96, setup_commit.go:50, 113-124).
SetupLoadBaseline ==
    /\ setupPC = "init"
    /\ LET found == diskStatus = "ok"
           corrupt == diskStatus = "corrupt"
           sameAcct == found /\ disk.account = SetupAccount
           idx == IF sameAcct THEN IndexOfProj(disk.projects, SetupTargetProj) ELSE 0
           matchPre == idx > 0 /\ disk.projects[idx].personal = SetupTargetPersonal
       IN /\ bFound' = found
          /\ bCorrupt' = corrupt
          /\ bSameAccount' = sameAcct
          /\ bState' = IF found THEN disk ELSE EmptyState
          /\ bHasExpectPrev' = found
          /\ preEnrID' = IF matchPre THEN disk.projects[idx].enr ELSE 0
          /\ preEpoch' = IF matchPre THEN disk.projects[idx].epoch ELSE 0
          /\ hadPre' = matchPre
          /\ setupPC' = "baseline_ready"
    /\ UNCHANGED <<diskStatus, disk, liveLane, nextStateID, nextEnrID,
                   setupTry, existingStatus, existingState, setupResult,
                   daemonPC, dAccount, dEnrID, dProj, dEpoch, dOrgEpochs,
                   peerOps, hwEpoch, hwRev, peerConsentDone,
                   badAccountClobber, badLostConsent, badStaleEpochWrite>>

\* commitRoutingStateLocked loop top: verifyActiveLane + unlocked routing.Load
\* (setup_commit.go:58-62).
SetupLoopRead ==
    /\ setupPC = "baseline_ready"
    /\ IF setupTry >= 3 THEN
           /\ setupPC' = "done"
           /\ setupResult' = "err"
           /\ UNCHANGED <<setupTry, existingStatus, existingState>>
       ELSE IF Break # "noVerifyActiveLane" /\ liveLane # SetupAccount THEN
           /\ setupPC' = "done"
           /\ setupResult' = "err"
           /\ UNCHANGED <<setupTry, existingStatus, existingState>>
       ELSE
           /\ setupTry' = setupTry + 1
           /\ existingStatus' = diskStatus
           /\ existingState' = disk
           /\ setupPC' = "loaded_existing"
           /\ UNCHANGED setupResult
    /\ UNCHANGED <<diskStatus, disk, liveLane, nextStateID, nextEnrID,
                   bFound, bCorrupt, bSameAccount, bState, bHasExpectPrev,
                   preEnrID, preEpoch, hadPre, daemonPC, dAccount, dEnrID,
                   dProj, dEpoch, dOrgEpochs, peerOps, hwEpoch, hwRev,
                   peerConsentDone, badAccountClobber, badLostConsent,
                   badStaleEpochWrite>>

SetupTargetProject(enr) ==
    MkProj(enr, SetupTargetProj, SetupTargetPersonal, 0, SetupTargetRev,
           SetupTargetPersonal, SetupTargetProj, 0, FALSE)

\* Helper: applyFresh(s) under lock (setup_commit.go:51-57) + writeFresh (store.go:232-250).
SetupLaneOK == (Break = "noVerifyActiveLane" \/ liveLane = SetupAccount)

\* Check whether Setup's write clobbers another account or a concurrent consent change.
IsAccountClobberBySetup ==
    \/ liveLane # SetupAccount
    \/ (diskStatus = "ok" /\ disk.account # SetupAccount
        /\ (~bHasExpectPrev \/ disk.account # bState.account \/ disk.stateID # bState.stateID))

IsConsentClobberBySetup ==
    /\ peerConsentDone
    /\ bFound /\ bSameAccount
    /\ diskStatus = "ok"
    /\ disk.account = SetupAccount
    /\ disk.stateID = bState.stateID
    /\ disk.consentGen > bState.consentGen

\* commitRoutingStateLocked branch execution under flock.Locked (setup_commit.go:63-109).
SetupTryCommit ==
    /\ setupPC = "loaded_existing"
    /\ nextStateID <= MaxStateID
    /\ nextEnrID <= MaxEnrID
    /\ CASE
       \* Branch 1: existingStatus = "corrupt" -> ReplaceCorrupt (setup_commit.go:64-72)
       existingStatus = "corrupt" ->
           IF ~bCorrupt THEN
               /\ setupPC' = "done" /\ setupResult' = "err"
               /\ UNCHANGED <<diskStatus, disk, nextStateID, nextEnrID, hwEpoch, hwRev, badAccountClobber, badLostConsent>>
           ELSE IF diskStatus # "corrupt" THEN
               \* ErrStateExists or ErrNoState -> retry (line 69-70)
               /\ setupPC' = "baseline_ready"
               /\ UNCHANGED <<diskStatus, disk, nextStateID, nextEnrID, setupResult, hwEpoch, hwRev, badAccountClobber, badLostConsent>>
           ELSE IF ~SetupLaneOK THEN
               /\ setupPC' = "done" /\ setupResult' = "err"
               /\ UNCHANGED <<diskStatus, disk, nextStateID, nextEnrID, hwEpoch, hwRev, badAccountClobber, badLostConsent>>
           ELSE
               LET newProjs == <<SetupTargetProject(nextEnrID)>>
                   newSt == MkState(NoDepartures, nextStateID, 1, 1, SetupAccount, newProjs)
               IN /\ diskStatus' = "ok"
                  /\ disk' = newSt
                  /\ nextStateID' = nextStateID + 1
                  /\ nextEnrID' = nextEnrID + 1
                  /\ RecordHW(newProjs)
                  /\ badAccountClobber' = (badAccountClobber \/ IsAccountClobberBySetup)
                  /\ badLostConsent' = (badLostConsent \/ IsConsentClobberBySetup)
                  /\ setupPC' = "done" /\ setupResult' = "ok"

       \* Branch 2: existingStatus = "absent" -> Create (setup_commit.go:73-81)
       [] existingStatus = "absent" ->
           IF bFound /\ ~bCorrupt /\ bSameAccount THEN
               /\ setupPC' = "done" /\ setupResult' = "err"
               /\ UNCHANGED <<diskStatus, disk, nextStateID, nextEnrID, hwEpoch, hwRev, badAccountClobber, badLostConsent>>
           ELSE IF diskStatus = "ok" THEN
               \* ErrStateExists -> retry (line 78-79)
               /\ setupPC' = "baseline_ready"
               /\ UNCHANGED <<diskStatus, disk, nextStateID, nextEnrID, setupResult, hwEpoch, hwRev, badAccountClobber, badLostConsent>>
           ELSE IF diskStatus = "corrupt" \/ ~SetupLaneOK THEN
               /\ setupPC' = "done" /\ setupResult' = "err"
               /\ UNCHANGED <<diskStatus, disk, nextStateID, nextEnrID, hwEpoch, hwRev, badAccountClobber, badLostConsent>>
           ELSE
               LET newProjs == <<SetupTargetProject(nextEnrID)>>
                   newSt == MkState(NoDepartures, nextStateID, 1, 1, SetupAccount, newProjs)
               IN /\ diskStatus' = "ok"
                  /\ disk' = newSt
                  /\ nextStateID' = nextStateID + 1
                  /\ nextEnrID' = nextEnrID + 1
                  /\ RecordHW(newProjs)
                  /\ badAccountClobber' = (badAccountClobber \/ IsAccountClobberBySetup)
                  /\ badLostConsent' = (badLostConsent \/ IsConsentClobberBySetup)
                  /\ setupPC' = "done" /\ setupResult' = "ok"

       \* Branch 3: existingState.account # SetupAccount -> Replace(b.expectPrev) (setup_commit.go:82-87)
       [] existingState.account # SetupAccount ->
           IF Break # "noAccountExpectOnSetup"
              /\ (~bHasExpectPrev \/ existingState.account # bState.account \/ existingState.stateID # bState.stateID) THEN
               /\ setupPC' = "done" /\ setupResult' = "err"
               /\ UNCHANGED <<diskStatus, disk, nextStateID, nextEnrID, hwEpoch, hwRev, badAccountClobber, badLostConsent>>
           ELSE IF diskStatus # "ok"
                   \/ (Break # "noAccountExpectOnSetup" /\ (disk.account # bState.account \/ disk.stateID # bState.stateID))
                   \/ ~SetupLaneOK
                   \/ ~MayReturn(disk, SetupAccount, SetupTargetProject(nextEnrID)) THEN
               /\ setupPC' = "done" /\ setupResult' = "err"
               /\ UNCHANGED <<diskStatus, disk, nextStateID, nextEnrID, hwEpoch, hwRev, badAccountClobber, badLostConsent>>
           ELSE
               LET newProjs == <<Returned(disk, SetupAccount, SetupTargetProject(nextEnrID))>>
                   newSt == MkState(DeparturesTo(disk, SetupAccount), nextStateID, disk.gen + 1, disk.consentGen + 1, SetupAccount, newProjs)
               IN /\ diskStatus' = "ok"
                  /\ disk' = newSt
                  /\ nextStateID' = nextStateID + 1
                  /\ nextEnrID' = nextEnrID + 1
                  /\ RecordReplace(newProjs, disk'.departed)
                  /\ badAccountClobber' = (badAccountClobber \/ IsAccountClobberBySetup)
                  /\ badLostConsent' = (badLostConsent \/ IsConsentClobberBySetup)
                  /\ setupPC' = "done" /\ setupResult' = "ok"

       \* Branch 4: StateID or ConsentGeneration changed since baseline (setup_commit.go:88-89)
       [] ~bHasExpectPrev \/ existingState.stateID # bState.stateID
          \/ (Break # "noBaselineConsentPin" /\ existingState.consentGen # bState.consentGen) ->
           /\ setupPC' = "done" /\ setupResult' = "err"
           /\ UNCHANGED <<diskStatus, disk, nextStateID, nextEnrID, hwEpoch, hwRev, badAccountClobber, badLostConsent>>

       \* Branch 5: !sameSingleProject -> Replace(existing.Expect()) (setup_commit.go:90-96)
       [] ~SameSingleProject(existingState, SetupTargetProj) ->
           IF diskStatus # "ok" \/ disk.account # SetupAccount THEN
               /\ setupPC' = "done" /\ setupResult' = "err"
               /\ UNCHANGED <<diskStatus, disk, nextStateID, nextEnrID, hwEpoch, hwRev, badAccountClobber, badLostConsent>>
           ELSE IF disk.stateID # existingState.stateID \/ disk.gen # existingState.gen THEN
               \* ErrStaleGeneration -> retry (line 93-94)
               /\ setupPC' = "baseline_ready"
               /\ UNCHANGED <<diskStatus, disk, nextStateID, nextEnrID, setupResult, hwEpoch, hwRev, badAccountClobber, badLostConsent>>
           ELSE IF ~SetupLaneOK THEN
               /\ setupPC' = "done" /\ setupResult' = "err"
               /\ UNCHANGED <<diskStatus, disk, nextStateID, nextEnrID, hwEpoch, hwRev, badAccountClobber, badLostConsent>>
           ELSE
               LET newProjs == <<Returned(disk, SetupAccount, SetupTargetProject(nextEnrID))>>
                   newSt == MkState(DeparturesTo(disk, SetupAccount), nextStateID, disk.gen + 1, disk.consentGen + 1, SetupAccount, newProjs)
               IN /\ diskStatus' = "ok"
                  /\ disk' = newSt
                  /\ nextStateID' = nextStateID + 1
                  /\ nextEnrID' = nextEnrID + 1
                  /\ RecordHW(newProjs)
                  /\ badAccountClobber' = (badAccountClobber \/ IsAccountClobberBySetup)
                  /\ badLostConsent' = (badLostConsent \/ IsConsentClobberBySetup)
                  /\ setupPC' = "done" /\ setupResult' = "ok"

       \* Branch 6 (default): Update(b.state.ExpectConsent(), upsertProject) (setup_commit.go:97-108, 131-161)
       [] OTHER ->
           LET wantCGen == IF Break = "noBaselineConsentPin" THEN existingState.consentGen ELSE bState.consentGen
               wantSID  == IF Break = "noBaselineConsentPin" THEN existingState.stateID ELSE bState.stateID
               staleCAS == disk.stateID # wantSID
                           \/ (Break # "noExpectConsent" /\ disk.consentGen # wantCGen)
           IN IF diskStatus # "ok" \/ disk.account # SetupAccount THEN
                  /\ setupPC' = "done" /\ setupResult' = "err"
                  /\ UNCHANGED <<diskStatus, disk, nextStateID, nextEnrID, hwEpoch, hwRev, badAccountClobber, badLostConsent>>
              ELSE IF staleCAS THEN
                  \* ErrStaleGeneration -> retry (line 104-105)
                  /\ setupPC' = "baseline_ready"
                  /\ UNCHANGED <<diskStatus, disk, nextStateID, nextEnrID, setupResult, hwEpoch, hwRev, badAccountClobber, badLostConsent>>
              ELSE IF ~SetupLaneOK THEN
                  /\ setupPC' = "done" /\ setupResult' = "err"
                  /\ UNCHANGED <<diskStatus, disk, nextStateID, nextEnrID, hwEpoch, hwRev, badAccountClobber, badLostConsent>>
              ELSE
                  \* upsertProject (setup_commit.go:131-161)
                  LET idx == IndexOfProj(disk.projects, SetupTargetProj)
                  IN IF idx > 0 /\ disk.projects[idx].personal = SetupTargetPersonal THEN
                         LET cur == disk.projects[idx]
                         IN IF ~hadPre \/ cur.enr # preEnrID THEN
                                \* Already re-enrolled -> no-op (line 135-137)
                                /\ setupPC' = "done" /\ setupResult' = "ok"
                                /\ UNCHANGED <<diskStatus, disk, nextStateID, nextEnrID, hwEpoch, hwRev, badAccountClobber, badLostConsent>>
                            ELSE IF cur.epoch # preEpoch THEN
                                \* Stale epoch -> ApplyRefresh returns (false, nil), no-op (state.go:124)
                                /\ setupPC' = "done" /\ setupResult' = "ok"
                                /\ UNCHANGED <<diskStatus, disk, nextStateID, nextEnrID, hwEpoch, hwRev, badAccountClobber, badLostConsent>>
                            ELSE IF Break # "noRevCheckOnRefresh" /\ SetupTargetRev < cur.rev THEN
                                \* Backwards policy revision -> error (state.go:130)
                                /\ setupPC' = "done" /\ setupResult' = "err"
                                /\ UNCHANGED <<diskStatus, disk, nextStateID, nextEnrID, hwEpoch, hwRev, badAccountClobber, badLostConsent>>
                            ELSE
                                \* ApplyRefresh succeeds (state.go:133-135), Gen++ only (ConsentGen unchanged!)
                                LET upd == [cur EXCEPT
                                        !.rev = SetupTargetRev,
                                        !.global = SanitizeGlobal(SetupTargetPersonal, cur.personal),
                                        !.refusals = 0,
                                        !.signInNeeded = FALSE,
                                        !.epoch = cur.epoch + 1]
                                    newProjs == [disk.projects EXCEPT ![idx] = upd]
                                    newSt == MkState(disk.departed, disk.stateID, disk.gen + 1, disk.consentGen, disk.account, newProjs)
                                IN /\ disk' = newSt
                                   /\ RecordHW(newProjs)
                                   /\ badAccountClobber' = (badAccountClobber \/ IsAccountClobberBySetup)
                                   /\ setupPC' = "done" /\ setupResult' = "ok"
                                   /\ UNCHANGED <<diskStatus, nextStateID, nextEnrID, badLostConsent>>
                     ELSE
                         \* Project missing or Personal flag changed: Deselect conflicting + Select(target)
                         LET afterProj == IF idx > 0 THEN RemoveEnr(disk.projects, disk.projects[idx].enr) ELSE disk.projects
                             pIdx == IF SetupTargetPersonal THEN IndexOfPersonal(afterProj) ELSE 0
                             afterPers == IF pIdx > 0 THEN RemoveEnr(afterProj, afterProj[pIdx].enr) ELSE afterProj
                             newT == SetupTargetProject(nextEnrID)
                             newProjs == InsertSelected(afterPers, newT)
                             consentChanged == ConsentFP(newProjs) # ConsentFP(disk.projects)
                             newCGen == IF consentChanged THEN disk.consentGen + 1 ELSE disk.consentGen
                             newSt == MkState(disk.departed, disk.stateID, disk.gen + 1, newCGen, disk.account, newProjs)
                         IN IF CanSelect(afterPers, newT) /\ StateCheckValid(newSt) THEN
                                /\ disk' = newSt
                                /\ nextEnrID' = nextEnrID + 1
                                /\ RecordHW(newProjs)
                                /\ badAccountClobber' = (badAccountClobber \/ IsAccountClobberBySetup)
                                /\ badLostConsent' = (badLostConsent \/ IsConsentClobberBySetup)
                                /\ setupPC' = "done" /\ setupResult' = "ok"
                                /\ UNCHANGED <<diskStatus, nextStateID>>
                            ELSE
                                /\ setupPC' = "done" /\ setupResult' = "err"
                                /\ UNCHANGED <<diskStatus, disk, nextStateID, nextEnrID, hwEpoch, hwRev, badAccountClobber, badLostConsent>>
    /\ UNCHANGED <<liveLane, setupTry, bFound, bCorrupt, bSameAccount, bState,
                   bHasExpectPrev, preEnrID, preEpoch, hadPre, existingStatus,
                   existingState, daemonPC, dAccount, dEnrID, dProj, dEpoch,
                   dOrgEpochs, peerOps, peerConsentDone, badStaleEpochWrite>>

\* ---------------------------------------------------------------------------
\* Daemon projectrefresh actions (relay/daemon/projectrefresh.go:199-248)
\* ---------------------------------------------------------------------------

\* refreshProject snapshots committed project + org sibling epochs before network fetch
\* (projectrefresh.go:130-140, 200-208).
DaemonSnapshot(idx) ==
    /\ AllowDaemonRefresh
    /\ daemonPC = "idle"
    /\ diskStatus = "ok"
    /\ disk.account = liveLane
    /\ idx \in 1..Len(disk.projects)
    /\ LET t == disk.projects[idx]
           epMap == [e \in 1..MaxEnrID |->
               LET j == IndexOfEnr(disk.projects, e)
               IN IF j > 0 /\ disk.projects[j].org = t.org THEN disk.projects[j].epoch ELSE -1]
       IN /\ dAccount' = disk.account
          /\ dEnrID' = t.enr
          /\ dProj' = t.proj
          /\ dEpoch' = t.epoch
          /\ dOrgEpochs' = epMap
          /\ daemonPC' = "fetched"
    /\ UNCHANGED <<diskStatus, disk, liveLane, nextStateID, nextEnrID,
                   setupPC, setupTry, bFound, bCorrupt, bSameAccount, bState,
                   bHasExpectPrev, preEnrID, preEpoch, hadPre, existingStatus,
                   existingState, setupResult, peerOps, hwEpoch, hwRev,
                   peerConsentDone, badAccountClobber, badLostConsent,
                   badStaleEpochWrite>>

DaemonSnapshotStep == \E idx \in 1..2 : DaemonSnapshot(idx)

\* refreshProject commits a fetched policy via routing.Update(Expect{Account}, ApplyRefresh)
\* (projectrefresh.go:211, 228; state.go:122-135; store.go:100-150).
DaemonCommitPolicy(rev, globalFlag, ownerProj) ==
    /\ daemonPC = "fetched"
    /\ LET acctOK == (Break = "noAccountExpectOnDaemon") \/ (disk.account = dAccount)
       IN IF diskStatus # "ok" \/ ~acctOK THEN
              /\ daemonPC' = "done"
              /\ UNCHANGED <<disk, hwEpoch, hwRev, badAccountClobber, badStaleEpochWrite>>
          ELSE
              LET idx == IndexOfEnr(disk.projects, dEnrID)
              IN IF idx = 0 THEN
                     /\ daemonPC' = "done"
                     /\ UNCHANGED <<disk, hwEpoch, hwRev, badAccountClobber, badStaleEpochWrite>>
                 ELSE
                     LET cur == disk.projects[idx]
                         epochMismatch == cur.epoch # dEpoch
                         badOwner == ownerProj # cur.proj
                         revBackwards == rev < cur.rev
                     IN IF Break # "noEpochCheckOnRefresh" /\ epochMismatch THEN
                            \* Stale epoch -> ApplyRefresh returns (false, nil), no-op (state.go:124)
                            /\ daemonPC' = "done"
                            /\ UNCHANGED <<disk, hwEpoch, hwRev, badAccountClobber, badStaleEpochWrite>>
                        ELSE IF (Break # "noPolicyOwnershipCheck" /\ badOwner)
                                \/ (Break # "noRevCheckOnRefresh" /\ revBackwards) THEN
                            \* Ownership or backwards revision error -> Update aborts (state.go:130)
                            /\ daemonPC' = "done"
                            /\ UNCHANGED <<disk, hwEpoch, hwRev, badAccountClobber, badStaleEpochWrite>>
                        ELSE
                            LET newGlobal == SanitizeGlobal(globalFlag, cur.personal)
                                newEp == IF cur.epoch < MaxEpoch THEN cur.epoch + 1 ELSE cur.epoch
                                upd == [cur EXCEPT
                                    !.rev = rev,
                                    !.global = newGlobal,
                                    !.policyOwner = ownerProj,
                                    !.refusals = 0,
                                    !.signInNeeded = FALSE,
                                    !.epoch = newEp]
                                newProjs == [disk.projects EXCEPT ![idx] = upd]
                                newSt == MkState(disk.departed, disk.stateID, disk.gen + 1, disk.consentGen, disk.account, newProjs)
                            IN IF StateCheckValid(newSt) THEN
                                   /\ disk' = newSt
                                   /\ RecordHW(newProjs)
                                   /\ badAccountClobber' = (badAccountClobber \/ (disk.account # dAccount))
                                   /\ badStaleEpochWrite' = (badStaleEpochWrite \/ epochMismatch \/ revBackwards)
                                   /\ daemonPC' = "done"
                               ELSE
                                   /\ daemonPC' = "done"
                                   /\ UNCHANGED <<disk, hwEpoch, hwRev, badAccountClobber, badStaleEpochWrite>>
    /\ UNCHANGED <<diskStatus, liveLane, nextStateID, nextEnrID,
                   setupPC, setupTry, bFound, bCorrupt, bSameAccount, bState,
                   bHasExpectPrev, preEnrID, preEpoch, hadPre, existingStatus,
                   existingState, setupResult, dAccount, dEnrID, dProj, dEpoch,
                   dOrgEpochs, peerOps, peerConsentDone, badLostConsent>>

AllowedDaemonRevs ==
    IF InitMode = "chart" THEN {2}
    ELSE IF AllowBackwardsRev THEN {1, 2, 3} ELSE {2, 3}

DaemonCommitPolicyStep ==
    /\ daemonPC = "fetched"
    /\ \E rev \in AllowedDaemonRevs :
       \E g \in (IF AllowBadPolicyPayload THEN {FALSE, TRUE} ELSE {FALSE}) :
       \E own \in (IF AllowBadPolicyPayload THEN Projects ELSE {dProj}) :
           DaemonCommitPolicy(rev, g, own)

\* refreshProject commits Terminal / SignIn / Transient failure (state.go:136-150).
DaemonCommitFailure(kind) ==
    /\ daemonPC = "fetched"
    /\ kind \in {"terminal", "sign_in", "transient"}
    /\ LET acctOK == (Break = "noAccountExpectOnDaemon") \/ (disk.account = dAccount)
       IN IF diskStatus # "ok" \/ ~acctOK THEN
              /\ daemonPC' = "done"
              /\ UNCHANGED <<disk, hwEpoch, hwRev, badAccountClobber, badStaleEpochWrite>>
          ELSE
              LET idx == IndexOfEnr(disk.projects, dEnrID)
              IN IF idx = 0 THEN
                     /\ daemonPC' = "done"
                     /\ UNCHANGED <<disk, hwEpoch, hwRev, badAccountClobber, badStaleEpochWrite>>
                 ELSE
                     LET cur == disk.projects[idx]
                         epochMismatch == cur.epoch # dEpoch
                     IN IF Break # "noEpochCheckOnRefresh" /\ epochMismatch THEN
                            /\ daemonPC' = "done"
                            /\ UNCHANGED <<disk, hwEpoch, hwRev, badAccountClobber, badStaleEpochWrite>>
                        ELSE IF kind = "transient" THEN
                            \* Transient sets LastError only, bumps Generation (not Epoch, not ConsentGen)
                            /\ disk' = MkState(disk.departed, disk.stateID, disk.gen + 1, disk.consentGen, disk.account, disk.projects)
                            /\ badAccountClobber' = (badAccountClobber \/ (disk.account # dAccount))
                            /\ daemonPC' = "done"
                            /\ UNCHANGED <<hwEpoch, hwRev, badStaleEpochWrite>>
                        ELSE
                            LET newEp == IF cur.epoch < MaxEpoch THEN cur.epoch + 1 ELSE cur.epoch
                                upd == IF kind = "terminal"
                                       THEN [cur EXCEPT !.refusals = IF cur.refusals < 2 THEN cur.refusals + 1 ELSE 2, !.epoch = newEp]
                                       ELSE [cur EXCEPT !.signInNeeded = TRUE, !.epoch = newEp]
                                newProjs == [disk.projects EXCEPT ![idx] = upd]
                            IN /\ disk' = MkState(disk.departed, disk.stateID, disk.gen + 1, disk.consentGen, disk.account, newProjs)
                               /\ RecordHW(newProjs)
                               /\ badAccountClobber' = (badAccountClobber \/ (disk.account # dAccount))
                               /\ badStaleEpochWrite' = (badStaleEpochWrite \/ epochMismatch)
                               /\ daemonPC' = "done"
    /\ UNCHANGED <<diskStatus, liveLane, nextStateID, nextEnrID,
                   setupPC, setupTry, bFound, bCorrupt, bSameAccount, bState,
                   bHasExpectPrev, preEnrID, preEpoch, hadPre, existingStatus,
                   existingState, setupResult, dAccount, dEnrID, dProj, dEpoch,
                   dOrgEpochs, peerOps, peerConsentDone, badLostConsent>>

DaemonCommitFailureStep ==
    \E k \in (IF InitMode = "chart" THEN {"terminal"} ELSE {"terminal", "sign_in", "transient"}) :
        DaemonCommitFailure(k)

\* refreshProject commits ApplyOrgAccessLost across org siblings matching snapshotted epochs
\* (projectrefresh.go:213-226; state.go:156-187).
DaemonCommitOrgAccessLost ==
    /\ daemonPC = "fetched"
    /\ LET acctOK == (Break = "noAccountExpectOnDaemon") \/ (disk.account = dAccount)
       IN IF diskStatus # "ok" \/ ~acctOK THEN
              /\ daemonPC' = "done"
              /\ UNCHANGED <<disk, hwEpoch, hwRev, badAccountClobber, badStaleEpochWrite>>
          ELSE
              LET shouldHit(t) ==
                      IF Break = "noEpochCheckOnOrgLost" THEN
                          t.org = ProjOrg(dProj)
                      ELSE
                          t.org = ProjOrg(dProj) /\ dOrgEpochs[t.enr] = t.epoch
                  anyHit == \E i \in 1..Len(disk.projects) : shouldHit(disk.projects[i])
                  staleHit == \E i \in 1..Len(disk.projects) :
                      shouldHit(disk.projects[i]) /\ dOrgEpochs[disk.projects[i].enr] # disk.projects[i].epoch
                  newProjs == [i \in 1..Len(disk.projects) |->
                      LET t == disk.projects[i]
                      IN IF shouldHit(t) THEN
                             [t EXCEPT !.refusals = 2, !.epoch = IF t.epoch < MaxEpoch THEN t.epoch + 1 ELSE t.epoch]
                         ELSE t]
              IN IF ~anyHit THEN
                     /\ daemonPC' = "done"
                     /\ UNCHANGED <<disk, hwEpoch, hwRev, badAccountClobber, badStaleEpochWrite>>
                 ELSE
                     /\ disk' = MkState(disk.departed, disk.stateID, disk.gen + 1, disk.consentGen, disk.account, newProjs)
                     /\ RecordHW(newProjs)
                     /\ badAccountClobber' = (badAccountClobber \/ (disk.account # dAccount))
                     /\ badStaleEpochWrite' = (badStaleEpochWrite \/ staleHit)
                     /\ daemonPC' = "done"
    /\ UNCHANGED <<diskStatus, liveLane, nextStateID, nextEnrID,
                   setupPC, setupTry, bFound, bCorrupt, bSameAccount, bState,
                   bHasExpectPrev, preEnrID, preEpoch, hadPre, existingStatus,
                   existingState, setupResult, dAccount, dEnrID, dProj, dEpoch,
                   dOrgEpochs, peerOps, peerConsentDone, badLostConsent>>

\* ---------------------------------------------------------------------------
\* Concurrent peer writers: consent Update (Select/Deselect), account switch, teardown
\* ---------------------------------------------------------------------------

\* Concurrent consent writer deselects an enrollment via routing.Update(ExpectConsent)
\* (routing/store.go:100-150, routing/state.go:243-251). Keeps StateID, bumps Gen & ConsentGen.
PeerConsentDeselect(idx) ==
    /\ AllowPeerConsent
    /\ peerOps < MaxPeerOps
    /\ diskStatus = "ok"
    /\ idx \in 1..Len(disk.projects)
    /\ LET newProjs == RemoveEnr(disk.projects, disk.projects[idx].enr)
       IN /\ disk' = MkState(disk.departed, disk.stateID, disk.gen + 1, disk.consentGen + 1, disk.account, newProjs)
          /\ peerOps' = peerOps + 1
          /\ peerConsentDone' = (peerConsentDone \/ (setupPC \in {"baseline_ready", "loaded_existing"}))
    /\ UNCHANGED <<diskStatus, liveLane, nextStateID, nextEnrID,
                   setupPC, setupTry, bFound, bCorrupt, bSameAccount, bState,
                   bHasExpectPrev, preEnrID, preEpoch, hadPre, existingStatus,
                   existingState, setupResult, daemonPC, dAccount, dEnrID,
                   dProj, dEpoch, dOrgEpochs, hwEpoch, hwRev,
                   badAccountClobber, badLostConsent, badStaleEpochWrite>>

PeerConsentDeselectStep == \E idx \in 1..2 : PeerConsentDeselect(idx)

\* Concurrent consent writer selects non-personal project p2 via routing.Update(ExpectConsent)
\* (routing/store.go:100-150, routing/state.go:215-241). Exercises personal-last insertion!
PeerConsentSelectP2 ==
    /\ AllowPeerConsent
    /\ peerOps < MaxPeerOps
    /\ diskStatus = "ok"
    /\ nextEnrID <= MaxEnrID
    /\ LET t == MkProj(nextEnrID, "p2", FALSE, 0, 1, FALSE, "p2", 0, FALSE)
           newProjs == InsertSelected(disk.projects, t)
           newSt == MkState(disk.departed, disk.stateID, disk.gen + 1, disk.consentGen + 1, disk.account, newProjs)
       IN /\ CanSelect(disk.projects, t)
          /\ StateCheckValid(newSt)
          /\ disk' = newSt
          /\ nextEnrID' = nextEnrID + 1
          /\ RecordHW(newProjs)
          /\ peerOps' = peerOps + 1
          /\ peerConsentDone' = (peerConsentDone \/ (setupPC \in {"baseline_ready", "loaded_existing"}))
    /\ UNCHANGED <<diskStatus, liveLane, nextStateID, setupPC, setupTry,
                   bFound, bCorrupt, bSameAccount, bState, bHasExpectPrev,
                   preEnrID, preEpoch, hadPre, existingStatus, existingState,
                   setupResult, daemonPC, dAccount, dEnrID, dProj, dEpoch,
                   dOrgEpochs, badAccountClobber, badLostConsent, badStaleEpochWrite>>

\* Concurrent sign-in switch: another account ("B") signs in on disk (signin.go:168-175),
\* or SetupAccount ("A") re-signs in after Bob replaced state (tests b.expectPrev vs verifyActiveLane).
PeerSwitchSignIn ==
    /\ AllowAccountSwitch
    /\ peerOps < MaxPeerOps
    /\ liveLane = "A"
    /\ liveLane' = "B"
    /\ peerOps' = peerOps + 1
    /\ UNCHANGED <<diskStatus, disk, nextStateID, nextEnrID, setupPC, setupTry,
                   bFound, bCorrupt, bSameAccount, bState, bHasExpectPrev,
                   preEnrID, preEpoch, hadPre, existingStatus, existingState,
                   setupResult, daemonPC, dAccount, dEnrID, dProj, dEpoch,
                   dOrgEpochs, hwEpoch, hwRev, peerConsentDone,
                   badAccountClobber, badLostConsent, badStaleEpochWrite>>

PeerSwitchBackToA ==
    /\ AllowAccountSwitch
    /\ peerOps < MaxPeerOps
    /\ liveLane = "B"
    /\ diskStatus = "ok"
    /\ disk.account = "B"
    /\ liveLane' = "A"
    /\ peerOps' = peerOps + 1
    /\ UNCHANGED <<diskStatus, disk, nextStateID, nextEnrID, setupPC, setupTry,
                   bFound, bCorrupt, bSameAccount, bState, bHasExpectPrev,
                   preEnrID, preEpoch, hadPre, existingStatus, existingState,
                   setupResult, daemonPC, dAccount, dEnrID, dProj, dEpoch,
                   dOrgEpochs, hwEpoch, hwRev, peerConsentDone,
                   badAccountClobber, badLostConsent, badStaleEpochWrite>>

\* Concurrent Account B commits its own routing state via routing.Replace (setup_commit.go:86).
PeerAccountBReplace ==
    /\ AllowAccountSwitch
    /\ peerOps < MaxPeerOps
    /\ liveLane = "B"
    /\ nextStateID <= MaxStateID
    /\ nextEnrID <= MaxEnrID
    /\ LET target == MkProj(nextEnrID, "p2", TRUE, 0, 1, TRUE, "p2", 0, FALSE)
           newProjs == <<Returned(disk, "B", target)>>
           nextG == IF diskStatus = "ok" THEN disk.gen + 1 ELSE 1
           nextCG == IF diskStatus = "ok" THEN disk.consentGen + 1 ELSE 1
       IN /\ MayReturn(disk, "B", target)
          /\ diskStatus' = "ok"
          /\ disk' = MkState(DeparturesTo(disk, "B"), nextStateID, nextG, nextCG, "B", newProjs)
          /\ nextStateID' = nextStateID + 1
          /\ nextEnrID' = nextEnrID + 1
          /\ RecordReplace(newProjs, disk'.departed)
          /\ peerOps' = peerOps + 1
    /\ UNCHANGED <<liveLane, setupPC, setupTry, bFound, bCorrupt, bSameAccount,
                   bState, bHasExpectPrev, preEnrID, preEpoch, hadPre,
                   existingStatus, existingState, setupResult, daemonPC,
                   dAccount, dEnrID, dProj, dEpoch, dOrgEpochs, peerConsentDone,
                   badAccountClobber, badLostConsent, badStaleEpochWrite>>

\* Concurrent teardown deletes routing state via Delete / DeleteCorrupt (teardown.go:229-233).
PeerTeardown ==
    /\ AllowTeardown
    /\ peerOps < MaxPeerOps
    /\ diskStatus \in {"ok", "corrupt"}
    /\ diskStatus' = "absent"
    /\ disk' = EmptyState
    /\ peerOps' = peerOps + 1
    /\ UNCHANGED <<liveLane, nextStateID, nextEnrID, setupPC, setupTry,
                   bFound, bCorrupt, bSameAccount, bState, bHasExpectPrev,
                   preEnrID, preEpoch, hadPre, existingStatus, existingState,
                   setupResult, daemonPC, dAccount, dEnrID, dProj, dEpoch,
                   dOrgEpochs, hwEpoch, hwRev, peerConsentDone,
                   badAccountClobber, badLostConsent, badStaleEpochWrite>>

\* Terminal stuttering step so clean completion does not trip NoDeadlock.
Terminated ==
    /\ setupPC = "done"
    /\ daemonPC \in {"idle", "done"}
    /\ UNCHANGED vars

Next ==
    \/ SetupLoadBaseline
    \/ SetupLoopRead
    \/ SetupTryCommit
    \/ DaemonSnapshotStep
    \/ DaemonCommitPolicyStep
    \/ DaemonCommitFailureStep
    \/ DaemonCommitOrgAccessLost
    \/ PeerConsentDeselectStep
    \/ PeerConsentSelectP2
    \/ PeerSwitchSignIn
    \/ PeerSwitchBackToA
    \/ PeerAccountBReplace
    \/ PeerTeardown
    \/ Terminated

Spec == Init /\ [][Next]_vars

\* ---------------------------------------------------------------------------
\* Safety invariants
\* ---------------------------------------------------------------------------

\* Property 1: Every committed state preserves personal-last, unique enrollments,
\* non-personal never global, and policy ownership.
StateCheckAlwaysHolds ==
    diskStatus = "ok" => TrueStateCheck(disk)

\* Property 2: setup (ExpectConsent) racing with daemon refreshProject (Expect{Account})
\* and concurrent account switches or project deselections never clobbers another
\* account's state or overwrites a concurrent consent change.
NoLostConsentOrAccountClobber ==
    ~badAccountClobber /\ ~badLostConsent

\* Property 3: Stale-epoch refreshes or backwards policy revisions never overwrite
\* a newer policy or re-enrolled project, and per-enrollment epoch & revision are monotonic.
MonotonicPolicyRevisionAndEpoch ==
    /\ ~badStaleEpochWrite
    /\ (diskStatus = "ok" =>
        \A i \in 1..Len(disk.projects) :
            LET t == disk.projects[i]
            IN t.epoch >= hwEpoch[t.enr] /\ t.rev >= hwRev[t.enr])

=============================================================================
