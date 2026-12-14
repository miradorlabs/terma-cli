----------------------------- MODULE HistoryReview -----------------------------
EXTENDS Naturals, FiniteSets

CONSTANT Break, Chunks, Passes

VARIABLES ack, witness, journal, result, proof, changed, retries, deferred,
          cutoff, frozen, permitted, postedWithoutConsent, notice, peer

vars == <<ack, witness, journal, result, proof, changed, retries, deferred,
          cutoff, frozen, permitted, postedWithoutConsent, notice, peer>>
data == <<ack, witness, journal, result, proof, changed, retries, deferred>>
control == <<permitted, postedWithoutConsent, notice, peer>>
active == result = "pending"

Init ==
    /\ ack = 0 /\ witness = FALSE /\ journal = "none" /\ proof = FALSE
    /\ result = "pending" /\ changed = FALSE /\ retries = 0 /\ deferred = 0
    /\ cutoff = 1 /\ frozen = 1
    /\ permitted = TRUE /\ postedWithoutConsent = FALSE
    /\ notice = "none" /\ peer = "due"

Prepare ==
    /\ active /\ permitted /\ journal = "none" /\ ~changed
    /\ journal' = IF ack = Chunks - 1 \/ Break = "earlySeal" THEN "seal" ELSE "part"
    /\ UNCHANGED <<ack, witness, result, proof, changed, retries, deferred, cutoff, frozen, control>>

Prefix ==
    /\ active /\ journal = "part" /\ permitted /\ ~changed
    /\ ack' = ack + 1 /\ journal' = "none"
    /\ witness' \in BOOLEAN
    /\ witness => witness'
    /\ UNCHANGED <<result, proof, changed, retries, deferred, cutoff, frozen, control>>

Rewrite ==
    /\ active /\ ~changed
    /\ changed' = TRUE
    /\ UNCHANGED <<ack, witness, journal, result, proof, retries, deferred, cutoff, frozen, control>>

Restart ==
    /\ active /\ permitted /\ changed /\ retries < 1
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
                    cutoff, frozen, permitted, postedWithoutConsent, peer>>

Seal ==
    /\ active /\ permitted /\ ~changed /\ journal = "seal"
    /\ \E event \in BOOLEAN :
        Finish(IF witness \/ event \/ Break = "noWitness" THEN "sent" ELSE "untracked",
               witness \/ event)

Lose ==
    /\ active /\ permitted
    /\ \E d \in {"skipped","failed","untracked"} :
        Finish(IF journal = "seal" /\ Break # "forgetAmbiguity" THEN "uncertain" ELSE d, FALSE)

Observe ==
    /\ active /\ permitted /\ deferred < Passes
    /\ deferred' = deferred + 1
    /\ UNCHANGED <<ack, witness, journal, result, proof, changed, retries, cutoff, frozen, control>>

Converge ==
    /\ active /\ permitted /\ (deferred = Passes \/ Break = "earlySkip")
    /\ journal # "seal" /\ Finish("deferred", FALSE)

Fence ==
    /\ permitted' = ~permitted
    /\ UNCHANGED <<data, cutoff, frozen, postedWithoutConsent, notice, peer>>

Deliver ==
    /\ ~active /\ notice # "ack" /\ (permitted \/ Break = "ignoreFence")
    /\ postedWithoutConsent' = ~permitted
    /\ notice' \in IF Break = "mutateEnd" THEN {"different","ack"} ELSE {notice,"ack"}
    /\ UNCHANGED <<data, cutoff, frozen, permitted, peer>>

DeliverPeer ==
    /\ peer = "due" /\ permitted
    /\ Break # "starvePeer" \/ notice = "ack"
    /\ peer' = "ack"
    /\ UNCHANGED <<data, cutoff, frozen, permitted, postedWithoutConsent, notice>>

Next == Prepare \/ Prefix \/ Rewrite \/ Restart \/ Recover \/ Seal \/ Lose \/ Observe \/ Converge \/ Fence \/ Deliver \/ DeliverPeer
Spec == Init /\ [][Next]_vars
LiveSpec == Init /\ [][Next]_vars /\ SF_vars(DeliverPeer) /\ WF_vars(Fence)
PrefixComplete == journal = "seal" => ack = Chunks - 1
HasWitness == result = "sent" => proof
ExactReplay == journal # "fork"
FrozenCutoff == frozen = 1
AmbiguityKept == ~active /\ journal = "seal" => result \in {"sent","uncertain","untracked"} /\ (result # "untracked" \/ ~witness)
EnoughPasses == result = "deferred" => deferred = Passes
OptIn == ~postedWithoutConsent
ImmutableNotice == IF active THEN notice = "none" ELSE notice \in {"ack",result}
PeerProgress == <>(peer = "ack")
=============================================================================
