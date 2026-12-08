------------------------ MODULE HistoryUploadTransport ------------------------
(***************************************************************************)
(* Concurrent historical session upload transport, shared 429 pauseGate    *)
(* with monotonic epoch counter, BeforeAttempt/credential preflight,       *)
(* byte-pacing RoutePacer, and project route cancellation on policy        *)
(* change.                                                                 *)
(*                                                                         *)
(* Sync commit: bebf2e5e2c040678989da465e508d54acf7c62d2.                  *)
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
    Break              \* "none" = real code; see ASSUME for bug/vacuity breaks

ASSUME Pace \in Nat \ {0}
ASSUME RetryAfter \in Nat \ {0}
ASSUME Max429 \in Nat
ASSUME ThrottleBudget \in Nat \ {0}
ASSUME SlowPreflight \in BOOLEAN
ASSUME MaxSlowTicks \in Nat
ASSUME MaxTime \in Nat \ {0}
ASSUME AllowPolicyChange \in BOOLEAN
ASSUME AllowCancel \in BOOLEAN
ASSUME Break \in {
    "none",
    "noGateEpoch",
    "noOverBudgetEpochBump",
    "noGateWaitLoop",
    "reserveBeforePreflight",
    "firstWorkerOnlyRecheck",
    "noPostGateCheck",
    "noGateHold",
    "passedClearsAll"
}

TerminalPCs == {"done", "stopped_policy", "cancelled", "throttle_exhausted"}
AllPCs == {
    "top", "gateSleep", "beforeAttempt", "credential", "reserve",
    "releaseGated", "paceSleep", "prePostCheck", "inFlight",
    "throttleSleep", "stopping", "stopping_budget"
} \cup TerminalPCs

VARIABLES
    now,                       \* discrete clock (t.now())
    nextAllowed,               \* RoutePacer.nextAllowed
    gateUntil,                 \* pauseGate.until (0 = cleared)
    gateEpoch,                 \* pauseGate.epoch (monotonic 429 generation)
    trueGateUntil,             \* ghost: active server Retry-After high-water mark
    trueGateEpoch,             \* ghost: total server 429 responses observed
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
    seenEpoch,                 \* [Workers -> 0..Max429] gateEpoch snapshot at transport.go:229
    checkedEpoch,              \* [Workers -> -1..Max429] ghost: trueGateEpoch at last BeforeAttempt
    checkedWhileGated,         \* [Workers -> BOOLEAN] ghost: now < trueGateUntil at last BeforeAttempt
    lastPostTime,              \* ghost: tick of last post admission (-1 before first POST)
    badPostWhileGated,         \* ghost latch: post admission while now < trueGateUntil
    badPostStaleCheck,         \* ghost latch: post admission with stale/gated BeforeAttempt
    badPostAfterPolicy429,     \* ghost latch: post admission after policy changed during 429
    badPacingBurst,            \* ghost latch: post admission within < Pace ticks of previous admission
    badBeforeAttemptWhileGated \* ghost latch: top-of-loop/gateSleep entered BeforeAttempt while now < trueGateUntil

clockVars == <<now, nextAllowed, gateUntil, gateEpoch, trueGateUntil, trueGateEpoch>>
envVars == <<policy, policyChangedDuring429, routeCancelled, cancelUsed, rem429, remSlow>>
workerVars == <<pc, wakeAt, slotEnd, holdUntil, throttleCount, seenEpoch, checkedEpoch, checkedWhileGated>>
ghostVars == <<lastPostTime, badPostWhileGated, badPostStaleCheck, badPostAfterPolicy429, badPacingBurst, badBeforeAttemptWhileGated>>
vars == <<clockVars, envVars, workerVars, ghostVars>>

Perms == Permutations(Workers)

Max(a, b) == IF a >= b THEN a ELSE b

ReleaseSlot(na, end) == IF end > 0 /\ na = end /\ na >= Pace THEN na - Pace ELSE na

AllTerminal == \A w \in Workers : pc[w] \in TerminalPCs

