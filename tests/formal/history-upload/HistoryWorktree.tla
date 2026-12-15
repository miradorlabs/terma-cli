--------------------------- MODULE HistoryWorktree ---------------------------
EXTENDS Naturals

CONSTANT Break
ASSUME Break \in {"none", "trustOldParser", "skipClaim", "writeAfterFailure",
                  "ignoreClaim", "skipVerification", "blockFresh", "forgetOwner",
                  "keepFirstClaim", "preferLinked", "clearAmbiguity", "dropUncached",
                  "trustPartial", "sendEarly", "trustSibling", "ignoreDeleted", "ignoreGrok"}

\* One missing path. The first owner is A. Mixed evidence pairs linked A with unlinked B.
Rows == {"empty", "old", "current", "other", "conflict", "mixed"}
ConflictRows == {"other", "conflict", "mixed"}
Evidence == {"complete", "missing", "later", "otherThread", "deleted", "grokConflict"}
VARIABLES phase, row, claim, everObserved, conflicted, writable, verified, route, sessionOwner, evidence
vars == <<phase, row, claim, everObserved, conflicted, writable, verified, route, sessionOwner, evidence>>

Init ==
    /\ phase = "load" /\ row \in (Rows \ {"other"}) /\ claim = "none"
    /\ everObserved = (row # "empty") /\ conflicted = (row \in ConflictRows)
    /\ writable = FALSE /\ verified = FALSE /\ route = "skip" /\ sessionOwner = "A" /\ evidence = "complete"

SaveClaim ==
    CASE row = "empty" \/ Break = "skipClaim" -> claim
      [] claim = "ambiguous" /\ Break # "clearAmbiguity" -> "ambiguous"
      [] claim = "A" /\ Break = "keepFirstClaim" -> "A"
      [] row = "mixed" /\ Break = "preferLinked" -> "A"
      [] row \in ConflictRows -> "ambiguous"
      [] OTHER -> "A"

Load ==
    /\ phase = "load" /\ phase' = "gather"
    /\ evidence' \in IF row = "current" THEN Evidence ELSE {"complete"}
    /\ verified' \in BOOLEAN
    /\ sessionOwner' \in IF conflicted \/ evidence' # "complete" THEN {"A", "B"} ELSE {"A"}
    /\ \E success \in BOOLEAN :
        LET known == row # "empty" \/ (claim # "none" /\ Break # "ignoreClaim")
            current == row = "current" \/ (row = "old" /\ Break = "trustOldParser")
            checked == (verified' \/ Break = "skipVerification") /\ Break # "blockFresh"
        IN  /\ writable' = (success \/ Break = "writeAfterFailure")
            /\ claim' = IF success THEN SaveClaim ELSE claim
            /\ route' = CASE ~success -> "skip"
                          [] ~known -> "personal"
                          [] current /\ checked /\ claim # "ambiguous" -> "A"
                          [] row = "other" /\ checked /\ Break = "forgetOwner" -> "B"
                          [] OTHER -> "skip"
    /\ UNCHANGED <<row, everObserved, conflicted>>

\* A second session can already belong to B while only A is cached.
\* Missing includes an unselected source. A later scan can veto even without a reusable row.
Gather ==
    /\ phase = "gather" /\ phase' = "scan"
    /\ LET found == writable /\ (evidence = "later" \/ (evidence = "grokConflict" /\ Break # "ignoreGrok"))
           deny == (evidence = "missing" /\ Break # "trustPartial")
                \/ (evidence = "otherThread" /\ Break # "trustSibling")
                \/ (evidence = "deleted" /\ Break # "ignoreDeleted")
                \/ (found /\ Break # "sendEarly")
       IN  /\ route' = IF deny THEN "skip" ELSE route
           /\ conflicted' = (conflicted \/ found)
           /\ claim' = IF found THEN "ambiguous" ELSE claim
    /\ UNCHANGED <<row, everObserved, writable, verified, sessionOwner, evidence>>

\* Pruning can leave just A or remove both rows. A later rescan can restore A.
Refresh ==
    /\ phase = "scan" /\ phase' = "load"
    /\ row' \in IF ~writable THEN {row} ELSE IF everObserved THEN Rows ELSE {"empty", "current"}
    /\ everObserved' = (everObserved \/ row' # "empty")
    /\ conflicted' = (conflicted \/ row' \in ConflictRows)
    /\ UNCHANGED <<claim, writable, verified, route, sessionOwner, evidence>>

\* A new scan observes B, but its filesystem-dependent parse cannot be reused.
UncachedConflict ==
    /\ phase = "scan" /\ writable /\ claim = "A"
    /\ phase' = "load" /\ conflicted' = TRUE
    /\ claim' = IF Break = "dropUncached" THEN claim ELSE "ambiguous"
    /\ UNCHANGED <<row, everObserved, writable, verified, route, sessionOwner, evidence>>

Next == Load \/ Gather \/ Refresh \/ UncachedConflict
Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ phase \in {"load", "gather", "scan"} /\ evidence \in Evidence /\ row \in Rows
    /\ claim \in {"none", "A", "ambiguous"} /\ everObserved \in BOOLEAN
    /\ conflicted \in BOOLEAN /\ sessionOwner \in {"A", "B"}
    /\ writable \in BOOLEAN /\ verified \in BOOLEAN
    /\ route \in {"skip", "A", "B", "personal"}
NoPersonalFallback == everObserved /\ phase = "scan" => route # "personal"
SameOwner == phase = "scan" /\ row = "other" => route \notin {"A", "B"}
OnlyVerifiedOrigin == phase = "scan" /\ route \in {"A", "B"} => row = "current" /\ verified
FreshRecovery == phase = "scan" /\ writable /\ row = "current" /\ verified /\ ~conflicted /\ evidence = "complete" => route = "A"
NoCrossOwnerUpload == phase = "scan" /\ route \in {"A", "B"} => route = sessionOwner
ConflictPersists == phase = "scan" /\ writable /\ conflicted => claim = "ambiguous" /\ route = "skip"
=============================================================================
