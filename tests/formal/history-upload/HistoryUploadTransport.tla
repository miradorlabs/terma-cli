------------------------ MODULE HistoryUploadTransport ------------------------
(***************************************************************************)
(* Concurrent historical session upload transport, shared 429 pauseGate    *)
(* with monotonic epoch counter, BeforeAttempt/credential preflight,       *)
(* byte-pacing RoutePacer, and project route cancellation on policy        *)
(* change.                                                                 *)
(*                                                                         *)
(* Plan-3 (full history upload) additions: transient network and offline   *)
(* errors in credential acquisition and on POST hold the shared gate       *)
(* (bumping its epoch) with zero strikes and loop back to the top so       *)
(* BeforeAttempt re-runs; an unconditional final BeforeAttempt and gate    *)
(* check run after credential acquisition and the pacing wait, right       *)
(* before the POST; and a laptop wake jumps the wall clock so every        *)
(* min(wall, mono) wait expires at once.                                   *)
(*                                                                         *)
(* Sync commit: bebf2e5e2c040678989da465e508d54acf7c62d2 for the existing  *)
(* actions; actions marked [plan-3] follow the plan-3 design.              *)
(*                                                                         *)
(* Code map:                                                               *)
(*   EnterTop             internal/history/transport.go:225-235            *)
(*                        internal/history/pacer.go:67-71                  *)
(*   GateSleepWake        internal/history/transport.go:229-235            *)
(*   RunBeforeAttempt     internal/history/transport.go:236-240            *)
(*                        internal/history/session_upload.go:74-105        *)
(*                        internal/history/recheck.go:146-208              *)
(*   CredentialDone       internal/history/transport.go:242-248            *)
(*   ReserveSlot          internal/history/transport.go:249-253            *)
(*                        internal/history/pacer.go:23-39                  *)
(*   ReleaseGatedSlot     internal/history/transport.go:250-253            *)
(*                        internal/history/pacer.go:48-54                  *)
(*   PaceSleepWake        internal/history/transport.go:254-259            *)
(*   AdmitOrRetryPost     internal/history/transport.go:260-275            *)
(*                        (admission decision at line 260; client.Do at    *)
(*                         line 423 runs after p.gate.mu is released)      *)
(*   PostResp200          internal/history/transport.go:292-296            *)
(*   PostResp429          internal/history/transport.go:308-319            *)
(*                        internal/history/retry_wait.go:104-116           *)
(*                        internal/history/pacer.go:73-86                  *)
(*   ThrottleSleepWake    internal/history/transport.go:317-320            *)
(*                        internal/history/pacer.go:88-94                  *)
(*   PropagateRouteStop   internal/history/session_upload.go:188-194,224   *)
(*                        internal/history/session_queue.go:310-329        *)
(*   CancelActiveWorker   internal/history/transport.go:226,231,255,278,317*)
(*   CredentialNetErr     [plan-3] transport_post.go t.credential network/ *)
(*                        5xx retry via waitOfflineOrRetry holding p.gate  *)
(*   PostNetErr           [plan-3] transport_post.go doErr, 302/511 and    *)
(*                        2xx/4xx web page -> waitOffline...              *)
(*   OfflineSleepWake     [plan-3] sleepWallAware wake; continue to top    *)
(*   FinalCheck           [plan-3] RoutePacer.Send: p.gate check + the     *)
(*                        unconditional req.BeforeAttempt before postOnce  *)
(*   FinalSettle          [plan-3] I/O latency of that final BeforeAttempt;*)
(*                        re-reserve the pace slot when it overran it      *)
(*                        (TLC finding: required for NoPacingBurst)        *)
(*   WallClockWake        [plan-3] sleep_detect.go min(wall, mono) wake    *)
(***************************************************************************)
EXTENDS Integers, FiniteSets, TLC

CONSTANTS
    Workers,           \* upload workers sharing one RoutePacer (4 in UploadWorkers)
    Pace,              \* ticks per paced chunk (p.t.paceDuration)
    RetryAfter,        \* ticks of 429 gate backoff (throttle.next)
    Max429,            \* budget of server 429 responses
    ThrottleBudget,    \* per-worker 429 waits before throttleWaitBudget fails
    SlowPreflight,     \* TRUE: clock may advance during credential/preflight I/O
    MaxSlowTicks,      \* bound on slow-preflight ticks
    MaxTime,           \* safety cap on discrete clock now
    AllowPolicyChange, \* TRUE: project policy may change from "v1" to "v2"
    AllowCancel,       \* TRUE: external ctx may cancel mid-upload
    MaxNetErr,         \* [plan-3] budget of transient network/offline errors
    OfflineBackoff,    \* [plan-3] ticks of offline wait held on p.gate
    AllowWake,         \* [plan-3] TRUE: one laptop wake may jump the wall clock
    FinalRecheck,      \* [plan-3] TRUE: real code; FALSE: pre-plan-3 shape kept by the historical bug configs
    Break             \* "none" = real code; see ASSUME for bug/vacuity breaks

ASSUME Pace \in Nat \ {0}
ASSUME RetryAfter \in Nat \ {0}
ASSUME Max429 \in Nat
ASSUME ThrottleBudget \in Nat \ {0}
ASSUME SlowPreflight \in BOOLEAN
ASSUME MaxSlowTicks \in Nat
ASSUME MaxTime \in Nat \ {0}
ASSUME AllowPolicyChange \in BOOLEAN
ASSUME AllowCancel \in BOOLEAN
ASSUME MaxNetErr \in Nat
ASSUME OfflineBackoff \in Nat \ {0}
ASSUME AllowWake \in BOOLEAN
ASSUME FinalRecheck \in BOOLEAN
ASSUME Break \in {
    "none",
    "noGateEpoch",
    "noOverBudgetEpochBump",
    "noGateWaitLoop",
    "reserveBeforePreflight",
    "firstWorkerOnlyRecheck",
    "noPostGateCheck",
    "noGateHold",
    "passedClearsAll",
    "noCredentialRetryGateEpoch",
    "skipRecheckAfterOfflineWake",
    "skipRecheckAfterCredentialOrPace",
    "noReReserveAfterSlowRecheck"
}

