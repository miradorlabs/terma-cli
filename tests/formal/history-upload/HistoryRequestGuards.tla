----------------------- MODULE HistoryRequestGuards -----------------------
EXTENDS Naturals

CONSTANT Break
ASSUME Break \in {"none", "skipSetup", "dropCheckout", "unguardedReplay",
                  "forgetReplan", "forgetPause", "unboundedFastRetry", "chargeOffline",
                  "carryOfflineBudget"}

\* One changed condition between attempts. A selection change keeps the
\* enrollment eligible, whereas removal does not.
Faults == {"none", "setup", "checkout", "changed", "removed"}
Lookups == {"batch", "legacy", "replay"}
Sends == {"post", "retry"}
Requests == Lookups \cup Sends
Terminal == {"complete", "stopped", "replan", "paused"}
MaxRetry == 2
MaxFailures == 5

VARIABLES phase, fault, budget, slept, server, serverErrors, failures, admitted, last
vars == <<phase, fault, budget, slept, server, serverErrors, failures, admitted, last>>

Init ==
    /\ phase = "batch" /\ fault = "none"
    /\ budget \in {0, 1, 3, 6} /\ slept = 0
    /\ server = 0 /\ serverErrors = 0 /\ failures = 0
    /\ admitted = "none" /\ last = "none"

Change ==
    /\ phase \in Requests /\ fault = "none"
    /\ fault' \in Faults \ {"none"}
    /\ UNCHANGED <<phase, budget, slept, server, serverErrors, failures, admitted, last>>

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
    /\ UNCHANGED <<fault, budget, slept, server, serverErrors, failures, admitted, last>>

\* Retry delays are measured in ticks after jitter. An offline response
\* continues one outage. A 502 reconnects and uses only the server budget.
Offline ==
    /\ failures < MaxFailures
    /\ failures' = failures + 1
    /\ last' = "offline" /\ UNCHANGED serverErrors
    /\ server' = IF Break = "chargeOffline" THEN server + 1 ELSE server
    /\ IF slept = budget /\ Break # "unboundedFastRetry"
       THEN /\ phase' = "stopped" /\ slept' = slept
       ELSE /\ phase' = "retry"
            /\ \E delay \in {1, 2, 4} :
                slept' = IF Break = "unboundedFastRetry" \/ slept + delay <= budget
                         THEN slept + delay ELSE budget

Server ==
    /\ failures < MaxFailures
    /\ failures' = failures + 1
    /\ last' = "server" /\ serverErrors' = serverErrors + 1
    /\ slept' = IF Break = "carryOfflineBudget" THEN slept ELSE 0
    /\ IF server < MaxRetry
       THEN /\ phase' = "retry" /\ server' = server + 1
       ELSE /\ phase' = "stopped" /\ server' = server

Proceed ==
    /\ phase' \in CASE phase = "batch" -> {"post", "legacy", "replay"}
                      [] phase \in Lookups -> {"post"}
                      [] OTHER -> {"complete", "retry"}
    /\ last' = IF phase' = "retry" THEN "throttle" ELSE "success"
    /\ slept' = 0
    /\ UNCHANGED <<server, serverErrors, failures>>

Attempt ==
    /\ phase \in Requests /\ Allowed
    /\ admitted' = fault
    /\ UNCHANGED <<fault, budget>>
    /\ (Proceed \/ (phase \in Sends /\ (Offline \/ Server)))

Next == Change \/ Stop \/ Attempt \/ (phase \in Terminal /\ UNCHANGED vars)
Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ phase \in Requests \cup Terminal /\ fault \in Faults /\ admitted \in Faults
    /\ slept \in Nat /\ failures \in 0..MaxFailures /\ server \in Nat /\ serverErrors \in 0..MaxFailures
    /\ last \in {"none", "success", "offline", "server", "throttle"}

NoStaleRequest == admitted = "none"
SetupLossPauses == (fault = "setup" /\ phase \in Terminal) => phase = "paused"
ReplanIfSelected == (fault = "changed" /\ phase \in Terminal) => phase = "replan"
OfflineBounded == slept <= budget
IndependentRetries == server = (IF serverErrors < MaxRetry THEN serverErrors ELSE MaxRetry)
ReconnectResetsWait == last = "server" => slept = 0
=============================================================================
