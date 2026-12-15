--------------------------- MODULE HistoryWorktree ---------------------------
EXTENDS Naturals

CONSTANT Break
ASSUME Break \in {"none", "trustOldParser", "skipClaim", "writeAfterFailure",
                  "ignoreClaim", "skipVerification", "blockFresh", "forgetOwner"}

\* One path in one ledger. The path would otherwise qualify for Personal.
\* "current" denotes an unambiguous observation, subject to live verification.
Rows == {"empty", "old", "current", "other", "conflict"}
VARIABLES phase, row, claim, everObserved, writable, verified, route
vars == <<phase, row, claim, everObserved, writable, verified, route>>

Init ==
    /\ phase = "load" /\ row \in (Rows \ {"other"}) /\ claim = FALSE
    /\ everObserved = (row # "empty")
    /\ writable = FALSE /\ verified = FALSE /\ route = "skip"

Load ==
    /\ phase = "load" /\ phase' = "scan"
    /\ verified' \in BOOLEAN
    /\ \E success \in BOOLEAN :
        LET known == row # "empty" \/ (claim /\ Break # "ignoreClaim")
            current == row = "current" \/ (row = "old" /\ Break = "trustOldParser")
            changed == row = "other" /\ (~claim \/ Break = "forgetOwner")
        IN  /\ writable' = (success \/ Break = "writeAfterFailure")
            /\ claim' = (claim \/ (success /\ row # "empty" /\ Break # "skipClaim"))
            /\ route' = CASE ~success -> "skip"
                          [] ~known -> "personal"
                          [] (current \/ changed) /\ (verified' \/ Break = "skipVerification")
                             /\ Break # "blockFresh" -> "repository"
                          [] OTHER -> "skip"
    /\ UNCHANGED <<row, everObserved>>

\* A rescan can replace evidence with an empty row or a new observation.
\* Pruning has the same effect as replacement with an empty row.
Refresh ==
    /\ phase = "scan" /\ phase' = "load"
    /\ row' \in IF ~writable THEN {row} ELSE IF everObserved THEN Rows ELSE {"empty", "current"}
    /\ everObserved' = (everObserved \/ row' # "empty")
    /\ UNCHANGED <<claim, writable, verified, route>>

Next == Load \/ Refresh
Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ phase \in {"load", "scan"} /\ row \in Rows
    /\ claim \in BOOLEAN /\ everObserved \in BOOLEAN
    /\ writable \in BOOLEAN /\ verified \in BOOLEAN
    /\ route \in {"skip", "repository", "personal"}
NoPersonalFallback == everObserved /\ phase = "scan" => route # "personal"
SameOwner == phase = "scan" /\ row = "other" /\ claim => route # "repository"
OnlyVerifiedOrigin == phase = "scan" /\ route = "repository" => row = "current" /\ verified
FreshRecovery == phase = "scan" /\ writable /\ row = "current" /\ verified => route = "repository"
=============================================================================
