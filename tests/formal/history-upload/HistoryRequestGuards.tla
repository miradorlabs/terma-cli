----------------------- MODULE HistoryRequestGuards -----------------------
EXTENDS Naturals

CONSTANT Break
ASSUME Break \in {"none", "skipSetup", "dropCheckout", "unguardedReplay",
                  "forgetReplan", "forgetPause", "unboundedFastRetry", "chargeOffline",
                  "carryOfflineBudget", "ignoreLookupTime", "ignoreSendTime",
                  "lookupExcludedParent", "emitExcludedParent", "dropParent"}

\* One changed condition between attempts. A selection change keeps the
\* enrollment eligible, whereas removal does not.
Faults == {"none", "setup", "checkout", "changed", "removed"}
Lookups == {"batch", "legacy", "replay"}
Sends == {"post", "retry"}
Requests == Lookups \cup Sends
Terminal == {"complete", "stopped", "replan", "paused"}
Ancestors == {"parent", "grandparent"}
MaxRetry == 2
MaxFailures == 5

VARIABLES phase, fault, budget, slept, elapsed, lateWait, server, serverErrors,
          failures, admitted, last, eligible, included
timing == <<slept, elapsed, lateWait>>
vars == <<phase, fault, budget, timing, server, serverErrors, failures, admitted, last, eligible, included>>

Init ==
    /\ phase = "batch" /\ fault = "none"
    /\ budget \in {0, 1, 3, 6} /\ slept = 0
    /\ elapsed = 0 /\ lateWait = FALSE
    /\ server = 0 /\ serverErrors = 0 /\ failures = 0
    /\ admitted = "none" /\ last = "none"
    /\ eligible \in SUBSET Ancestors /\ included = {}

Change ==
    /\ phase \in Requests /\ fault = "none"
    /\ fault' \in Faults \ {"none"}
    /\ UNCHANGED <<phase, budget, timing, server, serverErrors, failures, admitted, last, eligible, included>>

Allowed ==
    \/ fault = "none"
    \/ (fault = "setup" /\ Break = "skipSetup")
    \/ (fault = "checkout" /\ Break = "dropCheckout")
    \/ (phase \in {"legacy", "replay", "retry"} /\ Break = "unguardedReplay")

Stop ==
    /\ phase \in Requests /\ ~Allowed
    /\ phase' = CASE fault = "setup" /\ Break # "forgetPause" -> "paused"
                   [] fault = "changed" /\ Break # "forgetReplan" -> "replan"
                   [] OTHER -> "stopped"
    /\ UNCHANGED <<fault, budget, timing, server, serverErrors, failures, admitted, last, eligible, included>>

RetryPhase == IF phase \in Lookups THEN phase ELSE "retry"
IgnoreTime == IF phase \in Lookups THEN Break = "ignoreLookupTime" ELSE Break = "ignoreSendTime"

\* A request can overrun the budget. Only the following wait can be clipped.
Offline ==
    /\ failures < MaxFailures
    /\ failures' = failures + 1
    /\ last' = "offline" /\ UNCHANGED serverErrors
    /\ server' = IF Break = "chargeOffline" THEN server + 1 ELSE server
    /\ \E duration \in 0..2, delay \in {1, 2, 4} :
        LET used == IF IgnoreTime THEN slept ELSE elapsed + duration
            wait == IF Break = "unboundedFastRetry" \/ used + delay <= budget
                    THEN delay ELSE IF used >= budget THEN 0 ELSE budget - used
        IN  /\ phase' = IF wait = 0 THEN "stopped" ELSE RetryPhase
            /\ slept' = slept + wait
            /\ elapsed' = elapsed + duration + wait
            /\ lateWait' = (wait > 0 /\ elapsed' > budget)

ResetWait == slept' = 0 /\ elapsed' = 0 /\ lateWait' = FALSE

Server ==
    /\ failures < MaxFailures
    /\ failures' = failures + 1
    /\ last' = "server" /\ serverErrors' = serverErrors + 1
    /\ IF Break = "carryOfflineBudget" THEN UNCHANGED timing ELSE ResetWait
    /\ IF server < MaxRetry
       THEN /\ phase' = RetryPhase /\ server' = server + 1
       ELSE /\ phase' = "stopped" /\ server' = server

Proceed ==
    /\ UNCHANGED failures
    /\ \/ /\ last' = "throttle" /\ phase' = RetryPhase
          /\ ResetWait /\ UNCHANGED <<server, serverErrors>>
       \/ /\ last' = "success"
          /\ phase' \in CASE phase = "batch" -> {"post", "legacy", "replay"}
                           [] phase \in Lookups -> {"post"}
                           [] OTHER -> {"complete"}
          /\ IF phase' = "replay" THEN UNCHANGED <<timing, server, serverErrors>>
             ELSE /\ ResetWait /\ server' = 0 /\ serverErrors' = 0

\* The child has a route. A lookup walks the eligible prefix of its family.
\* A content request can carry only its immediate parent.
ParentIDs ==
    CASE Break = "dropParent" -> {}
      [] phase \in Lookups /\ Break = "lookupExcludedParent" -> Ancestors
      [] phase \in Sends /\ Break = "emitExcludedParent" -> {"parent"}
      [] "parent" \notin eligible -> {}
      [] phase \in Lookups -> eligible
      [] OTHER -> {"parent"}

Attempt ==
    /\ phase \in Requests /\ Allowed
    /\ admitted' = fault /\ included' = ParentIDs
    /\ UNCHANGED <<fault, budget, eligible>>
    /\ (Proceed \/ Offline \/ Server)

Next == Change \/ Stop \/ Attempt \/ (phase \in Terminal /\ UNCHANGED vars)
Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ phase \in Requests \cup Terminal /\ fault \in Faults /\ admitted \in Faults
    /\ slept \in Nat /\ failures \in 0..MaxFailures /\ server \in Nat /\ serverErrors \in 0..MaxFailures
    /\ elapsed \in Nat /\ lateWait \in BOOLEAN
    /\ last \in {"none", "success", "offline", "server", "throttle"}
    /\ eligible \subseteq Ancestors /\ included \subseteq Ancestors

ParentInRoute ==
    /\ included \subseteq eligible
    /\ ("grandparent" \in included => "parent" \in included)
    /\ (last # "none" /\ "parent" \in eligible => "parent" \in included)
NoStaleRequest == admitted = "none"
SetupLossPauses == (fault = "setup" /\ phase \in Terminal) => phase = "paused"
ReplanIfSelected == (fault = "changed" /\ phase \in Terminal) => phase = "replan"
OfflineBounded == slept <= budget
NoWaitPastBudget == ~lateWait
IndependentRetries == server = (IF serverErrors < MaxRetry THEN serverErrors ELSE MaxRetry)
ReconnectResetsWait == last = "server" => (slept = 0 /\ elapsed = 0)
=============================================================================