WorkerUrgent(w) ==
    \/ pc[w] \in {"top", "beforeAttempt", "reserve", "releaseGated", "prePostCheck", "stopping", "stopping_budget"}
    \/ (pc[w] = "credential" /\ (~SlowPreflight \/ remSlow = 0))
    \/ (pc[w] \in {"gateSleep", "paceSleep", "throttleSleep"} /\ now >= wakeAt[w])
    \/ (routeCancelled /\ pc[w] \in {"gateSleep", "paceSleep", "throttleSleep", "inFlight", "credential"})

AnyUrgent == \E w \in Workers : WorkerUrgent(w)
AnyFutureSleeper == \E w \in Workers : pc[w] \in {"gateSleep", "paceSleep", "throttleSleep"} /\ now < wakeAt[w]
AnyInCredential == \E w \in Workers : pc[w] = "credential"

ClearWorkerLocals(w, nextPC) ==
    /\ pc' = [pc EXCEPT ![w] = nextPC]
    /\ wakeAt' = [wakeAt EXCEPT ![w] = 0]
    /\ slotEnd' = [slotEnd EXCEPT ![w] = 0]
    /\ holdUntil' = [holdUntil EXCEPT ![w] = 0]
    /\ seenEpoch' = [seenEpoch EXCEPT ![w] = 0]
    /\ checkedEpoch' = [checkedEpoch EXCEPT ![w] = -1]
    /\ checkedWhileGated' = [checkedWhileGated EXCEPT ![w] = FALSE]
    /\ UNCHANGED throttleCount

TypeOK ==
    /\ now \in 0..MaxTime
    /\ nextAllowed \in Nat
    /\ gateUntil \in Nat
    /\ gateEpoch \in 0..Max429
    /\ trueGateUntil \in Nat
    /\ trueGateEpoch \in 0..Max429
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
    /\ seenEpoch \in [Workers -> 0..Max429]
    /\ checkedEpoch \in [Workers -> -1..Max429]
    /\ checkedWhileGated \in [Workers -> BOOLEAN]
    /\ lastPostTime \in -1..MaxTime
    /\ badPostWhileGated \in BOOLEAN
    /\ badPostStaleCheck \in BOOLEAN
    /\ badPostAfterPolicy429 \in BOOLEAN
    /\ badPacingBurst \in BOOLEAN
    /\ badBeforeAttemptWhileGated \in BOOLEAN

-----------------------------------------------------------------------------
(* Safety invariants (checked at post admission, transport.go:260) *)

\* No worker is admitted past transport.go:260 while a 429 gate is active.
\* Requests already admitted before a peer's 429 hold overlap on the wire.
NoPostWhileGateActive == ~badPostWhileGated

\* No worker is admitted past transport.go:260 without a fresh BeforeAttempt
\* after any 429 (including over-budget 429s) that occurred while it was
\* mid-preflight or in pace sleep.
RecheckAfterMidPreflight429 == ~badPostStaleCheck

\* Once a project policy change happens during an active 429 Retry-After,
\* zero further POSTs are admitted past transport.go:260 for that project.
NoPostAfterPolicyChangeDuring429 == ~badPostAfterPolicy429

\* Slow preflight delays cannot collapse paced admissions into a burst (< Pace).
NoPacingBurst == ~badPacingBurst

\* Top-of-loop gate sleep loops via continue (transport.go:234) so a worker
\* never enters BeforeAttempt while an overlapping 429 gate is still active.
NoBeforeAttemptEnteredWhileGated == ~badBeforeAttemptWhileGated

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

-----------------------------------------------------------------------------
(* Worker transitions *)