MaxEpoch == Max429 + MaxNetErr

TerminalPCs == {"done", "stopped_policy", "cancelled", "throttle_exhausted"}
SleepPCs == {"gateSleep", "paceSleep", "throttleSleep", "offlineSleep"}
AllPCs == {
    "top", "gateSleep", "beforeAttempt", "credential", "reserve",
    "releaseGated", "paceSleep", "finalCheck", "finalSettle", "prePostCheck",
    "inFlight", "throttleSleep", "offlineSleep", "stopping", "stopping_budget"
} \cup TerminalPCs

VARIABLES
    now,                       \* discrete clock (t.now())
    nextAllowed,               \* RoutePacer.nextAllowed
    gateUntil,                 \* pauseGate.until (0 = cleared)
    gateEpoch,                 \* pauseGate.epoch (monotonic 429/offline generation)
    trueGateUntil,             \* ghost: active server Retry-After or offline hold high-water mark
    trueGateEpoch,             \* ghost: total server 429 responses and offline holds observed
    policy,                    \* "v1" (initial) | "v2" (changed)
    policyChangedDuring429,    \* ghost: policy changed while now < trueGateUntil
    routeCancelled,            \* workCtx.Err() != nil (routeStop or external cancel)
    cancelUsed,                \* external cancel fired (budget 1)
    rem429,                    \* remaining server 429 responses
    remSlow,                   \* remaining slow-preflight clock ticks
    pc,                        \* [Workers -> AllPCs]
    wakeAt,                    \* [Workers -> Nat] sleep wake tick (0 when not sleeping)
    slotEnd,                   \* [Workers -> Nat] reserved.end (0 when no slot held)
    holdUntil,                 \* [Workers -> Nat] resumeAt for pauseGate.passed
    throttleCount,             \* [Workers -> 0..ThrottleBudget]
    seenEpoch,                 \* [Workers -> 0..MaxEpoch] gateEpoch snapshot at transport.go:229
    checkedEpoch,              \* [Workers -> -1..MaxEpoch] ghost: trueGateEpoch at last BeforeAttempt
    checkedWhileGated,         \* [Workers -> BOOLEAN] ghost: now < trueGateUntil at last BeforeAttempt
    lastPostTime,              \* ghost: tick of last post admission (-1 before first POST)
    badPostWhileGated,         \* ghost latch: post admission while now < trueGateUntil
    badPostStaleCheck,         \* ghost latch: post admission with stale/gated BeforeAttempt
    badPostAfterPolicy429,     \* ghost latch: post admission after policy changed during 429
    badPacingBurst,            \* ghost latch: post admission within < Pace ticks of previous admission
    badBeforeAttemptWhileGated, \* ghost latch: top-of-loop/gateSleep entered BeforeAttempt while now < trueGateUntil
    remNet,                    \* [plan-3] remaining transient network/offline errors
    wakeUsed,                  \* [plan-3] the one wall-clock wake already happened
    trueOfflineUntil,          \* [plan-3] ghost: active offline hold high-water mark
    policyChangedDuringOffline, \* [plan-3] ghost: policy changed while now < trueOfflineUntil
    staleForPolicy,            \* [plan-3] ghost [Workers -> BOOLEAN]: policy changed after w's BeforeAttempt while w was acquiring its credential or pacing
    badPostAfterPolicyOffline, \* [plan-3] ghost latch: post admission after a policy change during an offline wait
    badPostAfterPolicyCredPace \* [plan-3] ghost latch: post admission with staleForPolicy

clockVars == <<now, nextAllowed, gateUntil, gateEpoch, trueGateUntil, trueGateEpoch>>
envVars == <<policy, policyChangedDuring429, routeCancelled, cancelUsed, rem429, remSlow>>
workerVars == <<pc, wakeAt, slotEnd, holdUntil, throttleCount, seenEpoch, checkedEpoch, checkedWhileGated>>
ghostVars == <<lastPostTime, badPostWhileGated, badPostStaleCheck, badPostAfterPolicy429, badPacingBurst, badBeforeAttemptWhileGated>>
netVars == <<remNet, wakeUsed, trueOfflineUntil, policyChangedDuringOffline, staleForPolicy, badPostAfterPolicyOffline, badPostAfterPolicyCredPace>>
netEnv == <<remNet, wakeUsed, trueOfflineUntil, policyChangedDuringOffline>>
netGhosts == <<badPostAfterPolicyOffline, badPostAfterPolicyCredPace>>
vars == <<clockVars, envVars, workerVars, ghostVars, netVars>>

Perms == Permutations(Workers)

Max(a, b) == IF a >= b THEN a ELSE b
Min(a, b) == IF a <= b THEN a ELSE b

ReleaseSlot(na, end) == IF end > 0 /\ na = end /\ na >= Pace THEN na - Pace ELSE na

AllTerminal == \A w \in Workers : pc[w] \in TerminalPCs

WorkerUrgent(w) ==
    \/ pc[w] \in {"top", "beforeAttempt", "reserve", "releaseGated", "finalCheck", "prePostCheck", "stopping", "stopping_budget"}
    \/ (pc[w] \in {"credential", "finalSettle"} /\ (~SlowPreflight \/ remSlow = 0))
    \/ (pc[w] \in SleepPCs /\ now >= wakeAt[w])
    \/ (routeCancelled /\ pc[w] \in SleepPCs \cup {"inFlight", "credential", "finalSettle"})

AnyUrgent == \E w \in Workers : WorkerUrgent(w)
FutureSleepers == {w \in Workers : pc[w] \in SleepPCs /\ now < wakeAt[w]}
AnyFutureSleeper == FutureSleepers # {}
AnyInCredential == \E w \in Workers : pc[w] \in {"credential", "finalSettle"}

