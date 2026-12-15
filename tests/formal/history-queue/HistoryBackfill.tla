---------------------------- MODULE HistoryBackfill ----------------------------
EXTENDS Naturals

CONSTANT Break
ASSUME Break \in {"none", "useWorkerHome", "shortenOnRestart", "loseOnResume",
                  "crashPenalty", "idleDuringWait", "ignoreSibling",
                  "retryNewFailure", "inheritFailures", "countAuthHold",
                  "countLocked", "countSignedOut", "countDelayed"}

Siblings == {"none", "ready", "pausedAuth", "signedOut", "locked", "delayed"}

\* One queued retry of a previously failed session alongside work which
\* receives a throttle. A replacement selects a different source.
VARIABLES phase, homeMatches, sibling, due, remaining, penalty, tried, rejected,
          replacement, failures, readForeign, early, starved, churn
vars == <<phase, homeMatches, sibling, due, remaining, penalty, tried, rejected,
          replacement, failures, readForeign, early, starved, churn>>
job == <<homeMatches, sibling, replacement>>
ledger == <<tried, rejected, failures>>
waits == <<due, remaining, penalty>>
bad == <<readForeign, early, starved, churn>>

SiblingReady ==
    \/ (sibling = "ready" /\ Break # "ignoreSibling")
    \/ (sibling = "pausedAuth" /\ Break = "countAuthHold")
    \/ (sibling = "signedOut" /\ Break = "countSignedOut")
    \/ (sibling = "locked" /\ Break = "countLocked")
    \/ (sibling = "delayed" /\ Break = "countDelayed")

Init ==
    /\ phase = "queued"
    /\ homeMatches \in BOOLEAN /\ sibling \in Siblings
    /\ due = 0 /\ remaining = 0 /\ penalty = 0
    /\ tried = FALSE /\ rejected = FALSE /\ failures = 0
    /\ replacement = FALSE
    /\ readForeign = FALSE /\ early = FALSE /\ starved = FALSE /\ churn = FALSE

Start ==
    /\ phase = "queued" /\ due = 0 /\ penalty = 0
    /\ phase' = IF homeMatches \/ Break = "useWorkerHome" THEN "running" ELSE "done"
    /\ readForeign' = (~homeMatches /\ phase' = "running")
    /\ early' = (remaining > 0)
    /\ tried' = FALSE
    /\ UNCHANGED <<job, rejected, failures, waits, starved, churn>>

Reject ==
    /\ phase = "running" /\ ~replacement /\ ~tried
    /\ (~rejected \/ Break = "retryNewFailure")
    /\ rejected' = TRUE /\ tried' = TRUE /\ failures' = failures + 1
    /\ UNCHANGED <<phase, job, waits, bad>>

Throttle ==
    /\ phase = "running" /\ tried
    /\ due' \in {1, 3} /\ remaining' = due'
    /\ phase' = IF due' = 1 /\ ~SiblingReady
                THEN "sleeping" ELSE "queued"
    /\ starved' = (sibling = "ready" /\ phase' = "sleeping")
    /\ churn' = (due' = 1 /\ sibling # "ready" /\ phase' = "queued")
    /\ penalty' = IF Break = "crashPenalty" /\ phase' = "queued" THEN 4 ELSE 0
    /\ UNCHANGED <<job, ledger, readForeign, early>>

Tick ==
    /\ phase \in {"queued", "paused", "sleeping"}
    /\ (remaining > 0 \/ penalty > 0)
    /\ due' = IF due > 0 THEN due - 1 ELSE 0
    /\ remaining' = IF remaining > 0 THEN remaining - 1 ELSE 0
    /\ penalty' = IF penalty > 0 THEN penalty - 1 ELSE 0
    /\ phase' = IF phase = "sleeping" /\ due' = 0 THEN "running" ELSE phase
    /\ UNCHANGED <<job, ledger, bad>>

Restart ==
    /\ phase \in {"queued", "sleeping"} /\ due > 0
    /\ phase' = "queued"
    /\ due' = IF Break = "shortenOnRestart" THEN 0 ELSE due
    /\ UNCHANGED <<job, ledger, remaining, penalty, bad>>

Pause ==
    /\ phase \in {"queued", "sleeping", "running"}
    /\ phase' = "paused"
    /\ UNCHANGED <<job, ledger, waits, bad>>

Resume ==
    /\ phase = "paused"
    /\ phase' = "queued"
    /\ due' = IF Break = "loseOnResume" THEN 0 ELSE due
    /\ UNCHANGED <<job, ledger, remaining, penalty, bad>>

Replace ==
    /\ phase = "paused" /\ ~replacement
    /\ phase' = "queued" /\ replacement' = TRUE
    /\ failures' = IF Break = "inheritFailures" THEN failures ELSE 0
    /\ tried' = FALSE /\ rejected' = FALSE
    /\ due' = 0 /\ remaining' = 0 /\ penalty' = 0
    /\ UNCHANGED <<homeMatches, sibling, bad>>

Finish ==
    /\ phase = "running" /\ phase' = "done"
    /\ UNCHANGED <<job, ledger, waits, bad>>

IdleExit ==
    /\ phase = "queued" /\ due > 0 /\ Break = "idleDuringWait"
    /\ phase' = "stranded"
    /\ UNCHANGED <<job, ledger, waits, bad>>

Next == Start \/ Reject \/ Throttle \/ Tick \/ Restart \/ Pause \/ Resume
        \/ Replace \/ Finish \/ IdleExit
        \/ (phase \in {"done", "stranded"} /\ UNCHANGED vars)
Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ phase \in {"queued", "running", "sleeping", "paused", "done", "stranded"}
    /\ due \in 0..3 /\ remaining \in 0..3 /\ penalty \in 0..4
    /\ failures \in Nat /\ tried \in BOOLEAN /\ rejected \in BOOLEAN
    /\ sibling \in Siblings /\ churn \in BOOLEAN
SameHome == ~readForeign
DelaySurvives == ~early
NoExtraBackoff == penalty <= remaining
RetryRemainsScheduled == phase # "stranded"
YieldToSibling == ~starved
StayForShortWait == ~churn
AtMostOneRejection == failures <= 1
DoNotInheritFailures == replacement => failures = 0
=============================================================================