EnterTopW(w) ==
    /\ pc[w] = "top"
    /\ IF routeCancelled
       THEN /\ ClearWorkerLocals(w, "cancelled")
            /\ UNCHANGED <<clockVars, envVars, ghostVars>>
       ELSE IF Break = "reserveBeforePreflight"
            THEN /\ pc' = [pc EXCEPT ![w] = "reserve"]
                 /\ UNCHANGED <<clockVars, envVars, wakeAt, slotEnd, holdUntil, throttleCount, seenEpoch, checkedEpoch, checkedWhileGated, ghostVars>>
            ELSE LET snapEpoch == IF Break \in {"noGateEpoch", "firstWorkerOnlyRecheck"} THEN 0 ELSE gateEpoch
                 IN
                 IF gateUntil > now
                 THEN /\ pc' = [pc EXCEPT ![w] = "gateSleep"]
                      /\ wakeAt' = [wakeAt EXCEPT ![w] = gateUntil]
                      /\ seenEpoch' = [seenEpoch EXCEPT ![w] = snapEpoch]
                      /\ UNCHANGED <<clockVars, envVars, slotEnd, holdUntil, throttleCount, checkedEpoch, checkedWhileGated, ghostVars>>
                 ELSE /\ pc' = [pc EXCEPT ![w] = "beforeAttempt"]
                      /\ seenEpoch' = [seenEpoch EXCEPT ![w] = snapEpoch]
                      /\ badBeforeAttemptWhileGated' = (badBeforeAttemptWhileGated \/ (now < trueGateUntil))
                      /\ UNCHANGED <<clockVars, envVars, wakeAt, slotEnd, holdUntil, throttleCount, checkedEpoch, checkedWhileGated, lastPostTime, badPostWhileGated, badPostStaleCheck, badPostAfterPolicy429, badPacingBurst>>

GateSleepWakeW(w) ==
    /\ pc[w] = "gateSleep"
    /\ now >= wakeAt[w]
    /\ IF routeCancelled
       THEN /\ ClearWorkerLocals(w, "cancelled")
            /\ UNCHANGED <<clockVars, envVars, ghostVars>>
       ELSE IF Break \in {"noGateWaitLoop", "noGateEpoch", "firstWorkerOnlyRecheck"}
            THEN /\ pc' = [pc EXCEPT ![w] = "beforeAttempt"]
                 /\ wakeAt' = [wakeAt EXCEPT ![w] = 0]
                 /\ badBeforeAttemptWhileGated' = (badBeforeAttemptWhileGated \/ (now < trueGateUntil))
                 /\ UNCHANGED <<clockVars, envVars, slotEnd, holdUntil, throttleCount, seenEpoch, checkedEpoch, checkedWhileGated, lastPostTime, badPostWhileGated, badPostStaleCheck, badPostAfterPolicy429, badPacingBurst>>
            ELSE /\ pc' = [pc EXCEPT ![w] = "top"]
                 /\ wakeAt' = [wakeAt EXCEPT ![w] = 0]
                 /\ UNCHANGED <<clockVars, envVars, slotEnd, holdUntil, throttleCount, seenEpoch, checkedEpoch, checkedWhileGated, ghostVars>>

RunBeforeAttemptW(w) ==
    /\ pc[w] = "beforeAttempt"
    /\ IF routeCancelled
       THEN /\ nextAllowed' = ReleaseSlot(nextAllowed, slotEnd[w])
            /\ ClearWorkerLocals(w, "cancelled")
            /\ UNCHANGED <<now, gateUntil, gateEpoch, trueGateUntil, trueGateEpoch, envVars, ghostVars>>
       ELSE IF policy = "v2"
            THEN /\ nextAllowed' = ReleaseSlot(nextAllowed, slotEnd[w])
                 /\ ClearWorkerLocals(w, "stopping")
                 /\ UNCHANGED <<now, gateUntil, gateEpoch, trueGateUntil, trueGateEpoch, envVars, ghostVars>>
            ELSE /\ pc' = [pc EXCEPT ![w] = "credential"]
                 /\ checkedEpoch' = [checkedEpoch EXCEPT ![w] = trueGateEpoch]
                 /\ checkedWhileGated' = [checkedWhileGated EXCEPT ![w] = (now < trueGateUntil)]
                 /\ UNCHANGED <<clockVars, envVars, wakeAt, slotEnd, holdUntil, throttleCount, seenEpoch, ghostVars>>

