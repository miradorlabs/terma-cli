----------------------------- MODULE HistoryOutage -----------------------------
EXTENDS Naturals

CONSTANT Break
ASSUME Break \in {"none", "forgetOnSpawn", "clearBoth", "keepOnResponse",
                  "inheritOutage", "uncappedJitter", "flatDelay"}

Endpoints == {"holdings", "upload"}
Fresh == [e \in Endpoints |-> 0]
Cap == 5
Advance(n) == IF n < Cap THEN n + 1 ELSE Cap
Base(n) == IF n < Cap THEN 15 * 2^n ELSE 300

\* Disk survives worker exit. Streak counts the actual consecutive deferrals
\* for each endpoint, independently of whether a worker saved them.
VARIABLES running, disk, worker, streak, delay, restartedFast, tooSoon
vars == <<running, disk, worker, streak, delay, restartedFast, tooSoon>>

Init ==
    /\ running = FALSE /\ disk = Fresh /\ worker = Fresh /\ streak = Fresh
    /\ delay = 0 /\ restartedFast = FALSE /\ tooSoon = FALSE

\* HistoryBackfill checks the deadline before this spawn, including on resume.
Spawn ==
    /\ ~running /\ running' = TRUE
    /\ worker' = IF Break = "forgetOnSpawn" THEN Fresh ELSE disk
    /\ UNCHANGED <<disk, streak, delay, restartedFast, tooSoon>>

\* The first deferral follows the fast retries. Later workers skip those.
Offline(e) ==
    /\ running /\ running' = FALSE
    /\ restartedFast' = (streak[e] > 0 /\ worker[e] = 0)
    /\ disk' = [disk EXCEPT ![e] = Advance(worker[e])]
    /\ streak' = [streak EXCEPT ![e] = Advance(@)]
    /\ LET base == IF Break = "flatDelay" THEN 15 ELSE Base(worker[e])
       IN \E jittered \in {base, base + (base \div 4)} :
           delay' = IF jittered <= 300 \/ Break = "uncappedJitter" THEN jittered ELSE 300
    /\ tooSoon' = (delay' < Base(streak[e]))
    /\ UNCHANGED worker

Response(e) ==
    /\ running
    /\ disk' = CASE Break = "clearBoth" -> Fresh
                 [] Break = "keepOnResponse" -> disk
                 [] OTHER -> [disk EXCEPT ![e] = 0]
    /\ worker' = [worker EXCEPT ![e] = 0]
    /\ streak' = [streak EXCEPT ![e] = 0]
    /\ UNCHANGED <<running, delay, restartedFast, tooSoon>>

Replace ==
    /\ ~running
    /\ disk' = IF Break = "inheritOutage" THEN disk ELSE Fresh
    /\ streak' = Fresh /\ delay' = 0
    /\ UNCHANGED <<running, worker, restartedFast, tooSoon>>

Next == Spawn \/ Replace \/ (\E e \in Endpoints : Offline(e) \/ Response(e))
Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ running \in BOOLEAN /\ restartedFast \in BOOLEAN /\ tooSoon \in BOOLEAN /\ delay \in Nat
    /\ disk \in [Endpoints -> 0..Cap] /\ worker \in [Endpoints -> 0..Cap]
    /\ streak \in [Endpoints -> 0..Cap]
NoFastRestart == ~restartedFast
EndpointIsolation == disk = streak
DelayCapped == delay <= 300
BackoffSurvives == ~tooSoon
=============================================================================
