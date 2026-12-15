----------------------------- MODULE HistoryPreempt -----------------------------
(***************************************************************************)
(* Foreground-preempts-background coordination for full-history upload     *)
(* (plan-3 section J): the upload.intent and upload.lock flocks (never     *)
(* unlinked), backfill.json (generation, desired state, account), a        *)
(* foreground `terma history upload`, the supervised background worker     *)
(* (`history upload --background --supervised`) with its IntentBusy        *)
(* probes, 100 ms yield watcher, 300 ms fast-yield watchdog and the        *)
(* FenceAndClose + lock release used while an OAuth rotation              *)
(* (api.RotationActive) settles, user pause/resume, account switches,      *)
(* and the relay supervisor that respawns the worker.                      *)
(*                                                                         *)
(* Design: plan-3-cli.md section J (full-history-upload, piece 4). The Go  *)
(* code lands in the same PR; see README.md for the code map.             *)
(*                                                                         *)
(* Time is abstract: only an in-flight OAuth rotation consumes ticks, and  *)
(* a foreground's bounded 10 s wait on upload.lock is FgWaitBudget ticks,  *)
(* shorter than a rotation (exchange and two bounded credential writes).    *)
(* Every other step (the 100 ms watcher poll, the 300 ms watchdog, a       *)
(* momentary IntentBusy probe) completes before a tick can pass.           *)
(***************************************************************************)
EXTENDS Integers, FiniteSets, TLC

CONSTANTS
    Foregrounds,        \* foreground `terma history upload` processes
    Accounts,           \* signed-in accounts (the relay lane)
    AllowRotation,      \* TRUE: the worker may be mid OAuth token rotation
    RotationTicks,      \* ticks for RefreshBudget + 2 * secret.WriteTimeout
    FgWaitBudget,       \* ticks a foreground waits on upload.lock (10 s)
    AllowAccountSwitch, \* TRUE: the user may switch account (twice)
    MaxUserOps,         \* pause / resume commands the user may issue
    MaxBgRuns,          \* worker spawns by the relay supervisor
    Break               \* "none" = the plan-3 design; see ASSUME for vacuity breaks

ASSUME Foregrounds # {}
ASSUME Accounts # {}
ASSUME AllowRotation \in BOOLEAN
ASSUME RotationTicks \in Nat \ {0}
ASSUME FgWaitBudget \in Nat \ {0}
ASSUME FgWaitBudget < RotationTicks
ASSUME AllowAccountSwitch \in BOOLEAN
ASSUME MaxUserOps \in Nat
ASSUME MaxBgRuns \in Nat \ {0}
ASSUME Break \in {
    "none",
    "noPostLockIntentRecheck",
    "singleShotIntentTryLock",
    "noLockReleaseDuringRotation",
    "noGenerationGuardOnComplete",
    "noAccountCheck",
    "postAfterRotation",
    "shortDrain"
}

FgPCs == {"idle", "intentWait", "tryLock", "lockWait", "running", "done", "exit4"}
BgPCs == {"none", "probe", "probeRelease", "tryLock", "recheck", "running",
          "rotating", "yieldUnwind", "fencedWait", "exited"}
Desired == {"running", "paused", "idle"}
MaxGen == 1 + MaxUserOps

VARIABLES
    intent,              \* holder of upload.intent: "none", "probe" (IntentBusy) or a foreground
    lock,                \* holder of upload.lock: "none", "bg" or a foreground
    gen,                 \* backfill.json Generation
    desired,             \* backfill.json DesiredState
    jobAccount,          \* backfill.json Account (+ server-key project)
    lane,                \* the account terma is signed in to now
    laneSwitches,        \* account switches so far
    userOps,             \* pause / resume commands so far
    lastUserGen,         \* ghost: generation the last user command wrote
    lastUserDesired,     \* ghost: desired state the last user command wrote
    completedAtGen,      \* ghost: a worker run of generation gen completed
    fpc,                 \* [Foregrounds -> FgPCs]
    fWaited,             \* [Foregrounds -> 0..FgWaitBudget] ticks waited on upload.lock
    bpc,                 \* background worker state
    bGen,                \* --job-gen the worker was spawned with
    bAccount,            \* --expect-account the worker was spawned with
    bCancelled,          \* uploadCtx cancelled by the yield watcher (fence)
    bStore,              \* the worker holds history.db open
    bRot,                \* ticks of the in-flight rotation
    bRuns,               \* spawns so far
    rotUsed,             \* the one rotation already happened
    pausedAuth,          \* relay memory: last worker exited 5/6/7
    badExit4,            \* ghost latch: a foreground exited 4 because of the background
    badStartUnderIntent, \* ghost latch: the worker started uploading while a foreground held upload.intent
    postAfterFence,      \* ghost latch: the worker posted after its yield fence
    crossLeak            \* ghost latch: the worker posted under an account other than the lane

lockVars == <<intent, lock>>
jobVars == <<gen, desired, jobAccount, lane, laneSwitches, userOps, lastUserGen, lastUserDesired, completedAtGen>>
fVars == <<fpc, fWaited>>
bVars == <<bpc, bGen, bAccount, bCancelled, bStore, bRot, bRuns, rotUsed, pausedAuth>>
ghostVars == <<badExit4, badStartUnderIntent, postAfterFence, crossLeak>>
vars == <<lockVars, jobVars, fVars, bVars, ghostVars>>

Perms == Permutations(Foregrounds)

SomeAccount == CHOOSE a \in Accounts : TRUE

TypeOK ==
    /\ intent \in {"none", "probe"} \cup Foregrounds
    /\ lock \in {"none", "bg"} \cup Foregrounds
    /\ gen \in 1..MaxGen
    /\ desired \in Desired
    /\ jobAccount \in Accounts
    /\ lane \in Accounts
    /\ laneSwitches \in 0..2
    /\ userOps \in 0..MaxUserOps
    /\ lastUserGen \in 1..MaxGen
    /\ lastUserDesired \in Desired
    /\ completedAtGen \in BOOLEAN
    /\ fpc \in [Foregrounds -> FgPCs]
    /\ fWaited \in [Foregrounds -> 0..FgWaitBudget]
    /\ bpc \in BgPCs
    /\ bGen \in 0..MaxGen
    /\ bAccount \in Accounts
    /\ bCancelled \in BOOLEAN
    /\ bStore \in BOOLEAN
    /\ bRot \in 0..RotationTicks
    /\ bRuns \in 0..MaxBgRuns
    /\ rotUsed \in BOOLEAN
    /\ pausedAuth \in BOOLEAN
    /\ badExit4 \in BOOLEAN
    /\ badStartUnderIntent \in BOOLEAN
    /\ postAfterFence \in BOOLEAN
    /\ crossLeak \in BOOLEAN

-----------------------------------------------------------------------------
(* Safety invariants *)

\* At most one uploader writes: one foreground at a time, the worker only
\* while it holds upload.lock, and never alongside a running foreground.
MutualExclusion ==
    /\ Cardinality({f \in Foregrounds : fpc[f] = "running"}) <= 1
    /\ (bStore => lock = "bg")
    /\ ~(bStore /\ \E f \in Foregrounds : fpc[f] = "running")

\* A foreground never exits 4 (upload_running) because of the background
\* worker: only another foreground can make it give up.
NoForegroundExit4FromBackground == ~badExit4

\* Once the yield watcher fences the worker, it performs no further POST.
NoPostAfterYieldFence == ~postAfterFence
RotationSettlesBeforeExit == (bpc = "exited" => bRot = 0)

\* A pause or resume is never overwritten by a worker run that started under
\* an older generation.
NoLostPauseOrResume ==
    (gen = lastUserGen /\ ~completedAtGen) => desired = lastUserDesired

\* The worker never posts under an account (or server-key project) other than
\* the one terma is signed in to now.
NoCrossAccountOrProjectLeak == ~crossLeak

\* The worker never starts uploading while a foreground holds upload.intent
\* (the IntentBusy re-check after taking upload.lock closes the race).
NoBackgroundStartUnderIntent == ~badStartUnderIntent

-----------------------------------------------------------------------------
(* Initial state: background upload enabled for account a1 *)

Init ==
    /\ intent = "none"
    /\ lock = "none"
    /\ gen = 1
    /\ desired = "running"
    /\ jobAccount = SomeAccount
    /\ lane = SomeAccount
    /\ laneSwitches = 0
    /\ userOps = 0
    /\ lastUserGen = 1
    /\ lastUserDesired = "running"
    /\ completedAtGen = FALSE
    /\ fpc = [f \in Foregrounds |-> "idle"]
    /\ fWaited = [f \in Foregrounds |-> 0]
    /\ bpc = "none"
    /\ bGen = 0
    /\ bAccount = SomeAccount
    /\ bCancelled = FALSE
    /\ bStore = FALSE
    /\ bRot = 0
    /\ bRuns = 0
    /\ rotUsed = FALSE
    /\ pausedAuth = FALSE
    /\ badExit4 = FALSE
    /\ badStartUnderIntent = FALSE
    /\ postAfterFence = FALSE
    /\ crossLeak = FALSE

-----------------------------------------------------------------------------
(* Foreground `terma history upload` (backfillmeta locks.go) *)

FStart(f) ==
    /\ fpc[f] = "idle"
    /\ fpc' = [fpc EXCEPT ![f] = "intentWait"]
    /\ UNCHANGED <<lockVars, jobVars, fWaited, bVars, ghostVars>>

\* Bounded 500 ms flock.Lock on upload.intent: a momentary IntentBusy probe
\* is waited out. Under singleShotIntentTryLock a single TryLock gives up.
FIntent(f) ==
    /\ fpc[f] = "intentWait"
    /\ \/ /\ intent = "none"
          /\ intent' = f
          /\ fpc' = [fpc EXCEPT ![f] = "tryLock"]
          /\ UNCHANGED ghostVars
       \/ /\ intent = "probe"
          /\ Break = "singleShotIntentTryLock"
          /\ fpc' = [fpc EXCEPT ![f] = "exit4"]
          /\ badExit4' = TRUE
          /\ UNCHANGED <<intent, badStartUnderIntent, postAfterFence, crossLeak>>
    /\ UNCHANGED <<lock, jobVars, fWaited, bVars>>

\* Another foreground holds upload.intent past the 500 ms bound: exit 4.
FIntentTimeout(f) ==
    /\ fpc[f] = "intentWait"
    /\ intent \in Foregrounds \ {f}
    /\ fpc' = [fpc EXCEPT ![f] = "exit4"]
    /\ UNCHANGED <<lockVars, jobVars, fWaited, bVars, ghostVars>>

\* TryLock upload.lock; if the worker holds it and backfill.json exists, wait
\* (bounded 10 s) for it to yield.
FTryLock(f) ==
    /\ fpc[f] = "tryLock"
    /\ IF lock = "none"
       THEN /\ lock' = f
            /\ fpc' = [fpc EXCEPT ![f] = "running"]
       ELSE /\ fpc' = [fpc EXCEPT ![f] = "lockWait"]
            /\ UNCHANGED lock
    /\ UNCHANGED <<intent, jobVars, fWaited, bVars, ghostVars>>

FLockAcquire(f) ==
    /\ fpc[f] = "lockWait"
    /\ lock = "none"
    /\ lock' = f
    /\ fpc' = [fpc EXCEPT ![f] = "running"]
    /\ fWaited' = [fWaited EXCEPT ![f] = 0]
    /\ UNCHANGED <<intent, jobVars, bVars, ghostVars>>

\* The 10 s bound on upload.lock runs out: exit 4 (ErrUploadRunning).
FLockTimeout(f) ==
    /\ fpc[f] = "lockWait"
    /\ fWaited[f] >= FgWaitBudget
    /\ fpc' = [fpc EXCEPT ![f] = "exit4"]
    /\ intent' = IF intent = f THEN "none" ELSE intent
    /\ fWaited' = [fWaited EXCEPT ![f] = 0]
    /\ badExit4' = (badExit4 \/ lock = "bg")
    /\ UNCHANGED <<lock, jobVars, bVars, badStartUnderIntent, postAfterFence, crossLeak>>

FFinish(f) ==
    /\ fpc[f] = "running"
    /\ fpc' = [fpc EXCEPT ![f] = "done"]
    /\ lock' = "none"
    /\ intent' = IF intent = f THEN "none" ELSE intent
    /\ UNCHANGED <<jobVars, fWaited, bVars, ghostVars>>

-----------------------------------------------------------------------------
(* Relay supervisor (internal/relay/daemon/backfill.go) *)

SpawnCond ==
    /\ bpc \in {"none", "exited"}
    /\ desired = "running"
    /\ jobAccount = lane
    /\ bRuns < MaxBgRuns
    /\ intent \notin Foregrounds
    /\ lock = "none"

\* Spawn the supervised worker with --job-gen and --expect-account, after
\* IntentBusy and upload.lock clear (passive wait after exit 76 or 4).
Spawn ==
    /\ SpawnCond
    /\ bpc' = "probe"
    /\ bGen' = gen
    /\ bAccount' = jobAccount
    /\ bCancelled' = FALSE
    /\ bStore' = FALSE
    /\ bRot' = 0
    /\ bRuns' = bRuns + 1
    /\ pausedAuth' = FALSE
    /\ UNCHANGED <<lockVars, jobVars, fVars, rotUsed, ghostVars>>

-----------------------------------------------------------------------------
(* Supervised worker (internal/cli/history_upload_supervised.go) *)

\* validateSupervisedJob, then the IntentBusy probe (TryLock upload.intent).
BProbe ==
    /\ bpc = "probe"
    /\ IF gen # bGen \/ lane # bAccount
       THEN /\ bpc' = "exited"
            /\ pausedAuth' = (lane # bAccount)
            /\ UNCHANGED intent
       ELSE IF intent # "none"
       THEN /\ bpc' = "exited"
            /\ UNCHANGED <<intent, pausedAuth>>
       ELSE /\ intent' = "probe"
            /\ bpc' = "probeRelease"
            /\ UNCHANGED pausedAuth
    /\ UNCHANGED <<lock, jobVars, fVars, bGen, bAccount, bCancelled, bStore, bRot, bRuns, rotUsed, ghostVars>>

BProbeRelease ==
    /\ bpc = "probeRelease"
    /\ intent' = "none"
    /\ bpc' = "tryLock"
    /\ UNCHANGED <<lock, jobVars, fVars, bGen, bAccount, bCancelled, bStore, bRot, bRuns, rotUsed, pausedAuth, ghostVars>>

\* TryLock upload.lock (never preempts: busy -> exit 4); then re-check
\* IntentBusy after taking it.
BTryLock ==
    /\ bpc = "tryLock"
    /\ IF lock # "none"
       THEN /\ bpc' = "exited"
            /\ UNCHANGED <<lock, bStore, badStartUnderIntent>>
       ELSE IF Break = "noPostLockIntentRecheck"
       THEN /\ lock' = "bg"
            /\ bpc' = "running"
            /\ bStore' = TRUE
            /\ badStartUnderIntent' = (badStartUnderIntent \/ intent \in Foregrounds)
       ELSE /\ lock' = "bg"
            /\ bpc' = "recheck"
            /\ UNCHANGED <<bStore, badStartUnderIntent>>
    /\ UNCHANGED <<intent, jobVars, fVars, bGen, bAccount, bCancelled, bRot, bRuns, rotUsed, pausedAuth,
                   postAfterFence, crossLeak, badExit4>>

BRecheck ==
    /\ bpc = "recheck"
    /\ IF intent \in Foregrounds
       THEN /\ lock' = "none"
            /\ bpc' = "exited"
            /\ UNCHANGED <<bStore, badStartUnderIntent>>
       ELSE /\ bpc' = "running"
            /\ bStore' = TRUE
            /\ badStartUnderIntent' = (badStartUnderIntent \/ intent \in Foregrounds)
            /\ UNCHANGED lock
    /\ UNCHANGED <<intent, jobVars, fVars, bGen, bAccount, bCancelled, bRot, bRuns, rotUsed, pausedAuth,
                   postAfterFence, crossLeak, badExit4>>

\* A POST (CheckSignInLost / FailOnSignInLost before every attempt).
BPost ==
    /\ bpc = "running"
    /\ (~bCancelled \/ Break = "postAfterRotation")
    /\ (lane = bAccount \/ Break = "noAccountCheck")
    /\ postAfterFence' = (postAfterFence \/ bCancelled)
    /\ crossLeak' = (crossLeak \/ lane # bAccount)
    /\ UNCHANGED <<lockVars, jobVars, fVars, bVars, badExit4, badStartUnderIntent>>

\* The account or server-key project changed: exit 7 before the next POST.
BAccountLost ==
    /\ bpc = "running"
    /\ lane # bAccount
    /\ Break # "noAccountCheck"
    /\ lock' = "none"
    /\ bStore' = FALSE
    /\ bpc' = "exited"
    /\ pausedAuth' = TRUE
    /\ UNCHANGED <<intent, jobVars, fVars, bGen, bAccount, bCancelled, bRot, bRuns, rotUsed, ghostVars>>

\* The 100 ms watcher sees upload.intent busy, or the supervisor closed stdin
\* because backfill.json's generation advanced: cancel uploadCtx (fence).
BObserveYield ==
    /\ bpc \in {"running", "rotating"}
    /\ ~bCancelled
    /\ (intent \in Foregrounds \/ gen # bGen)
    /\ bCancelled' = TRUE
    /\ bpc' = IF bpc = "running" THEN "yieldUnwind" ELSE "rotating"
    /\ UNCHANGED <<lockVars, jobVars, fVars, bGen, bAccount, bStore, bRot, bRuns, rotUsed, pausedAuth, ghostVars>>

\* Graceful unwind within 300 ms: Store.Close, release upload.lock, exit 76.
BUnwind ==
    /\ bpc = "yieldUnwind"
    /\ lock' = IF lock = "bg" THEN "none" ELSE lock
    /\ bStore' = FALSE
    /\ bpc' = "exited"
    /\ UNCHANGED <<intent, jobVars, fVars, bGen, bAccount, bCancelled, bRot, bRuns, rotUsed, pausedAuth, ghostVars>>

\* An OAuth rotation (WithoutCancel token exchange) starts.
BRotationStart ==
    /\ AllowRotation
    /\ ~rotUsed
    /\ bpc = "running"
    /\ ~bCancelled
    /\ bpc' = "rotating"
    /\ bRot' = 0
    /\ rotUsed' = TRUE
    /\ UNCHANGED <<lockVars, jobVars, fVars, bGen, bAccount, bCancelled, bStore, bRuns, pausedAuth, ghostVars>>

\* The 300 ms watchdog fires while api.RotationActive(): Store.FenceAndClose
\* and release upload.lock at once, then wait for the rotation to settle.
BFenceRelease ==
    /\ bpc = "rotating"
    /\ bCancelled
    /\ lock = "bg"
    /\ Break # "noLockReleaseDuringRotation"
    /\ bStore' = FALSE
    /\ lock' = "none"
    /\ bpc' = "fencedWait"
    /\ UNCHANGED <<intent, jobVars, fVars, bGen, bAccount, bCancelled, bRot, bRuns, rotUsed, pausedAuth, ghostVars>>

\* The relay drains a superseded worker. The normal drain outlasts both
\* the exchange and the writes, even if the worker has released its lock.
BDrainExpired ==
    /\ bpc = "fencedWait" /\ gen # bGen
    /\ bRot >= (IF Break = "shortDrain" THEN 1 ELSE RotationTicks + 1)
    /\ bRot < RotationTicks
    /\ bpc' = "exited"
    /\ UNCHANGED <<lockVars, jobVars, fVars, bGen, bAccount, bCancelled,
                   bStore, bRot, bRuns, rotUsed, pausedAuth, ghostVars>>

\* The rotation settles. A fenced worker exits 76 without a POST.
BRotationDone ==
    /\ bpc \in {"rotating", "fencedWait"}
    /\ bRot >= RotationTicks
    /\ bRot' = 0
    /\ IF bCancelled /\ Break # "postAfterRotation"
       THEN /\ lock' = IF lock = "bg" THEN "none" ELSE lock
            /\ bStore' = FALSE
            /\ bpc' = "exited"
       ELSE /\ bpc' = "running"
            /\ UNCHANGED <<lock, bStore>>
    /\ UNCHANGED <<intent, jobVars, fVars, bGen, bAccount, bCancelled, bRuns, rotUsed, pausedAuth, ghostVars>>

\* Every route done: mark backfill.json idle only if the generation is still
\* this run's (conditioned write), close the store, release, exit 0.
BComplete ==
    /\ bpc = "running"
    /\ ~bCancelled
    /\ desired' = IF bGen = gen \/ Break = "noGenerationGuardOnComplete" THEN "idle" ELSE desired
    /\ completedAtGen' = (completedAtGen \/ bGen = gen)
    /\ lock' = "none"
    /\ bStore' = FALSE
    /\ bpc' = "exited"
    /\ UNCHANGED <<intent, gen, jobAccount, lane, laneSwitches, userOps, lastUserGen, lastUserDesired,
                   fVars, bGen, bAccount, bCancelled, bRot, bRuns, rotUsed, pausedAuth, ghostVars>>

-----------------------------------------------------------------------------
(* User commands and environment *)

\* `terma history pause`: writes backfill.json (Generation++) even while a
\* foreground holds upload.intent, then nudges the relay.
UserPause ==
    /\ userOps < MaxUserOps
    /\ userOps' = userOps + 1
    /\ gen' = gen + 1
    /\ desired' = "paused"
    /\ lastUserGen' = gen + 1
    /\ lastUserDesired' = "paused"
    /\ completedAtGen' = FALSE
    /\ UNCHANGED <<lockVars, jobAccount, lane, laneSwitches, fVars, bVars, ghostVars>>

\* `terma history resume` / `upload --background`: Generation++ under the
\* account signed in now.
UserResume ==
    /\ userOps < MaxUserOps
    /\ userOps' = userOps + 1
    /\ gen' = gen + 1
    /\ desired' = "running"
    /\ jobAccount' = lane
    /\ lastUserGen' = gen + 1
    /\ lastUserDesired' = "running"
    /\ completedAtGen' = FALSE
    /\ UNCHANGED <<lockVars, lane, laneSwitches, fVars, bVars, ghostVars>>

AccountSwitch ==
    /\ AllowAccountSwitch
    /\ laneSwitches < 2
    /\ \E a \in Accounts \ {lane} : lane' = a
    /\ laneSwitches' = laneSwitches + 1
    /\ UNCHANGED <<lockVars, gen, desired, jobAccount, userOps, lastUserGen, lastUserDesired, completedAtGen,
                   fVars, bVars, ghostVars>>

\* Steps that finish well inside the 300 ms / 100 ms bounds: no tick passes
\* while any is enabled.
Urgent ==
    \/ bpc \in {"probe", "probeRelease", "tryLock", "recheck", "yieldUnwind"}
    \/ (bpc \in {"running", "rotating"} /\ ~bCancelled /\ (intent \in Foregrounds \/ gen # bGen))
    \/ (bpc = "rotating" /\ bCancelled /\ lock = "bg" /\ Break # "noLockReleaseDuringRotation")
    \/ (\E f \in Foregrounds : fpc[f] = "lockWait" /\ lock = "none")
    \/ (\E f \in Foregrounds : fpc[f] = "intentWait" /\ intent \in {"none", "probe"})
    \/ (\E f \in Foregrounds : fpc[f] = "tryLock")

\* Time passes only while a rotation is in flight.
Tick ==
    /\ bpc \in {"rotating", "fencedWait"}
    /\ bRot < RotationTicks
    /\ ~Urgent
    /\ bRot' = bRot + 1
    /\ fWaited' = [f \in Foregrounds |-> IF fpc[f] = "lockWait" /\ fWaited[f] < FgWaitBudget THEN fWaited[f] + 1 ELSE fWaited[f]]
    /\ UNCHANGED <<lockVars, jobVars, fpc, bpc, bGen, bAccount, bCancelled, bStore, bRuns, rotUsed, pausedAuth, ghostVars>>

Quiescent ==
    /\ \A f \in Foregrounds : fpc[f] \in {"done", "exit4"}
    /\ bpc \in {"none", "exited"}

Terminated ==
    /\ Quiescent
    /\ UNCHANGED vars

ForegroundStep(f) ==
    \/ FStart(f)
    \/ FIntent(f)
    \/ FIntentTimeout(f)
    \/ FTryLock(f)
    \/ FLockAcquire(f)
    \/ FLockTimeout(f)
    \/ FFinish(f)

BackgroundStep ==
    \/ BProbe
    \/ BProbeRelease
    \/ BTryLock
    \/ BRecheck
    \/ BAccountLost
    \/ BObserveYield
    \/ BUnwind
    \/ BFenceRelease
    \/ BDrainExpired
    \/ BRotationDone

Next ==
    \/ \E f \in Foregrounds : ForegroundStep(f)
    \/ Spawn
    \/ BackgroundStep
    \/ BPost
    \/ BRotationStart
    \/ BComplete
    \/ UserPause
    \/ UserResume
    \/ AccountSwitch
    \/ Tick
    \/ Terminated

-----------------------------------------------------------------------------
(* Specifications and liveness *)

Spec == Init /\ [][Next]_vars

ForegroundProgress(f) ==
    \/ FIntent(f)
    \/ FTryLock(f)
    \/ FLockAcquire(f)
    \/ FFinish(f)

LiveSpec ==
    /\ Spec
    /\ \A f \in Foregrounds : WF_vars(ForegroundProgress(f))
    /\ WF_vars(BackgroundStep)
    /\ WF_vars(Spawn)
    /\ WF_vars(Tick)

\* A foreground that asks for the lock gets to run: the worker yields
\* within 300 ms, even mid OAuth rotation.
ForegroundEventuallyRuns ==
    \A f \in Foregrounds : (fpc[f] = "intentWait") ~> (fpc[f] \in {"running", "done"})

\* Once every foreground is done, a still-wanted background job resumes.
BackgroundEventuallyResumesAfterForeground ==
    ((\A f \in Foregrounds : fpc[f] \in {"done", "exit4"}) /\ desired = "running" /\ jobAccount = lane)
        ~> (bpc = "running" \/ desired # "running" \/ jobAccount # lane)

=============================================================================
