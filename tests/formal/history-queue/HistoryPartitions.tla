------------------------- MODULE HistoryPartitions -------------------------
EXTENDS Naturals, FiniteSets
CONSTANT Break
VARIABLES phase, owner, seals, notices, intent, pending, denied
vars == <<phase, owner, seals, notices, intent, pending, denied>>
Tools == {1,2}
Init ==
 /\ phase = [s \in Tools |-> "open"]
 /\ intent = [s \in Tools |-> s]
 /\ owner = "worker"
 /\ seals = [s \in Tools |-> {}]
 /\ pending = [s \in Tools |-> 0]
 /\ notices = [s \in Tools |-> {}]
 /\ denied = FALSE
Admit == owner # "idle" \/ Break = "sendAfterYield"
Save(s) ==
 /\ phase[s] = "open"
 /\ owner # "idle"
 /\ phase' = [phase EXCEPT ![s] = "ready"]
 /\ pending' = [pending EXCEPT ![s] = intent[s]]
 /\ UNCHANGED <<owner, seals, notices, intent, denied>>
Send(s) ==
 /\ phase[s] = "ready" /\ Admit
 /\ seals' = [seals EXCEPT ![s] = @ \cup {pending[s]}]
 /\ denied' = (denied \/ owner = "idle")
 /\ phase' \in {phase, [phase EXCEPT ![s] = "closed"]}
 /\ UNCHANGED <<owner, notices, intent, pending>>
Finish(s) ==
 /\ phase[s] = "closed" /\ Admit
 /\ notices' = [notices EXCEPT ![s] = @ \cup {intent[s]}]
 /\ denied' = (denied \/ owner = "idle")
 /\ phase' \in {phase, [phase EXCEPT ![s] = "acked"]}
 /\ UNCHANGED <<owner, seals, intent, pending>>
Yield ==
 /\ owner # "idle"
 /\ owner' = "idle"
 /\ UNCHANGED <<phase, seals, notices, intent, pending, denied>>
Recover(s) ==
 /\ owner = "idle"
 /\ owner' \in {"worker","foreground"}
 /\ intent' = IF Break = "borrowRun" THEN [intent EXCEPT ![s] = 3-s] ELSE intent
 /\ pending' = IF Break = "replaceSeal" /\ seals[s] # {} THEN [pending EXCEPT ![s] = 3] ELSE pending
 /\ notices' = IF Break = "replaceEnd" /\ notices[s] # {} THEN [notices EXCEPT ![s] = @ \cup {3}] ELSE notices
 /\ phase' = IF Break = "closeEarly" THEN [phase EXCEPT ![s] = "closed"] ELSE phase
 /\ UNCHANGED <<seals, denied>>
Next == Yield \/ (\E s \in Tools: Save(s) \/ Send(s) \/ Finish(s) \/ Recover(s))
Spec == Init /\ [][Next]_vars
Scoped == \A s \in Tools: intent[s] = s
OneSeal == \A s \in Tools: Cardinality(seals[s]) <= 1
SameEnd == \A s \in Tools: notices[s] \subseteq {s}
NoPrematureEnd == \A s \in Tools: phase[s] \in {"closed","acked"} => seals[s] # {}
OwnerChecked == ~denied
=============================================================================