CredentialDoneW(w) ==
    /\ pc[w] = "credential"
    /\ IF routeCancelled
       THEN /\ nextAllowed' = ReleaseSlot(nextAllowed, slotEnd[w])
            /\ ClearWorkerLocals(w, "cancelled")
            /\ UNCHANGED <<now, gateUntil, gateEpoch, trueGateUntil, trueGateEpoch, envVars, ghostVars>>
       ELSE /\ pc' = [pc EXCEPT ![w] = IF Break = "reserveBeforePreflight" THEN "prePostCheck" ELSE "reserve"]
            /\ UNCHANGED <<clockVars, envVars, wakeAt, slotEnd, holdUntil, throttleCount, seenEpoch, checkedEpoch, checkedWhileGated, ghostVars>>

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
                    ELSE /\ pc' = [pc EXCEPT ![w] = "prePostCheck"]
                         /\ wakeAt' = [wakeAt EXCEPT ![w] = 0]
       /\ UNCHANGED <<now, gateUntil, gateEpoch, trueGateUntil, trueGateEpoch, envVars, holdUntil, throttleCount, seenEpoch, checkedEpoch, checkedWhileGated, ghostVars>>

ReleaseGatedSlotW(w) ==
    /\ pc[w] = "releaseGated"
    /\ nextAllowed' = ReleaseSlot(nextAllowed, slotEnd[w])
    /\ slotEnd' = [slotEnd EXCEPT ![w] = 0]
    /\ pc' = [pc EXCEPT ![w] = "top"]
    /\ UNCHANGED <<now, gateUntil, gateEpoch, trueGateUntil, trueGateEpoch, envVars, wakeAt, holdUntil, throttleCount, seenEpoch, checkedEpoch, checkedWhileGated, ghostVars>>

PaceSleepWakeW(w) ==
    /\ pc[w] = "paceSleep"
    /\ now >= wakeAt[w]
    /\ IF routeCancelled
       THEN /\ nextAllowed' = ReleaseSlot(nextAllowed, slotEnd[w])
            /\ ClearWorkerLocals(w, "cancelled")
            /\ UNCHANGED <<now, gateUntil, gateEpoch, trueGateUntil, trueGateEpoch, envVars, ghostVars>>
       ELSE /\ pc' = [pc EXCEPT ![w] = IF Break = "reserveBeforePreflight" THEN "beforeAttempt" ELSE "prePostCheck"]
            /\ wakeAt' = [wakeAt EXCEPT ![w] = 0]
            /\ UNCHANGED <<clockVars, envVars, slotEnd, holdUntil, throttleCount, seenEpoch, checkedEpoch, checkedWhileGated, ghostVars>>

