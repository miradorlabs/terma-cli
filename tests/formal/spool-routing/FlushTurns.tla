---------------------------- MODULE FlushTurns ----------------------------
(*
 * Which background flushes run, wait, or leave when hooks queue events faster
 * than one flush delivers them:
 *   - internal/spool/turn.go   (TakeTurn: delivery.lock, then a waiting place)
 *   - internal/cli/spool.go    (flushInBackground: the place is per profile and sign-in,
 *                              and a sign-in that changed during the wait ends the flush)
 *   - internal/spool/flush.go  (Flush: one read of the queue under delivery.lock)
 * What one flush does with the events it read is SpoolRoutedFlush.tla. Here a
 * pass is one attempt at every queued event of the sign-in it runs as.
 *
 * Every hook appends one event and starts one flush. A frozen flush is one that
 * takes no step for a while, which every interleaving already allows. One person
 * may run `terma spool flush`, which waits for delivery.lock without a place and
 * reads the sign-in before it waits.
 *)
EXTENDS Integers, FiniteSets, TLC

CONSTANTS
    Hooks,         \* Hook processes, each appending one event and starting one flush
    Profiles,      \* TERMA_PROFILE values hooks run under
    Places,        \* turnPlaces in turn.go, for each profile and sign-in
    MaxKills,      \* Flushes that may be killed, wherever they are
    AllowPerson,   \* A person's flush competes for delivery.lock
    AllowSwitch,   \* Somebody else signs in under one profile
    Break          \* "none" or a vacuity break name from breaks.tsv

Person == "person"
Flushes == Hooks \cup (IF AllowPerson THEN {Person} ELSE {})
Free == "free"
Usable == IF Break = "onePlace" THEN 1 ELSE Places
Accounts == {"first", "second"}
Slots == Profiles \X Accounts \X (1..Places)

VARIABLES
    profile,       \* [Flushes -> Profiles]: fixed when the hook starts
    account,       \* [Profiles -> Accounts]: the sign-in on disk
    owner,         \* [Hooks -> Accounts \cup {"none"}]: who the hook's event belongs to
    tried,         \* Hooks whose event a flush signed in as its owner has read and tried to send
    delivery,      \* delivery.lock
    place,         \* [Slots -> Flushes \cup {Free}]: the next-<sender>-<i>.lock files
    pc,
    scan,          \* [Flushes -> 1..Places + 1]: the place TakeTurn tries next
    started,       \* [Flushes -> Accounts \cup {"none"}]: storedSignIn before the wait
    runsAs,        \* [Flushes -> Accounts \cup {"none"}]: the sign-in the flush sends with
    batch,         \* [Flushes -> SUBSET Hooks]: events the flush read
    killed         \* Flushes that were killed

vars == <<profile, account, owner, tried, delivery, place, pc, scan, started, runsAs, batch, killed>>