\* The policy-change window the final BeforeAttempt closes: after the
\* worker's top-of-loop BeforeAttempt and before its final one.
CredentialOrPacePCs == {"credential", "reserve", "paceSleep"}

ClearWorkerLocals(w, nextPC) ==
    /\ pc' = [pc EXCEPT ![w] = nextPC]
    /\ wakeAt' = [wakeAt EXCEPT ![w] = 0]
    /\ slotEnd' = [slotEnd EXCEPT ![w] = 0]
    /\ holdUntil' = [holdUntil EXCEPT ![w] = 0]
    /\ seenEpoch' = [seenEpoch EXCEPT ![w] = 0]
    /\ checkedEpoch' = [checkedEpoch EXCEPT ![w] = -1]
    /\ checkedWhileGated' = [checkedWhileGated EXCEPT ![w] = FALSE]
    /\ UNCHANGED throttleCount

GateBlocks(w) ==
    CASE Break \in {"noGateEpoch", "firstWorkerOnlyRecheck"} -> (gateUntil > now)
      [] OTHER -> (gateUntil > now \/ seenEpoch[w] # gateEpoch)

TypeOK ==
    /\ now \in 0..MaxTime
    /\ nextAllowed \in Nat
    /\ gateUntil \in Nat
    /\ gateEpoch \in 0..MaxEpoch
    /\ trueGateUntil \in Nat
    /\ trueGateEpoch \in 0..MaxEpoch
    /\ policy \in {"v1", "v2"}
    /\ policyChangedDuring429 \in BOOLEAN
    /\ routeCancelled \in BOOLEAN
    /\ cancelUsed \in BOOLEAN
    /\ rem429 \in 0..Max429
    /\ remSlow \in 0..MaxSlowTicks
    /\ pc \in [Workers -> AllPCs]
    /\ wakeAt \in [Workers -> Nat]
    /\ slotEnd \in [Workers -> Nat]
    /\ holdUntil \in [Workers -> Nat]
    /\ throttleCount \in [Workers -> 0..ThrottleBudget]
    /\ seenEpoch \in [Workers -> 0..MaxEpoch]
    /\ checkedEpoch \in [Workers -> -1..MaxEpoch]
    /\ checkedWhileGated \in [Workers -> BOOLEAN]
    /\ lastPostTime \in -1..MaxTime
    /\ badPostWhileGated \in BOOLEAN
    /\ badPostStaleCheck \in BOOLEAN
    /\ badPostAfterPolicy429 \in BOOLEAN
    /\ badPacingBurst \in BOOLEAN
    /\ badBeforeAttemptWhileGated \in BOOLEAN
    /\ remNet \in 0..MaxNetErr
    /\ wakeUsed \in BOOLEAN
    /\ trueOfflineUntil \in Nat
    /\ policyChangedDuringOffline \in BOOLEAN
    /\ staleForPolicy \in [Workers -> BOOLEAN]
    /\ badPostAfterPolicyOffline \in BOOLEAN
    /\ badPostAfterPolicyCredPace \in BOOLEAN

-----------------------------------------------------------------------------
(* Safety invariants (checked at post admission, transport.go:260) *)

\* No worker is admitted past transport.go:260 while a 429 or offline gate is
\* active. Requests already admitted before a peer's hold overlap on the wire.
NoPostWhileGateActive == ~badPostWhileGated

\* No worker is admitted past transport.go:260 without a fresh BeforeAttempt
\* after any 429 or offline hold (including over-budget 429s) that occurred
\* while it was mid-preflight or in pace sleep.
RecheckAfterMidPreflight429 == ~badPostStaleCheck

\* Once a project policy change happens during an active 429 Retry-After,
\* zero further POSTs are admitted past transport.go:260 for that project.
NoPostAfterPolicyChangeDuring429 == ~badPostAfterPolicy429

\* Slow preflight delays cannot collapse paced admissions into a burst (< Pace).
NoPacingBurst == ~badPacingBurst

\* Top-of-loop gate sleep loops via continue (transport.go:234) so a worker
\* never enters BeforeAttempt while an overlapping 429 gate is still active.
NoBeforeAttemptEnteredWhileGated == ~badBeforeAttemptWhileGated

\* [plan-3] Once a project policy changes while any worker is held in an
\* offline wait (network error, wake without network, captive portal, or a
\* transient credential failure), zero further POSTs are admitted for that
\* project.
NoPostAfterPolicyChangeDuringOfflineWait == ~badPostAfterPolicyOffline

\* [plan-3] A policy change that lands while a worker acquires its credential
\* (a slow successful OAuth refresh included) or waits on its pace slot, even
\* with zero pacing debt, never lets that worker POST: the final
\* BeforeAttempt right before postOnce catches it.
NoPostAfterPolicyChangeAfterCredentialOrPace == ~badPostAfterPolicyCredPace

-----------------------------------------------------------------------------
(* Initial state *)

Init ==
    /\ now = 0
    /\ nextAllowed = 0
    /\ gateUntil = 0
    /\ gateEpoch = 0
    /\ trueGateUntil = 0
    /\ trueGateEpoch = 0
    /\ policy = "v1"
    /\ policyChangedDuring429 = FALSE
    /\ routeCancelled = FALSE
    /\ cancelUsed = FALSE
    /\ rem429 = Max429
    /\ remSlow = IF SlowPreflight THEN MaxSlowTicks ELSE 0
    /\ pc = [w \in Workers |-> "top"]
    /\ wakeAt = [w \in Workers |-> 0]
    /\ slotEnd = [w \in Workers |-> 0]
    /\ holdUntil = [w \in Workers |-> 0]
    /\ throttleCount = [w \in Workers |-> 0]
    /\ seenEpoch = [w \in Workers |-> 0]
    /\ checkedEpoch = [w \in Workers |-> -1]
    /\ checkedWhileGated = [w \in Workers |-> FALSE]
    /\ lastPostTime = -1
    /\ badPostWhileGated = FALSE
    /\ badPostStaleCheck = FALSE
    /\ badPostAfterPolicy429 = FALSE
    /\ badPacingBurst = FALSE
    /\ badBeforeAttemptWhileGated = FALSE
    /\ remNet = MaxNetErr
    /\ wakeUsed = FALSE
    /\ trueOfflineUntil = 0
    /\ policyChangedDuringOffline = FALSE
    /\ staleForPolicy = [w \in Workers |-> FALSE]
    /\ badPostAfterPolicyOffline = FALSE
    /\ badPostAfterPolicyCredPace = FALSE

-----------------------------------------------------------------------------
(* Worker transitions *)

EnterTopW(w) ==
    /\ pc[w] = "top"
    /\ IF routeCancelled
       THEN /\ ClearWorkerLocals(w, "cancelled")
            /\ UNCHANGED <<clockVars, envVars, ghostVars, netVars>>
       ELSE IF Break = "reserveBeforePreflight"
            THEN /\ pc' = [pc EXCEPT ![w] = "reserve"]
                 /\ UNCHANGED <<clockVars, envVars, wakeAt, slotEnd, holdUntil, throttleCount, seenEpoch, checkedEpoch, checkedWhileGated, ghostVars, netVars>>
            ELSE LET snapEpoch == IF Break \in {"noGateEpoch", "firstWorkerOnlyRecheck"} THEN 0 ELSE gateEpoch
                 IN
                 IF gateUntil > now
                 THEN /\ pc' = [pc EXCEPT ![w] = "gateSleep"]
                      /\ wakeAt' = [wakeAt EXCEPT ![w] = gateUntil]
                      /\ seenEpoch' = [seenEpoch EXCEPT ![w] = snapEpoch]
                      /\ UNCHANGED <<clockVars, envVars, slotEnd, holdUntil, throttleCount, checkedEpoch, checkedWhileGated, ghostVars, netVars>>
                 ELSE /\ pc' = [pc EXCEPT ![w] = "beforeAttempt"]
                      /\ seenEpoch' = [seenEpoch EXCEPT ![w] = snapEpoch]
                      /\ badBeforeAttemptWhileGated' = (badBeforeAttemptWhileGated \/ (now < trueGateUntil))
                      /\ UNCHANGED <<clockVars, envVars, wakeAt, slotEnd, holdUntil, throttleCount, checkedEpoch, checkedWhileGated, lastPostTime, badPostWhileGated, badPostStaleCheck, badPostAfterPolicy429, badPacingBurst, netVars>>

GateSleepWakeW(w) ==
    /\ pc[w] = "gateSleep"
    /\ now >= wakeAt[w]
    /\ IF routeCancelled
       THEN /\ ClearWorkerLocals(w, "cancelled")
            /\ UNCHANGED <<clockVars, envVars, ghostVars, netVars>>
       ELSE IF Break \in {"noGateWaitLoop", "noGateEpoch", "firstWorkerOnlyRecheck"}
            THEN /\ pc' = [pc EXCEPT ![w] = "beforeAttempt"]
                 /\ wakeAt' = [wakeAt EXCEPT ![w] = 0]
                 /\ badBeforeAttemptWhileGated' = (badBeforeAttemptWhileGated \/ (now < trueGateUntil))
                 /\ UNCHANGED <<clockVars, envVars, slotEnd, holdUntil, throttleCount, seenEpoch, checkedEpoch, checkedWhileGated, lastPostTime, badPostWhileGated, badPostStaleCheck, badPostAfterPolicy429, badPacingBurst, netVars>>
            ELSE /\ pc' = [pc EXCEPT ![w] = "top"]
                 /\ wakeAt' = [wakeAt EXCEPT ![w] = 0]
                 /\ UNCHANGED <<clockVars, envVars, slotEnd, holdUntil, throttleCount, seenEpoch, checkedEpoch, checkedWhileGated, ghostVars, netVars>>

RunBeforeAttemptW(w) ==
    /\ pc[w] = "beforeAttempt"
    /\ IF routeCancelled
       THEN /\ nextAllowed' = ReleaseSlot(nextAllowed, slotEnd[w])
            /\ ClearWorkerLocals(w, "cancelled")
            /\ UNCHANGED <<now, gateUntil, gateEpoch, trueGateUntil, trueGateEpoch, envVars, ghostVars, netVars>>
       ELSE IF policy = "v2"
            THEN /\ nextAllowed' = ReleaseSlot(nextAllowed, slotEnd[w])
                 /\ ClearWorkerLocals(w, "stopping")
                 /\ UNCHANGED <<now, gateUntil, gateEpoch, trueGateUntil, trueGateEpoch, envVars, ghostVars, netVars>>
            ELSE /\ pc' = [pc EXCEPT ![w] = "credential"]
                 /\ checkedEpoch' = [checkedEpoch EXCEPT ![w] = trueGateEpoch]
                 /\ checkedWhileGated' = [checkedWhileGated EXCEPT ![w] = (now < trueGateUntil)]
                 /\ staleForPolicy' = [staleForPolicy EXCEPT ![w] = FALSE]
                 /\ UNCHANGED <<clockVars, envVars, wakeAt, slotEnd, holdUntil, throttleCount, seenEpoch, ghostVars, netEnv, netGhosts>>

CredentialDoneW(w) ==
    /\ pc[w] = "credential"
    /\ IF routeCancelled
       THEN /\ nextAllowed' = ReleaseSlot(nextAllowed, slotEnd[w])
            /\ ClearWorkerLocals(w, "cancelled")
            /\ UNCHANGED <<now, gateUntil, gateEpoch, trueGateUntil, trueGateEpoch, envVars, ghostVars, netVars>>
       ELSE /\ pc' = [pc EXCEPT ![w] = IF Break = "reserveBeforePreflight" THEN "prePostCheck" ELSE "reserve"]
            /\ UNCHANGED <<clockVars, envVars, wakeAt, slotEnd, holdUntil, throttleCount, seenEpoch, checkedEpoch, checkedWhileGated, ghostVars, netVars>>

\* [plan-3] OfflineHold(w): waitOfflineOrRetry holds p.gate for the offline
\* backoff (bumping its epoch, zero strikes) and sleeps on it.
OfflineHold(w, bumpEpoch) ==
    LET resumeAt == now + OfflineBackoff IN
    /\ remNet' = remNet - 1
    /\ trueGateEpoch' = trueGateEpoch + 1
    /\ trueGateUntil' = Max(trueGateUntil, resumeAt)
    /\ trueOfflineUntil' = Max(trueOfflineUntil, resumeAt)
    /\ gateEpoch' = IF bumpEpoch THEN gateEpoch + 1 ELSE gateEpoch
    /\ gateUntil' = IF bumpEpoch THEN Max(gateUntil, resumeAt) ELSE gateUntil
    /\ holdUntil' = [holdUntil EXCEPT ![w] = IF bumpEpoch THEN resumeAt ELSE 0]
    /\ wakeAt' = [wakeAt EXCEPT ![w] = resumeAt]
    /\ pc' = [pc EXCEPT ![w] = "offlineSleep"]

\* [plan-3] t.credential() hits a genuine network or 5xx error.
CredentialNetErrW(w) ==
    /\ pc[w] = "credential"
    /\ ~routeCancelled
    /\ remNet > 0
    /\ OfflineHold(w, Break # "noCredentialRetryGateEpoch")
    /\ nextAllowed' = ReleaseSlot(nextAllowed, slotEnd[w])
    /\ slotEnd' = [slotEnd EXCEPT ![w] = 0]
    /\ UNCHANGED <<now, envVars, throttleCount, seenEpoch, checkedEpoch, checkedWhileGated, ghostVars, wakeUsed, policyChangedDuringOffline, staleForPolicy, netGhosts>>

ReserveSlotW(w) ==
    /\ pc[w] = "reserve"
    /\ LET baseStart == Max(now, nextAllowed)
           until == gateUntil
           start == Max(baseStart, until)
           newEnd == start + Pace
           isGated ==
               CASE Break = "noGateEpoch" -> (until > now)
                 [] Break = "firstWorkerOnlyRecheck" -> (until > baseStart)
                 [] OTHER -> (until > now \/ seenEpoch[w] # gateEpoch)
       IN
       /\ nextAllowed' = newEnd
       /\ slotEnd' = [slotEnd EXCEPT ![w] = newEnd]
       /\ IF Break = "reserveBeforePreflight"
          THEN IF start > now
               THEN /\ pc' = [pc EXCEPT ![w] = "paceSleep"]
                    /\ wakeAt' = [wakeAt EXCEPT ![w] = start]
               ELSE /\ pc' = [pc EXCEPT ![w] = "beforeAttempt"]
                    /\ wakeAt' = [wakeAt EXCEPT ![w] = 0]
          ELSE IF isGated
               THEN /\ pc' = [pc EXCEPT ![w] = "releaseGated"]
                    /\ wakeAt' = [wakeAt EXCEPT ![w] = 0]
               ELSE IF start > now
                    THEN /\ pc' = [pc EXCEPT ![w] = "paceSleep"]
                         /\ wakeAt' = [wakeAt EXCEPT ![w] = start]
                    ELSE /\ pc' = [pc EXCEPT ![w] = "finalCheck"]
                         /\ wakeAt' = [wakeAt EXCEPT ![w] = 0]
       /\ UNCHANGED <<now, gateUntil, gateEpoch, trueGateUntil, trueGateEpoch, envVars, holdUntil, throttleCount, seenEpoch, checkedEpoch, checkedWhileGated, ghostVars, netVars>>

ReleaseGatedSlotW(w) ==
    /\ pc[w] = "releaseGated"
    /\ nextAllowed' = ReleaseSlot(nextAllowed, slotEnd[w])
    /\ slotEnd' = [slotEnd EXCEPT ![w] = 0]
    /\ pc' = [pc EXCEPT ![w] = "top"]
    /\ UNCHANGED <<now, gateUntil, gateEpoch, trueGateUntil, trueGateEpoch, envVars, wakeAt, holdUntil, throttleCount, seenEpoch, checkedEpoch, checkedWhileGated, ghostVars, netVars>>

PaceSleepWakeW(w) ==
    /\ pc[w] = "paceSleep"
    /\ now >= wakeAt[w]
    /\ IF routeCancelled
       THEN /\ nextAllowed' = ReleaseSlot(nextAllowed, slotEnd[w])
            /\ ClearWorkerLocals(w, "cancelled")
            /\ UNCHANGED <<now, gateUntil, gateEpoch, trueGateUntil, trueGateEpoch, envVars, ghostVars, netVars>>
       ELSE /\ pc' = [pc EXCEPT ![w] = IF Break = "reserveBeforePreflight" THEN "beforeAttempt" ELSE "finalCheck"]
            /\ wakeAt' = [wakeAt EXCEPT ![w] = 0]
            /\ UNCHANGED <<clockVars, envVars, slotEnd, holdUntil, throttleCount, seenEpoch, checkedEpoch, checkedWhileGated, ghostVars, netVars>>

\* [plan-3] After credential acquisition and the pacing wait, RoutePacer.Send
\* re-checks p.gate and unconditionally re-runs req.BeforeAttempt.
FinalCheckW(w) ==
    /\ pc[w] = "finalCheck"
    /\ IF routeCancelled
       THEN /\ nextAllowed' = ReleaseSlot(nextAllowed, slotEnd[w])
            /\ ClearWorkerLocals(w, "cancelled")
            /\ UNCHANGED <<now, gateUntil, gateEpoch, trueGateUntil, trueGateEpoch, envVars, ghostVars, netVars>>
       ELSE IF Break = "skipRecheckAfterCredentialOrPace" \/ ~FinalRecheck
       THEN /\ pc' = [pc EXCEPT ![w] = "prePostCheck"]
            /\ UNCHANGED <<clockVars, envVars, wakeAt, slotEnd, holdUntil, throttleCount, seenEpoch, checkedEpoch, checkedWhileGated, ghostVars, netVars>>
       ELSE IF GateBlocks(w)
       THEN /\ nextAllowed' = ReleaseSlot(nextAllowed, slotEnd[w])
            /\ slotEnd' = [slotEnd EXCEPT ![w] = 0]
            /\ pc' = [pc EXCEPT ![w] = "top"]
            /\ UNCHANGED <<now, gateUntil, gateEpoch, trueGateUntil, trueGateEpoch, envVars, wakeAt, holdUntil, throttleCount, seenEpoch, checkedEpoch, checkedWhileGated, ghostVars, netVars>>
       ELSE IF policy = "v2"
       THEN /\ nextAllowed' = ReleaseSlot(nextAllowed, slotEnd[w])
            /\ ClearWorkerLocals(w, "stopping")
            /\ UNCHANGED <<now, gateUntil, gateEpoch, trueGateUntil, trueGateEpoch, envVars, ghostVars, netVars>>
       ELSE /\ pc' = [pc EXCEPT ![w] = "finalSettle"]
            /\ checkedEpoch' = [checkedEpoch EXCEPT ![w] = trueGateEpoch]
            /\ checkedWhileGated' = [checkedWhileGated EXCEPT ![w] = (now < trueGateUntil)]
            /\ staleForPolicy' = [staleForPolicy EXCEPT ![w] = FALSE]
            /\ UNCHANGED <<clockVars, envVars, wakeAt, slotEnd, holdUntil, throttleCount, seenEpoch, ghostVars, netEnv, netGhosts>>

\* [plan-3] The final BeforeAttempt's stat/recheck I/O completes. If that I/O
\* ran past the start of the worker's reserved pace slot, the worker releases
\* the slot and reserves a new one (then re-runs the final check) instead of
\* posting late into a peer's slot. Without this re-reserve
\* (Break = "noReReserveAfterSlowRecheck", the plan-3 text as written) a slow
\* final recheck collapses two admissions into one tick (NoPacingBurst), the
\* same failure as the historical reserveBeforePreflight bug.
FinalSettleW(w) ==
    /\ pc[w] = "finalSettle"
    /\ IF routeCancelled
       THEN /\ nextAllowed' = ReleaseSlot(nextAllowed, slotEnd[w])
            /\ ClearWorkerLocals(w, "cancelled")
            /\ UNCHANGED <<now, gateUntil, gateEpoch, trueGateUntil, trueGateEpoch, envVars, ghostVars, netVars>>
       ELSE IF Break # "noReReserveAfterSlowRecheck" /\ now > slotEnd[w] - Pace
       THEN /\ nextAllowed' = ReleaseSlot(nextAllowed, slotEnd[w])
            /\ slotEnd' = [slotEnd EXCEPT ![w] = 0]
            /\ pc' = [pc EXCEPT ![w] = "reserve"]
            /\ UNCHANGED <<now, gateUntil, gateEpoch, trueGateUntil, trueGateEpoch, envVars, wakeAt, holdUntil, throttleCount, seenEpoch, checkedEpoch, checkedWhileGated, ghostVars, netVars>>
       ELSE /\ pc' = [pc EXCEPT ![w] = "prePostCheck"]
            /\ UNCHANGED <<clockVars, envVars, wakeAt, slotEnd, holdUntil, throttleCount, seenEpoch, checkedEpoch, checkedWhileGated, ghostVars, netVars>>

AdmitOrRetryPostW(w) ==
    /\ pc[w] = "prePostCheck"
    /\ LET mustRetry ==
               CASE Break = "noPostGateCheck" -> FALSE
                 [] OTHER -> GateBlocks(w)
       IN
       IF mustRetry
       THEN /\ nextAllowed' = ReleaseSlot(nextAllowed, slotEnd[w])
            /\ slotEnd' = [slotEnd EXCEPT ![w] = 0]
            /\ pc' = [pc EXCEPT ![w] = "top"]
            /\ UNCHANGED <<now, gateUntil, gateEpoch, trueGateUntil, trueGateEpoch, envVars, wakeAt, holdUntil, throttleCount, seenEpoch, checkedEpoch, checkedWhileGated, ghostVars, netVars>>
       ELSE IF routeCancelled
            THEN /\ ClearWorkerLocals(w, "cancelled")
                 /\ UNCHANGED <<clockVars, envVars, ghostVars, netVars>>
            ELSE /\ pc' = [pc EXCEPT ![w] = "inFlight"]
                 /\ slotEnd' = [slotEnd EXCEPT ![w] = 0]
                 /\ lastPostTime' = now
                 /\ badPostWhileGated' = (badPostWhileGated \/ (now < trueGateUntil))
                 /\ badPostStaleCheck' = (badPostStaleCheck \/ (checkedEpoch[w] < trueGateEpoch \/ checkedWhileGated[w]))
                 /\ badPostAfterPolicy429' = (badPostAfterPolicy429 \/ policyChangedDuring429)
                 /\ badPacingBurst' = (badPacingBurst \/ (lastPostTime # -1 /\ now - lastPostTime < Pace))
                 /\ badPostAfterPolicyOffline' = (badPostAfterPolicyOffline \/ policyChangedDuringOffline)
                 /\ badPostAfterPolicyCredPace' = (badPostAfterPolicyCredPace \/ staleForPolicy[w])
                 /\ UNCHANGED <<clockVars, envVars, wakeAt, holdUntil, throttleCount, seenEpoch, checkedEpoch, checkedWhileGated, badBeforeAttemptWhileGated, netEnv, staleForPolicy>>

PostResp200W(w) ==
    /\ pc[w] = "inFlight"
    /\ ~routeCancelled
    /\ ClearWorkerLocals(w, "done")
    /\ UNCHANGED <<clockVars, envVars, ghostVars, netVars>>

PostResp429W(w) ==
    /\ pc[w] = "inFlight"
    /\ ~routeCancelled
    /\ rem429 > 0
    /\ rem429' = rem429 - 1
    /\ trueGateEpoch' = trueGateEpoch + 1
    /\ IF throttleCount[w] >= ThrottleBudget
       THEN /\ gateEpoch' = IF Break \in {"noGateEpoch", "noOverBudgetEpochBump", "firstWorkerOnlyRecheck"} THEN gateEpoch ELSE gateEpoch + 1
            /\ ClearWorkerLocals(w, "stopping_budget")
            /\ UNCHANGED <<now, nextAllowed, gateUntil, trueGateUntil, policy, policyChangedDuring429, routeCancelled, cancelUsed, remSlow, ghostVars, netVars>>
       ELSE LET resumeAt == now + RetryAfter
            IN
            /\ throttleCount' = [throttleCount EXCEPT ![w] = @ + 1]
            /\ trueGateUntil' = Max(trueGateUntil, resumeAt)
            /\ gateEpoch' = IF Break = "noGateEpoch" THEN gateEpoch ELSE gateEpoch + 1
            /\ gateUntil' = IF Break = "noGateHold" THEN gateUntil ELSE Max(gateUntil, resumeAt)
            /\ holdUntil' = [holdUntil EXCEPT ![w] = resumeAt]
            /\ wakeAt' = [wakeAt EXCEPT ![w] = resumeAt]
            /\ pc' = [pc EXCEPT ![w] = "throttleSleep"]
            /\ UNCHANGED <<now, nextAllowed, policy, policyChangedDuring429, routeCancelled, cancelUsed, remSlow, slotEnd, seenEpoch, checkedEpoch, checkedWhileGated, ghostVars, netVars>>

\* [plan-3] The POST failed on the network (DNS, dial, reset, timeout), on a
\* captive portal (302, 511, or a web page with a 2xx or a 4xx other than
\* 408, 413 and 429; a background run stops the project on a 4xx page
\* instead), or right after a wake without
\* network: waitOfflineOrRetry holds p.gate with zero strikes.
PostNetErrW(w) ==
    /\ pc[w] = "inFlight"
    /\ ~routeCancelled
    /\ remNet > 0
    /\ OfflineHold(w, TRUE)
    /\ UNCHANGED <<now, nextAllowed, envVars, slotEnd, throttleCount, seenEpoch, checkedEpoch, checkedWhileGated, ghostVars, wakeUsed, policyChangedDuringOffline, staleForPolicy, netGhosts>>

ThrottleSleepWakeW(w) ==
    /\ pc[w] = "throttleSleep"
    /\ now >= wakeAt[w]
    /\ IF routeCancelled
       THEN /\ ClearWorkerLocals(w, "cancelled")
            /\ UNCHANGED <<clockVars, envVars, ghostVars, netVars>>
       ELSE /\ gateUntil' =
                 IF Break = "passedClearsAll"
                 THEN 0
                 ELSE IF gateUntil = holdUntil[w] THEN 0 ELSE gateUntil
            /\ holdUntil' = [holdUntil EXCEPT ![w] = 0]
            /\ wakeAt' = [wakeAt EXCEPT ![w] = 0]
            /\ pc' = [pc EXCEPT ![w] = "top"]
            /\ UNCHANGED <<now, nextAllowed, gateEpoch, trueGateUntil, trueGateEpoch, envVars, slotEnd, throttleCount, seenEpoch, checkedEpoch, checkedWhileGated, ghostVars, netVars>>

\* [plan-3] The offline wait ends (wall or monotonic deadline): pauseGate.passed
\* and continue to the top so BeforeAttempt re-runs before any retry.
OfflineSleepWakeW(w) ==
    /\ pc[w] = "offlineSleep"
    /\ now >= wakeAt[w]
    /\ IF routeCancelled
       THEN /\ ClearWorkerLocals(w, "cancelled")
            /\ UNCHANGED <<clockVars, envVars, ghostVars, netVars>>
       ELSE /\ gateUntil' = IF holdUntil[w] > 0 /\ gateUntil = holdUntil[w] THEN 0 ELSE gateUntil
            /\ holdUntil' = [holdUntil EXCEPT ![w] = 0]
            /\ wakeAt' = [wakeAt EXCEPT ![w] = 0]
            /\ IF Break = "skipRecheckAfterOfflineWake"
               THEN /\ pc' = [pc EXCEPT ![w] = "prePostCheck"]
                    /\ seenEpoch' = [seenEpoch EXCEPT ![w] = gateEpoch]
               ELSE /\ pc' = [pc EXCEPT ![w] = "top"]
                    /\ UNCHANGED seenEpoch
            /\ UNCHANGED <<now, nextAllowed, gateEpoch, trueGateUntil, trueGateEpoch, envVars, slotEnd, throttleCount, checkedEpoch, checkedWhileGated, ghostVars, netVars>>

PropagateRouteStopW(w) ==
    /\ pc[w] \in {"stopping", "stopping_budget"}
    /\ routeCancelled' = TRUE
    /\ ClearWorkerLocals(w, IF pc[w] = "stopping" THEN "stopped_policy" ELSE "throttle_exhausted")
    /\ UNCHANGED <<clockVars, policy, policyChangedDuring429, cancelUsed, rem429, remSlow, ghostVars, netVars>>

CancelActiveWorkerW(w) ==
    /\ routeCancelled
    /\ pc[w] \in SleepPCs \cup {"inFlight", "credential", "finalSettle"}
    /\ nextAllowed' = IF pc[w] \in {"paceSleep", "credential", "finalSettle"} THEN ReleaseSlot(nextAllowed, slotEnd[w]) ELSE nextAllowed
    /\ ClearWorkerLocals(w, "cancelled")
    /\ UNCHANGED <<now, gateUntil, gateEpoch, trueGateUntil, trueGateEpoch, envVars, ghostVars, netVars>>

-----------------------------------------------------------------------------
(* Named top-level actions for TLC and statechart traces *)

EnterTop == \E w \in Workers : EnterTopW(w)
GateSleepWake == \E w \in Workers : GateSleepWakeW(w)
RunBeforeAttempt == \E w \in Workers : RunBeforeAttemptW(w)
CredentialDone == \E w \in Workers : CredentialDoneW(w)
CredentialNetErr == \E w \in Workers : CredentialNetErrW(w)
ReserveSlot == \E w \in Workers : ReserveSlotW(w)
ReleaseGatedSlot == \E w \in Workers : ReleaseGatedSlotW(w)
PaceSleepWake == \E w \in Workers : PaceSleepWakeW(w)
FinalCheck == \E w \in Workers : FinalCheckW(w)
FinalSettle == \E w \in Workers : FinalSettleW(w)
AdmitOrRetryPost == \E w \in Workers : AdmitOrRetryPostW(w)
PostResp200 == \E w \in Workers : PostResp200W(w)
PostResp429 == \E w \in Workers : PostResp429W(w)
PostNetErr == \E w \in Workers : PostNetErrW(w)
ThrottleSleepWake == \E w \in Workers : ThrottleSleepWakeW(w)
OfflineSleepWake == \E w \in Workers : OfflineSleepWakeW(w)
PropagateRouteStop == \E w \in Workers : PropagateRouteStopW(w)
CancelActiveWorker == \E w \in Workers : CancelActiveWorkerW(w)

PolicyChange ==
    /\ AllowPolicyChange
    /\ policy = "v1"
    /\ ~AllTerminal
    /\ policy' = "v2"
    /\ policyChangedDuring429' = (now < trueGateUntil)
    /\ policyChangedDuringOffline' = (now < trueOfflineUntil)
    /\ staleForPolicy' = [w \in Workers |-> staleForPolicy[w] \/ pc[w] \in CredentialOrPacePCs]
    /\ UNCHANGED <<clockVars, routeCancelled, cancelUsed, rem429, remSlow, workerVars, ghostVars, remNet, wakeUsed, trueOfflineUntil, netGhosts>>

ExternalCancel ==
    /\ AllowCancel
    /\ ~cancelUsed
    /\ ~routeCancelled
    /\ ~AllTerminal
    /\ routeCancelled' = TRUE
    /\ cancelUsed' = TRUE
    /\ UNCHANGED <<clockVars, policy, policyChangedDuring429, rem429, remSlow, workerVars, ghostVars, netVars>>

Tick ==
    /\ ~AllTerminal
    /\ now < MaxTime
    /\ ~AnyUrgent
    /\ (AnyFutureSleeper \/ (SlowPreflight /\ remSlow > 0 /\ AnyInCredential))
    /\ now' = now + 1
    /\ remSlow' = IF SlowPreflight /\ AnyInCredential /\ remSlow > 0 THEN remSlow - 1 ELSE remSlow
    /\ UNCHANGED <<nextAllowed, gateUntil, gateEpoch, trueGateUntil, trueGateEpoch, policy, policyChangedDuring429, routeCancelled, cancelUsed, rem429, workerVars, ghostVars, netVars>>

\* [plan-3] Lid closed and reopened: the wall clock jumps past every pending
\* deadline at once; sleepWallAware wakes on min(wall, mono) and fires onWake.
WallClockWake ==
    /\ AllowWake
    /\ ~wakeUsed
    /\ ~AllTerminal
    /\ ~AnyUrgent
    /\ AnyFutureSleeper
    /\ LET latest == CHOOSE t \in {wakeAt[v] : v \in FutureSleepers} : \A v \in FutureSleepers : wakeAt[v] <= t
       IN now' = Min(MaxTime, latest)
    /\ wakeUsed' = TRUE
    /\ UNCHANGED <<nextAllowed, gateUntil, gateEpoch, trueGateUntil, trueGateEpoch, envVars, workerVars, ghostVars, remNet, trueOfflineUntil, policyChangedDuringOffline, staleForPolicy, netGhosts>>

Terminated ==
    /\ AllTerminal
    /\ UNCHANGED vars

Next ==
    \/ EnterTop
    \/ GateSleepWake
    \/ RunBeforeAttempt
    \/ CredentialDone
    \/ CredentialNetErr
    \/ ReserveSlot
    \/ ReleaseGatedSlot
    \/ PaceSleepWake
    \/ FinalCheck
    \/ FinalSettle
    \/ AdmitOrRetryPost
    \/ PostResp200
    \/ PostResp429
    \/ PostNetErr
    \/ ThrottleSleepWake
    \/ OfflineSleepWake
    \/ PropagateRouteStop
    \/ CancelActiveWorker
    \/ PolicyChange
    \/ ExternalCancel
    \/ Tick
    \/ WallClockWake
    \/ Terminated

-----------------------------------------------------------------------------
(* Specifications and liveness *)

WorkerProgress(w) ==
    \/ EnterTopW(w)
    \/ GateSleepWakeW(w)
    \/ RunBeforeAttemptW(w)
    \/ CredentialDoneW(w)
    \/ ReserveSlotW(w)
    \/ ReleaseGatedSlotW(w)
    \/ PaceSleepWakeW(w)
    \/ FinalCheckW(w)
    \/ FinalSettleW(w)
    \/ AdmitOrRetryPostW(w)
    \/ PostResp200W(w)
    \/ ThrottleSleepWakeW(w)
    \/ OfflineSleepWakeW(w)
    \/ PropagateRouteStopW(w)
    \/ CancelActiveWorkerW(w)

Spec == Init /\ [][Next]_vars

LiveSpec ==
    /\ Spec
    /\ \A w \in Workers : WF_vars(WorkerProgress(w))
    /\ WF_vars(Tick)

\* Every worker eventually completes or terminates cleanly on cancel/policy/budget.
AllWorkersTerminate == <>(AllTerminal)

\* When no policy change or external cancel occurs, 429s fit budget, and the
\* network recovers after at most MaxNetErr offline holds (zero strikes),
\* all uploads succeed.
AllUploadsComplete ==
    (~AllowPolicyChange /\ ~AllowCancel /\ Max429 <= ThrottleBudget) =>
        <>(\A w \in Workers : pc[w] = "done")

=============================================================================