AdmitOrRetryPostW(w) ==
    /\ pc[w] = "prePostCheck"
    /\ LET mustRetry ==
               CASE Break = "noPostGateCheck" -> FALSE
                 [] Break \in {"noGateEpoch", "firstWorkerOnlyRecheck"} -> (gateUntil > now)
                 [] OTHER -> (gateUntil > now \/ seenEpoch[w] # gateEpoch)
       IN
       IF mustRetry
       THEN /\ nextAllowed' = ReleaseSlot(nextAllowed, slotEnd[w])
            /\ slotEnd' = [slotEnd EXCEPT ![w] = 0]
            /\ pc' = [pc EXCEPT ![w] = "top"]
            /\ UNCHANGED <<now, gateUntil, gateEpoch, trueGateUntil, trueGateEpoch, envVars, wakeAt, holdUntil, throttleCount, seenEpoch, checkedEpoch, checkedWhileGated, ghostVars>>
       ELSE IF routeCancelled
            THEN /\ ClearWorkerLocals(w, "cancelled")
                 /\ UNCHANGED <<clockVars, envVars, ghostVars>>
            ELSE /\ pc' = [pc EXCEPT ![w] = "inFlight"]
                 /\ slotEnd' = [slotEnd EXCEPT ![w] = 0]
                 /\ lastPostTime' = now
                 /\ badPostWhileGated' = (badPostWhileGated \/ (now < trueGateUntil))
                 /\ badPostStaleCheck' = (badPostStaleCheck \/ (checkedEpoch[w] < trueGateEpoch \/ checkedWhileGated[w]))
                 /\ badPostAfterPolicy429' = (badPostAfterPolicy429 \/ policyChangedDuring429)
                 /\ badPacingBurst' = (badPacingBurst \/ (lastPostTime # -1 /\ now - lastPostTime < Pace))
                 /\ UNCHANGED <<clockVars, envVars, wakeAt, holdUntil, throttleCount, seenEpoch, checkedEpoch, checkedWhileGated, badBeforeAttemptWhileGated>>

PostResp200W(w) ==
    /\ pc[w] = "inFlight"
    /\ ~routeCancelled
    /\ ClearWorkerLocals(w, "done")
    /\ UNCHANGED <<clockVars, envVars, ghostVars>>

PostResp429W(w) ==
    /\ pc[w] = "inFlight"
    /\ ~routeCancelled
    /\ rem429 > 0
    /\ rem429' = rem429 - 1
    /\ trueGateEpoch' = trueGateEpoch + 1
    /\ IF throttleCount[w] >= ThrottleBudget
       THEN /\ gateEpoch' = IF Break \in {"noGateEpoch", "noOverBudgetEpochBump", "firstWorkerOnlyRecheck"} THEN gateEpoch ELSE gateEpoch + 1
            /\ ClearWorkerLocals(w, "stopping_budget")
            /\ UNCHANGED <<now, nextAllowed, gateUntil, trueGateUntil, policy, policyChangedDuring429, routeCancelled, cancelUsed, remSlow, ghostVars>>
       ELSE LET resumeAt == now + RetryAfter
            IN
            /\ throttleCount' = [throttleCount EXCEPT ![w] = @ + 1]
            /\ trueGateUntil' = Max(trueGateUntil, resumeAt)
            /\ gateEpoch' = IF Break = "noGateEpoch" THEN gateEpoch ELSE gateEpoch + 1
            /\ gateUntil' = IF Break = "noGateHold" THEN gateUntil ELSE Max(gateUntil, resumeAt)
            /\ holdUntil' = [holdUntil EXCEPT ![w] = resumeAt]
            /\ wakeAt' = [wakeAt EXCEPT ![w] = resumeAt]
            /\ pc' = [pc EXCEPT ![w] = "throttleSleep"]
            /\ UNCHANGED <<now, nextAllowed, policy, policyChangedDuring429, routeCancelled, cancelUsed, remSlow, slotEnd, seenEpoch, checkedEpoch, checkedWhileGated, ghostVars>>

ThrottleSleepWakeW(w) ==
    /\ pc[w] = "throttleSleep"
    /\ now >= wakeAt[w]
    /\ IF routeCancelled
       THEN /\ ClearWorkerLocals(w, "cancelled")
            /\ UNCHANGED <<clockVars, envVars, ghostVars>>
       ELSE /\ gateUntil' =
                 IF Break = "passedClearsAll"
                 THEN 0
                 ELSE IF gateUntil = holdUntil[w] THEN 0 ELSE gateUntil
            /\ holdUntil' = [holdUntil EXCEPT ![w] = 0]
            /\ wakeAt' = [wakeAt EXCEPT ![w] = 0]
            /\ pc' = [pc EXCEPT ![w] = "top"]
            /\ UNCHANGED <<now, nextAllowed, gateEpoch, trueGateUntil, trueGateEpoch, envVars, slotEnd, throttleCount, seenEpoch, checkedEpoch, checkedWhileGated, ghostVars>>

PropagateRouteStopW(w) ==
    /\ pc[w] \in {"stopping", "stopping_budget"}
    /\ routeCancelled' = TRUE
    /\ ClearWorkerLocals(w, IF pc[w] = "stopping" THEN "stopped_policy" ELSE "throttle_exhausted")
    /\ UNCHANGED <<clockVars, policy, policyChangedDuring429, cancelUsed, rem429, remSlow, ghostVars>>

CancelActiveWorkerW(w) ==
    /\ routeCancelled
    /\ pc[w] \in {"gateSleep", "paceSleep", "throttleSleep", "inFlight", "credential"}
    /\ nextAllowed' = IF pc[w] \in {"paceSleep", "credential"} THEN ReleaseSlot(nextAllowed, slotEnd[w]) ELSE nextAllowed
    /\ ClearWorkerLocals(w, "cancelled")
    /\ UNCHANGED <<now, gateUntil, gateEpoch, trueGateUntil, trueGateEpoch, envVars, ghostVars>>

-----------------------------------------------------------------------------
(* Named top-level actions for TLC and statechart traces *)

EnterTop == \E w \in Workers : EnterTopW(w)
GateSleepWake == \E w \in Workers : GateSleepWakeW(w)
RunBeforeAttempt == \E w \in Workers : RunBeforeAttemptW(w)
CredentialDone == \E w \in Workers : CredentialDoneW(w)
ReserveSlot == \E w \in Workers : ReserveSlotW(w)
ReleaseGatedSlot == \E w \in Workers : ReleaseGatedSlotW(w)
PaceSleepWake == \E w \in Workers : PaceSleepWakeW(w)
AdmitOrRetryPost == \E w \in Workers : AdmitOrRetryPostW(w)
PostResp200 == \E w \in Workers : PostResp200W(w)
PostResp429 == \E w \in Workers : PostResp429W(w)
ThrottleSleepWake == \E w \in Workers : ThrottleSleepWakeW(w)
PropagateRouteStop == \E w \in Workers : PropagateRouteStopW(w)
CancelActiveWorker == \E w \in Workers : CancelActiveWorkerW(w)

PolicyChange ==
    /\ AllowPolicyChange
    /\ policy = "v1"
    /\ ~AllTerminal
    /\ policy' = "v2"
    /\ policyChangedDuring429' = (now < trueGateUntil)
    /\ UNCHANGED <<clockVars, routeCancelled, cancelUsed, rem429, remSlow, workerVars, ghostVars>>

ExternalCancel ==
    /\ AllowCancel
    /\ ~cancelUsed
    /\ ~routeCancelled
    /\ ~AllTerminal
    /\ routeCancelled' = TRUE
    /\ cancelUsed' = TRUE
    /\ UNCHANGED <<clockVars, policy, policyChangedDuring429, rem429, remSlow, workerVars, ghostVars>>

Tick ==
    /\ ~AllTerminal
    /\ now < MaxTime
    /\ ~AnyUrgent
    /\ (AnyFutureSleeper \/ (SlowPreflight /\ remSlow > 0 /\ AnyInCredential))
    /\ now' = now + 1
    /\ remSlow' = IF SlowPreflight /\ AnyInCredential /\ remSlow > 0 THEN remSlow - 1 ELSE remSlow
    /\ UNCHANGED <<nextAllowed, gateUntil, gateEpoch, trueGateUntil, trueGateEpoch, policy, policyChangedDuring429, routeCancelled, cancelUsed, rem429, workerVars, ghostVars>>

Terminated ==
    /\ AllTerminal
    /\ UNCHANGED vars

Next ==
    \/ EnterTop
    \/ GateSleepWake
    \/ RunBeforeAttempt
    \/ CredentialDone
    \/ ReserveSlot
    \/ ReleaseGatedSlot
    \/ PaceSleepWake
    \/ AdmitOrRetryPost
    \/ PostResp200
    \/ PostResp429
    \/ ThrottleSleepWake
    \/ PropagateRouteStop
    \/ CancelActiveWorker
    \/ PolicyChange
    \/ ExternalCancel
    \/ Tick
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
    \/ AdmitOrRetryPostW(w)
    \/ PostResp200W(w)
    \/ ThrottleSleepWakeW(w)
    \/ PropagateRouteStopW(w)
    \/ CancelActiveWorkerW(w)

Spec == Init /\ [][Next]_vars

LiveSpec ==
    /\ Spec
    /\ \A w \in Workers : WF_vars(WorkerProgress(w))
    /\ WF_vars(Tick)

\* Every worker eventually completes or terminates cleanly on cancel/policy/budget.
AllWorkersTerminate == <>(AllTerminal)

\* When no policy change or external cancel occurs and 429s fit budget, all uploads succeed.
AllUploadsComplete ==
    (~AllowPolicyChange /\ ~AllowCancel /\ Max429 <= ThrottleBudget) =>
        <>(\A w \in Workers : pc[w] = "done")

=============================================================================