Queued == {h \in Hooks : owner[h] # "none"}
Ended == {"left", "done", "killed"}

TypeOK ==
    /\ profile \in [Flushes -> Profiles]
    /\ account \in [Profiles -> Accounts]
    /\ owner \in [Hooks -> Accounts \cup {"none"}]
    /\ tried \subseteq Hooks
    /\ delivery \in Flushes \cup {Free}
    /\ place \in [Slots -> Flushes \cup {Free}]
    /\ pc \in [Flushes -> {"append", "start", "try", "place", "wait", "turn", "signin",
                           "read", "send", "load", "lock"} \cup Ended]
    /\ scan \in [Flushes -> 1..(Places + 1)]
    /\ started \in [Flushes -> Accounts \cup {"none"}]
    /\ runsAs \in [Flushes -> Accounts \cup {"none"}]
    /\ batch \in [Flushes -> SUBSET Hooks]
    /\ killed \subseteq Flushes

Init ==
    /\ profile \in [Flushes -> Profiles]
    /\ account = [p \in Profiles |-> "first"]
    /\ owner = [h \in Hooks |-> "none"]
    /\ tried = {}
    /\ delivery = Free
    /\ place = [s \in Slots |-> Free]
    /\ pc = [f \in Flushes |-> IF f = Person THEN "load" ELSE "append"]
    /\ scan = [f \in Flushes |-> 1]
    /\ started = [f \in Flushes |-> "none"]
    /\ runsAs = [f \in Flushes |-> "none"]
    /\ batch = [f \in Flushes |-> {}]
    /\ killed = {}

Goto(f, where) == pc' = [pc EXCEPT ![f] = where]
LeavePlaces(f) == place' = [s \in Slots |-> IF place[s] = f THEN Free ELSE place[s]]

\* The hook appends its event and only then starts its flush.
Append(f) ==
    /\ pc[f] = "append"
    /\ owner' = [owner EXCEPT ![f] = account[profile[f]]]
    /\ Goto(f, "start")
    /\ UNCHANGED <<profile, account, tried, delivery, place, scan, runsAs, batch, killed, started>>

\* flushInBackground: config.Load and storedSignIn before TakeTurn.
Start(f) ==
    /\ pc[f] = "start"
    /\ started' = [started EXCEPT ![f] = account[profile[f]]]
    /\ Goto(f, "try")
    /\ UNCHANGED <<profile, account, owner, tried, delivery, place, scan, runsAs, batch, killed>>

\* TakeTurn: TryLock(delivery.lock).
Try(f) ==
    /\ pc[f] = "try"
    /\ IF delivery = Free
       THEN delivery' = f /\ Goto(f, "signin")
       ELSE Goto(f, IF Break = "leaveWhenBusy" THEN "left" ELSE "place") /\ UNCHANGED delivery
    /\ UNCHANGED <<profile, account, owner, tried, place, scan, started, runsAs, batch, killed>>

\* TakeTurn: TryLock on each waiting place of this sender in turn, else leave.
Place(f) ==
    /\ pc[f] = "place"
    /\ LET prof == IF Break = "onePlaceForAll" THEN CHOOSE p \in Profiles : TRUE ELSE profile[f]
           acct == IF Break = "placeAcrossSignIns" THEN "first" ELSE started[f]
           slot == <<prof, acct, scan[f]>>
       IN IF scan[f] > Usable
          THEN Goto(f, "left") /\ UNCHANGED <<place, scan>>
          ELSE IF place[slot] = Free
          THEN place' = (IF Break = "placeNotHeld" THEN place ELSE [place EXCEPT ![slot] = f]) /\ Goto(f, "wait") /\ UNCHANGED scan
          ELSE scan' = [scan EXCEPT ![f] = @ + 1] /\ UNCHANGED <<place, pc>>
    /\ UNCHANGED <<profile, account, owner, tried, delivery, started, runsAs, batch, killed>>

\* TakeTurn: the poll that finds delivery.lock free. The place is given up only after.
GetTurn(f) ==
    /\ pc[f] = "wait"
    /\ delivery = Free
    /\ delivery' = f
    /\ Goto(f, "turn")
    /\ UNCHANGED <<profile, account, owner, tried, place, scan, runsAs, batch, killed, started>>

LeavePlace(f) ==
    /\ pc[f] = "turn"
    /\ LeavePlaces(f)
    /\ Goto(f, "signin")
    /\ UNCHANGED <<profile, account, owner, tried, delivery, scan, runsAs, batch, killed, started>>

\* The old behavior of every flush: stop waiting after a while.
GiveUp(f) ==
    /\ Break = "waitTimesOut"
    /\ pc[f] = "wait"
    /\ LeavePlaces(f)
    /\ Goto(f, "left")
    /\ UNCHANGED <<profile, account, owner, tried, delivery, scan, runsAs, batch, killed, started>>

\* flushInBackground: config.Load again under the turn. A sign-in that changed ends the
\* flush; otherwise Router.Flush reads SignIn.Account().
ReadSignIn(f) ==
    /\ pc[f] = "signin"
    /\ IF account[profile[f]] = started[f] \/ Break = "noSignInCheck"
       THEN runsAs' = [runsAs EXCEPT ![f] = account[profile[f]]] /\ Goto(f, "read") /\ UNCHANGED delivery
       ELSE delivery' = Free /\ Goto(f, "left") /\ UNCHANGED runsAs
    /\ UNCHANGED <<profile, account, owner, tried, place, scan, started, batch, killed>>

\* Spool.Flush: the first readFlushBatch sets the budget, so later events are not read.
Read(f) ==
    /\ pc[f] = "read"
    /\ batch' = [batch EXCEPT ![f] = {h \in Queued : profile[h] = profile[f] /\ owner[h] = runsAs[f]}]
    /\ Goto(f, "send")
    /\ UNCHANGED <<profile, account, owner, tried, delivery, place, scan, runsAs, killed, started>>

Send(f) ==
    /\ pc[f] = "send"
    /\ tried' = tried \cup batch[f]
    /\ delivery' = Free
    /\ batch' = [batch EXCEPT ![f] = {}]
    /\ Goto(f, "done")
    /\ UNCHANGED <<profile, account, owner, place, scan, runsAs, killed, started>>

\* `terma spool flush` run by a person: Router.Flush reads the account, then
\* Spool.Flush waits for delivery.lock, or times out.
PersonLoad(f) ==
    /\ pc[f] = "load"
    /\ runsAs' = [runsAs EXCEPT ![f] = account[profile[f]]]
    /\ Goto(f, "lock")
    /\ UNCHANGED <<profile, account, owner, tried, delivery, place, scan, batch, killed, started>>

PersonLock(f) ==
    /\ pc[f] = "lock"
    /\ \/ delivery = Free /\ delivery' = f /\ Goto(f, "read")
       \/ delivery # Free /\ Goto(f, "left") /\ UNCHANGED delivery
    /\ UNCHANGED <<profile, account, owner, tried, place, scan, runsAs, batch, killed, started>>

\* The kernel drops a killed flush's locks.
Kill(f) ==
    /\ Cardinality(killed) < MaxKills
    /\ pc[f] \in {"start", "try", "place", "wait", "turn", "signin", "read", "send"}
    /\ killed' = killed \cup {f}
    /\ delivery' = IF delivery = f THEN Free ELSE delivery
    /\ LeavePlaces(f)
    /\ Goto(f, "killed")
    /\ UNCHANGED <<profile, account, owner, tried, scan, runsAs, batch, started>>

SwitchAccount(p) ==
    /\ AllowSwitch
    /\ \A q \in Profiles : account[q] = "first"
    /\ account' = [account EXCEPT ![p] = "second"]
    /\ UNCHANGED <<profile, owner, tried, delivery, place, pc, scan, runsAs, batch, killed, started>>

Step(f) ==
    \/ Append(f) \/ Start(f) \/ Try(f) \/ Place(f) \/ GetTurn(f) \/ LeavePlace(f) \/ GiveUp(f)
    \/ ReadSignIn(f) \/ Read(f) \/ Send(f) \/ PersonLoad(f) \/ PersonLock(f)

AllEnded == \A f \in Flushes : pc[f] \in Ended

Next ==
    \/ \E f \in Flushes : Step(f) \/ Kill(f)
    \/ \E p \in Profiles : SwitchAccount(p)
    \/ AllEnded /\ UNCHANGED vars

Spec == Init /\ [][Next]_vars

\* A frozen flush resumes or is killed, so every live flush keeps taking steps.
LiveSpec == Spec /\ \A f \in Flushes : WF_vars(Step(f)) /\ SF_vars(GetTurn(f))

\* Once no flush is running or waiting, every event of the account signed in now was
\* tried. The exception is an event whose own flush was killed: nothing ever stood in
\* for that one, and the next hook's flush picks it up.
NoneStranded ==
    AllEnded => \A h \in Queued :
        (owner[h] = account[profile[h]] /\ h \notin killed) => h \in tried

\* Few flushes stay: Places wait for each profile and sign-in, and one runs (OneRuns).
\* The rest are between two steps that do not wait.
FewStay ==
    \A p \in Profiles, a \in Accounts :
        Cardinality({f \in Flushes : pc[f] = "wait" /\ profile[f] = p /\ started[f] = a}) <= Places

OneRuns == Cardinality({f \in Flushes : pc[f] \in {"turn", "signin", "read", "send"}}) <= 1

\* A background flush sends only as the sign-in it started under, so the endpoint its
\* environment names never gets the next one's token.
SendsAsItStarted == \A f \in Flushes \ {Person} : runsAs[f] \in {"none", started[f]}

EveryFlushEnds == <>AllEnded

AnyHook == Permutations(Hooks)

===========================================================================
