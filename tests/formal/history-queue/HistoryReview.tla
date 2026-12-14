----------------------------- MODULE HistoryReview -----------------------------
EXTENDS Naturals, FiniteSets

CONSTANT Break, Chunks, Passes

VARIABLES ack, witness, journal, result, proof, changed, retries, deferred,
          cutoff, frozen, permitted, postedWithoutConsent, notice, peer, missing, enrolled

vars == <<ack, witness, journal, result, proof, changed, retries, deferred,
          cutoff, frozen, permitted, postedWithoutConsent, notice, peer, missing, enrolled>>
data == <<ack, witness, journal, result, proof, changed, retries, deferred>>
control == <<permitted, postedWithoutConsent, notice, peer, missing, enrolled>>
active == result = "pending"

Init ==
    /\ ack = 0 /\ witness = FALSE /\ journal = "none" /\ proof = FALSE
    /\ result = "pending" /\ changed = FALSE /\ retries = 0 /\ deferred = 0
    /\ cutoff = 1 /\ frozen = 1
    /\ permitted = TRUE /\ postedWithoutConsent = FALSE
    /\ notice = "none" /\ peer = "waiting"
    /\ missing \in BOOLEAN /\ enrolled = TRUE

Prepare ==
    /\ active /\ permitted /\ enrolled /\ journal = "none" /\ ~changed
    /\ ~missing \/ Break = "lostObserver"
    /\ journal' = IF ack = Chunks - 1 \/ Break = "earlySeal" THEN "seal" ELSE "part"
    /\ UNCHANGED <<ack, witness, result, proof, changed, retries, deferred, cutoff, frozen, control>>

Prefix ==
    /\ active /\ journal = "part" /\ permitted /\ enrolled /\ ~changed
    /\ ack' = ack + 1 /\ journal' = "none"
    /\ witness' \in BOOLEAN
    /\ witness => witness'
    /\ UNCHANGED <<result, proof, changed, retries, deferred, cutoff, frozen, control>>

Rewrite ==
    /\ active /\ ~changed
    /\ changed' = TRUE
    /\ UNCHANGED <<ack, witness, journal, result, proof, retries, deferred, cutoff, frozen, control>>

Restart ==
    /\ active /\ permitted /\ enrolled /\ changed /\ retries < 1
    /\ journal # "seal" \/ Break = "replayChanged"
    /\ ack' = 0 /\ witness' = FALSE /\ changed' = FALSE /\ retries' = retries + 1
    /\ journal' = IF journal = "seal" THEN "fork" ELSE "none"
    /\ UNCHANGED <<result, proof, deferred, cutoff, frozen, control>>

Recover ==
    /\ active /\ cutoff = 1
    /\ cutoff' = 2 /\ frozen' = IF Break = "drift" THEN 2 ELSE frozen
    /\ UNCHANGED <<data, control>>

Finish(status, hasProof) ==
    /\ result' = status /\ proof' = hasProof
    /\ notice' = status
    /\ UNCHANGED <<ack, witness, journal, changed, retries, deferred,
                    cutoff, frozen, permitted, postedWithoutConsent, peer, missing, enrolled>>

Seal ==
    /\ active /\ permitted /\ enrolled /\ ~changed /\ journal = "seal"
    /\ \E event \in BOOLEAN :
        Finish(IF witness \/ event \/ Break = "noWitness" THEN "sent" ELSE "untracked",
               witness \/ event)

Lose ==
    /\ active /\ permitted /\ enrolled
    /\ \E d \in {"skipped","failed","untracked"} :
        Finish(IF journal = "seal" /\ Break # "forgetAmbiguity" THEN "uncertain" ELSE d, FALSE)

Observe ==
    /\ active /\ permitted /\ enrolled /\ deferred < Passes
    /\ deferred' = deferred + 1
    /\ UNCHANGED <<ack, witness, journal, result, proof, changed, retries, cutoff, frozen, control>>

Converge ==
    /\ active /\ permitted /\ enrolled /\ (deferred = Passes \/ Break = "earlySkip")
    /\ journal # "seal" /\ Finish("deferred", FALSE)

Fence ==
    /\ permitted' = ~permitted
    /\ UNCHANGED <<data, cutoff, frozen, postedWithoutConsent, notice, peer, missing, enrolled>>

Deliver ==
    /\ ~active /\ notice # "ack" /\ (permitted \/ Break = "ignoreFence")
    /\ enrolled \/ Break = "regrant"
    /\ postedWithoutConsent' = (~permitted \/ ~enrolled)
    /\ notice' \in IF Break = "mutateEnd" THEN {"different","ack"} ELSE {notice,"ack"}
    /\ UNCHANGED <<data, cutoff, frozen, permitted, peer, missing, enrolled>>

Withdraw ==
    /\ enrolled /\ enrolled' = FALSE
    /\ UNCHANGED <<data, cutoff, frozen, permitted, postedWithoutConsent, notice, peer, missing>>

ReleaseWait ==
    /\ peer = "waiting" /\ permitted
    /\ peer' = IF Break = "stall" THEN "waiting" ELSE "due"
    /\ UNCHANGED <<data, cutoff, frozen, permitted, postedWithoutConsent, notice, missing, enrolled>>

DeliverPeer ==
    /\ peer = "due" /\ permitted
    /\ Break # "starvePeer" \/ notice = "ack"
    /\ peer' = "ack"
    /\ UNCHANGED <<data, cutoff, frozen, permitted, postedWithoutConsent, notice, missing, enrolled>>

Next == Withdraw \/ ReleaseWait \/ Prepare \/ Prefix \/ Rewrite \/ Restart \/ Recover \/ Seal \/ Lose \/ Observe \/ Converge \/ Fence \/ Deliver \/ DeliverPeer
Spec == Init /\ [][Next]_vars
LiveSpec == Init /\ [][Next]_vars /\ SF_vars(ReleaseWait) /\ SF_vars(DeliverPeer) /\ WF_vars(Fence)
PrefixComplete == journal = "seal" => ack = Chunks - 1
CompleteSource == missing => journal # "seal"
HasWitness == result = "sent" => proof
ExactReplay == journal # "fork"
FrozenCutoff == frozen = 1
AmbiguityKept == ~active /\ journal = "seal" => result \in {"sent","uncertain","untracked"} /\ (result # "untracked" \/ ~witness)
EnoughPasses == result = "deferred" => deferred = Passes
OptIn == ~postedWithoutConsent
ImmutableNotice == IF active THEN notice = "none" ELSE notice \in {"ack",result}
PeerProgress == <>(peer = "ack")
=============================================================================
