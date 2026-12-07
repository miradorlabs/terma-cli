------------------------- MODULE SessionManifests -------------------------
(***************************************************************************)
(* Concurrent session manifests, flock/delta fallback, .owner hard-link /  *)
(* O_EXCL claiming, Consume/Merge/Prune/Retire, and Park/Unpark/Take in    *)
(* terma-cli (internal/session/ + internal/flock/).                        *)
(*                                                                         *)
(* Sync commit: 352c0b4d1263360e17e47713380bb7797f0e54a0                   *)
(*                                                                         *)
(* Code map:                                                               *)
(*   StartOp                 internal/session/session.go:201,496,515,      *)
(*                           572,584,612,636,667                           *)
(*   CreateMkdir             internal/session/session.go:178-181           *)
(*   FlockOpen               internal/flock/flock_unix.go:39-46            *)
(*                           internal/session/session.go:191-199           *)
(*   FlockAcquire            internal/flock/flock_unix.go:13-37,48-68      *)
(*   FlockTimeout            internal/flock/flock_unix.go:59-62            *)
(*   CreateCheckMissing      internal/session/session.go:183-188           *)
(*   ClaimReadOwner          internal/session/owner.go:54-94               *)
(*   ClaimLoad               internal/session/owner.go:95-102              *)
(*                           internal/session/session.go:322-358           *)
(*   ClaimLink               internal/session/owner.go:103-113,116-145     *)
(*   ClaimLinkOExclCreate    internal/session/owner.go:147-151             *)
(*   ClaimLinkOExclWrite     internal/session/owner.go:152-164             *)
(*   TouchCheckOwner         internal/session/session.go:214-223           *)
(*   TouchUnlockedManifest   internal/session/session.go:224-230           *)
(*   TouchUnlockedWriteDelta internal/session/session.go:231-237,310-320   *)
(*   TouchAfterOwnerDone     internal/session/session.go:238-247           *)
(*   TouchLockedLoad         internal/session/session.go:249-256,276-292   *)
(*   TouchLockedWrite        internal/session/session.go:257-265           *)
(*   ConsumeLoad             internal/session/session.go:501-507           *)
(*                           loadClaimed 360-369: load, claim, reload      *)
(*   ConsumeWrite            internal/session/session.go:508-512           *)
(*   MergeLoadSrc            internal/session/session.go:524-527           *)
(*   MergeLoadDst            internal/session/session.go:528-548           *)
(*                           loadClaimed 360-369: load, claim, reload      *)
(*   MergeAfterClaim         internal/session/session.go:540-548           *)
(*   MergeWriteInto          internal/session/session.go:549-562           *)
(*   MergeRemoveFrom         internal/session/session.go:563-569           *)
(*   PruneSnapshot           internal/session/session.go:716-721           *)
(*   PruneDeleteManifest     internal/session/session.go:722-728           *)
(*   PruneDeleteOwner        internal/session/session.go:728-730           *)
(*   PruneOwners             internal/session/owner.go:171-207             *)
(*   RetireCheckEmpty        internal/session/session.go:594-607           *)
(*   RetireUnlinkLock        internal/session/session.go:608               *)
(*                           internal/flock/flock.go:47-55                 *)
(*   RetireUnlock            internal/session/session.go:608               *)
(*                           internal/flock/flock_unix.go:28-31            *)
(*   RetireRemoveDir         internal/session/session.go:609               *)
(*   ParkWrite               internal/session/session.go:618-634           *)
(*   UnparkRead              internal/session/session.go:645-659           *)
(*   UnparkDeliverOk         internal/session/session.go:660-664           *)
(*   UnparkDeliverFail       internal/session/session.go:660-662           *)
(*   TakeRenameAndGlob       internal/session/session.go:676-685           *)
(*   TakeStepOk              internal/session/session.go:685-691           *)
(*   TakeStepFail            internal/session/session.go:687-689           *)
(*   Terminated              stuttering terminal step (no deadlock)        *)
(***************************************************************************)
EXTENDS Integers, FiniteSets, TLC

CONSTANTS
    Workers,               \* subset of {"w1", "w2", "w3", "w4"}
    Sessions,              \* subset of {"s1", "s2"}
    InitDirExists,         \* BOOLEAN: whether s.dir initially exists
    InitLockOld,           \* BOOLEAN: initial store.lock mtime < before (if InitDirExists)
    InitOldSessions,       \* SUBSET Sessions seeded with old Account A manifest+owner
    InitFreshASessions,    \* SUBSET Sessions seeded with fresh Account A manifest+owner
    InitFreshBSessions,    \* SUBSET Sessions seeded with fresh Account B manifest+owner
    InitEmptyOwner,        \* SUBSET Sessions seeded with a permanently empty 0-byte .owner file
    InitParkedOpen,        \* BOOLEAN: whether <name>.jsonl starts with initial item "p0"
    W1Acc, W2Acc, W3Acc, W4Acc,     \* "A" or "B"
    W1Ops, W2Ops, W3Ops, W4Ops,     \* SUBSET AllOps
    W1Sess, W2Sess, W3Sess, W4Sess, \* target session (or Merge "into")
    W1From, W2From, W3From, W4From, \* source session (for Merge)
    AllowLockTimeout,      \* BOOLEAN: acquire() may time out (!held) while lock is held
    AllowOExclFallback,    \* BOOLEAN: link() may use 2-step O_CREAT|O_EXCL writeExclusive
    AllowDeliverFail,      \* BOOLEAN: Unpark deliver / Take callback may return error
    MaxClaimRetries,       \* claim() retry cap (8 in Go)
    MaxCreateRetries,      \* create() retry cap (3 in Go)
    MaxInode,              \* bound on store.lock inode numbers (>= 3)
    FixLockHeld,           \* FALSE = real Go (Consume/Merge ignore !held); TRUE = require held
    FixParkMkdir,          \* FALSE = real Go (Park !held has no MkdirAll); TRUE = MkdirAll retry
    Break                  \* "none" or vacuity break name

AllOps == {"Touch", "Consume", "Merge", "Prune", "Retire", "Park", "Unpark", "Take"}
Accounts == {"A", "B"}
OwnerStates == {"none", "empty", "A", "B", "torn"}
ManifestAccounts == {"none", "A", "B"}
AllWorkerIds == {"w1", "w2", "w3", "w4"}
AllSessionIds == {"s1", "s2"}

ASSUME Workers \subseteq AllWorkerIds /\ Workers # {}
ASSUME Sessions \subseteq AllSessionIds /\ Sessions # {}
ASSUME InitDirExists \in BOOLEAN
ASSUME InitLockOld \in BOOLEAN
ASSUME InitOldSessions \subseteq Sessions
ASSUME InitFreshASessions \subseteq Sessions
ASSUME InitFreshBSessions \subseteq Sessions
ASSUME InitOldSessions \cap InitFreshASessions = {}
ASSUME InitOldSessions \cap InitFreshBSessions = {}
ASSUME InitFreshASessions \cap InitFreshBSessions = {}
ASSUME InitEmptyOwner \subseteq Sessions
ASSUME InitParkedOpen \in BOOLEAN
ASSUME AllowLockTimeout \in BOOLEAN
ASSUME AllowOExclFallback \in BOOLEAN
ASSUME AllowDeliverFail \in BOOLEAN
ASSUME MaxClaimRetries \in Nat \ {0}
ASSUME MaxCreateRetries \in Nat \ {0}
ASSUME MaxInode \in Nat \ {0}
ASSUME FixLockHeld \in BOOLEAN
ASSUME FixParkMkdir \in BOOLEAN
ASSUME Break \in {
    "none",
    "overwriteOwner",
    "noAdmitsFilter",
    "noMergeAccountCheck",
    "noTouchOwnerCheck",
    "noAfterOwnerCheck",
    "removeAllCurrentDeltas",
    "noFlockHeldCheck",
    "retireRemoveAll",
    "retireUnlocksBeforeUnlink",
    "unparkIgnoresHeld",
    "unparkRemovesAllCurrent",
    "unparkRemovesOnFail",
    "takeRemovesOnFail",
    "claimInfiniteRetry",
    "noUnlockOnConflict",
    "consumeSkipsClaim",
    "mergeSkipsClaim"
}

\* Derived per-worker configuration maps
WorkerAccount(w) ==
    CASE w = "w1" -> W1Acc
      [] w = "w2" -> W2Acc
      [] w = "w3" -> W3Acc
      [] w = "w4" -> W4Acc

WorkerOps(w) ==
    CASE w = "w1" -> W1Ops
      [] w = "w2" -> W2Ops
      [] w = "w3" -> W3Ops
      [] w = "w4" -> W4Ops

WorkerSess(w) ==
    CASE w = "w1" -> W1Sess
      [] w = "w2" -> W2Sess
      [] w = "w3" -> W3Sess
      [] w = "w4" -> W4Sess

WorkerFrom(w) ==
    CASE w = "w1" -> W1From
      [] w = "w2" -> W2From
      [] w = "w3" -> W3From
      [] w = "w4" -> W4From

SeedFile(k) == IF k = "s1" THEN "seed_s1" ELSE "seed_s2"

TouchFile(w) ==
    CASE w = "w1" -> "f_w1"
      [] w = "w2" -> "f_w2"
      [] w = "w3" -> "f_w3"
      [] w = "w4" -> "f_w4"

Files == {"seed_s1", "seed_s2", "f_w1", "f_w2", "f_w3", "f_w4", "p0"}

FileOwner(f) ==
    CASE f = "seed_s1" -> IF "s1" \in InitFreshBSessions THEN "B" ELSE "A"
      [] f = "seed_s2" -> IF "s2" \in InitFreshBSessions THEN "B" ELSE "A"
      [] f = "f_w1" -> W1Acc
      [] f = "f_w2" -> W2Acc
      [] f = "f_w3" -> W3Acc
      [] f = "f_w4" -> W4Acc
      [] f = "p0" -> "A"

TerminalPCs == {"done_ok", "done_conflict", "done_err"}

AllPCs == {
    "idle",
    "create_mkdir",
    "flock_open",
    "flock_lock",
    "create_check_missing",
    "claim_read_owner",
    "claim_load",
    "claim_link",
    "claim_oexcl_write",
    "touch_check_owner",
    "touch_unlocked_manifest",
    "touch_unlocked_write_delta",
    "touch_after_owner_done",
    "touch_locked_load",
    "touch_locked_write",
    "consume_load",
    "consume_reload",
    "consume_write",
    "merge_load_src",
    "merge_load_dst",
    "merge_reload_dst",
    "merge_after_claim",
    "merge_write_into",
    "merge_remove_from",
    "prune_snapshot",
    "prune_delete_manifest",
    "prune_delete_owner",
    "prune_owners",
    "retire_check_empty",
    "retire_unlink_lock",
    "retire_unlock",
    "retire_remove_dir",
    "park_write",
    "unpark_read",
    "unpark_deliver",
    "take_rename",
    "take_step"
} \cup TerminalPCs

VARIABLES
    \* Disk state: store directory & flock inode
    dirExists,
    lockInode,
    lockOld,
    nextInode,

    \* Disk state: session manifests, owners, deltas
    ownerFile,
    ownerOld,
    manifestExists,
    manifestAccount,
    manifestFiles,
    manifestOld,
    deltaExists,
    deltaSess,
    deltaAccount,
    deltaFiles,
    deltaOld,

    \* Disk state: parked files (<name>.jsonl and <name>~<w>.jsonl)
    parkedOpen,
    parkedClosed,

    \* Per-worker execution state
    pc,
    op,
    wOpenInode,
    wLockInode,
    wHeld,
    wInCrit,
    wCreateTries,
    wClaimTries,
    wClaimSess,
    wClaimReturn,
    wLinkAcc,
    wClaimedOwner,
    wAfterOwner,
    wSnapDeltas,
    wSrcDeltas,
    wBufFiles,
    wBufAcc,
    wBufOld,
    wSrcFiles,
    wSrcAcc,
    wPruneTargets,
    wPruneNoDeltas,
    wReadOpen,
    wReadClosed,
    wReadItems,
    wTakeQueue,

    \* Ghost state for invariants
    freshTouchedOk,
    consumedFiles,
    mergedInto,
    parkedOk,
    deliveredItems,
    badOwnerOverwrite,
    badCrossAccountMerge,
    badParkRetireEnoent,
    badRetireClobber

diskLockVars == <<dirExists, lockInode, lockOld, nextInode>>
diskManifestVars == <<ownerFile, ownerOld, manifestExists, manifestAccount, manifestFiles, manifestOld,
                      deltaExists, deltaSess, deltaAccount, deltaFiles, deltaOld>>
diskParkVars == <<parkedOpen, parkedClosed>>
workerCoreVars == <<pc, op, wOpenInode, wLockInode, wHeld, wInCrit, wCreateTries, wClaimTries,
                    wClaimSess, wClaimReturn, wLinkAcc, wClaimedOwner, wAfterOwner>>
workerDataVars == <<wSnapDeltas, wSrcDeltas, wBufFiles, wBufAcc, wBufOld, wSrcFiles, wSrcAcc,
                    wPruneTargets, wPruneNoDeltas, wReadOpen, wReadClosed, wReadItems, wTakeQueue>>
ghostVars == <<freshTouchedOk, consumedFiles, mergedInto, parkedOk, deliveredItems,
               badOwnerOverwrite, badCrossAccountMerge, badParkRetireEnoent, badRetireClobber>>
vars == <<diskLockVars, diskManifestVars, diskParkVars, workerCoreVars, workerDataVars, ghostVars>>

-----------------------------------------------------------------------------
(* Pure helpers mirroring owner.go:23-46 and session.go:99-101,294-358 *)

Conflicts(a, b) ==
    a \in Accounts /\ b \in Accounts /\ a # b

OwnerClaimed(k) == ownerFile[k] \in Accounts
OwnerUnreadable(k) == ownerFile[k] \in {"empty", "torn"}

OwnerConflicts(k, acc) ==
    OwnerClaimed(k) /\ Conflicts(ownerFile[k], acc)

OwnerEffective(k, fallback) ==
    IF OwnerClaimed(k) THEN ownerFile[k] ELSE fallback

OwnerAdmits(k, stored, storedAcc, acc) ==
    IF Break = "noAdmitsFilter" THEN TRUE
    ELSE ~OwnerConflicts(k, acc) /\ (~stored \/ ~Conflicts(storedAcc, acc))

DeltasFor(k) ==
    {d \in Workers : deltaExists[d] /\ deltaSess[d] = k}

AdmittedDeltas(k) ==
    {d \in DeltasFor(k) :
        OwnerAdmits(k, manifestExists[k],
                    IF manifestExists[k] THEN manifestAccount[k] ELSE "none",
                    deltaAccount[d])}

ClaimedFromDeltas(ds) ==
    LET accs == {deltaAccount[d] : d \in ds} \ {"none"}
    IN IF Cardinality(accs) = 1 THEN CHOOSE a \in accs : TRUE ELSE "none"

ResolveAccount(k, stored, storedAcc, ds) ==
    IF stored THEN OwnerEffective(k, storedAcc)
    ELSE OwnerEffective(k, ClaimedFromDeltas(ds))

SessionExistsInLoad(k) ==
    ~OwnerUnreadable(k) /\ (manifestExists[k] \/ AdmittedDeltas(k) # {})

EffectiveFiles(k) ==
    (IF manifestExists[k] THEN manifestFiles[k] ELSE {})
    \cup UNION {deltaFiles[d] : d \in AdmittedDeltas(k)}

EffectiveAccount(k) ==
    ResolveAccount(k, manifestExists[k],
                   IF manifestExists[k] THEN manifestAccount[k] ELSE "none",
                   AdmittedDeltas(k))

EffectiveOld(k) ==
    (~manifestExists[k] \/ manifestOld[k])
    /\ (\A d \in AdmittedDeltas(k) : deltaOld[d])

HasParked ==
    parkedOpen # {} \/ (\E p \in Workers : parkedClosed[p] # {})

StoreHasNoData ==
    /\ \A k \in Sessions : ~manifestExists[k] /\ ownerFile[k] = "none"
    /\ \A d \in Workers : ~deltaExists[d]
    /\ ~HasParked

StoreCompletelyEmpty ==
    StoreHasNoData /\ lockInode = 0

InodeLockedByOther(w, ino) ==
    ino > 0 /\ \E u \in Workers \ {w} : wLockInode[u] = ino

HasRetire == \E w \in Workers : "Retire" \in WorkerOps(w)

AllDone == \A w \in Workers : pc[w] \in TerminalPCs

UnlockVars(w) ==
    /\ wOpenInode' = [wOpenInode EXCEPT ![w] = 0]
    /\ wLockInode' = [wLockInode EXCEPT ![w] = 0]
    /\ wHeld' = [wHeld EXCEPT ![w] = FALSE]
    /\ wInCrit' = [wInCrit EXCEPT ![w] = FALSE]

PostAcquirePC(w, held) ==
    CASE op[w] = "Touch" ->
            IF held THEN "claim_read_owner" ELSE "create_check_missing"
      [] op[w] = "Park" ->
            IF held THEN "park_write" ELSE "create_check_missing"
      [] op[w] = "Consume" ->
            IF ~held /\ FixLockHeld THEN "done_ok" ELSE "consume_load"
      [] op[w] = "Merge" ->
            IF ~held /\ FixLockHeld THEN "done_ok" ELSE "merge_load_src"
      [] op[w] = "Prune" ->
            IF held THEN "prune_snapshot" ELSE "done_ok"
      [] op[w] = "Retire" ->
            IF held THEN "prune_snapshot" ELSE "done_ok"
      [] op[w] = "Unpark" ->
            IF held \/ Break = "unparkIgnoresHeld" THEN "unpark_read" ELSE "done_ok"
      [] op[w] = "Take" ->
            IF held THEN "take_rename" ELSE "done_ok"
      [] OTHER -> "done_err"

SeededSessions == InitOldSessions \cup InitFreshASessions \cup InitFreshBSessions

-----------------------------------------------------------------------------
Init ==
    /\ dirExists = InitDirExists
    /\ lockInode = IF InitDirExists THEN 1 ELSE 0
    /\ lockOld = InitLockOld
    /\ nextInode = IF InitDirExists THEN 2 ELSE 1
    /\ ownerFile = [k \in Sessions |->
            IF k \in InitEmptyOwner THEN "empty"
            ELSE IF k \in InitFreshBSessions THEN "B"
            ELSE IF k \in (InitOldSessions \cup InitFreshASessions) THEN "A"
            ELSE "none"]
    /\ ownerOld = [k \in Sessions |-> k \in InitOldSessions]
    /\ manifestExists = [k \in Sessions |-> k \in SeededSessions]
    /\ manifestAccount = [k \in Sessions |->
            IF k \in InitFreshBSessions THEN "B"
            ELSE IF k \in (InitOldSessions \cup InitFreshASessions) THEN "A"
            ELSE "none"]
    /\ manifestFiles = [k \in Sessions |->
            IF k \in SeededSessions THEN {SeedFile(k)} ELSE {}]
    /\ manifestOld = [k \in Sessions |-> k \in InitOldSessions]
    /\ deltaExists = [w \in Workers |-> FALSE]
    /\ deltaSess = [w \in Workers |-> WorkerSess(w)]
    /\ deltaAccount = [w \in Workers |-> "none"]
    /\ deltaFiles = [w \in Workers |-> {}]
    /\ deltaOld = [w \in Workers |-> FALSE]
    /\ parkedOpen = IF InitParkedOpen THEN {"p0"} ELSE {}
    /\ parkedClosed = [w \in Workers |-> {}]
    /\ pc = [w \in Workers |-> "idle"]
    /\ op = [w \in Workers |-> "none"]
    /\ wOpenInode = [w \in Workers |-> 0]
    /\ wLockInode = [w \in Workers |-> 0]
    /\ wHeld = [w \in Workers |-> FALSE]
    /\ wInCrit = [w \in Workers |-> FALSE]
    /\ wCreateTries = [w \in Workers |-> 0]
    /\ wClaimTries = [w \in Workers |-> 0]
    /\ wClaimSess = [w \in Workers |-> WorkerSess(w)]
    /\ wClaimReturn = [w \in Workers |-> "none"]
    /\ wLinkAcc = [w \in Workers |-> "none"]
    /\ wClaimedOwner = [w \in Workers |-> "none"]
    /\ wAfterOwner = [w \in Workers |-> "none"]
    /\ wSnapDeltas = [w \in Workers |-> {}]
    /\ wSrcDeltas = [w \in Workers |-> {}]
    /\ wBufFiles = [w \in Workers |-> {}]
    /\ wBufAcc = [w \in Workers |-> "none"]
    /\ wBufOld = [w \in Workers |-> FALSE]
    /\ wSrcFiles = [w \in Workers |-> {}]
    /\ wSrcAcc = [w \in Workers |-> "none"]
    /\ wPruneTargets = [w \in Workers |-> {}]
    /\ wPruneNoDeltas = [w \in Workers |-> {}]
    /\ wReadOpen = [w \in Workers |-> FALSE]
    /\ wReadClosed = [w \in Workers |-> {}]
    /\ wReadItems = [w \in Workers |-> {}]
    /\ wTakeQueue = [w \in Workers |-> {}]
    /\ freshTouchedOk = [k \in Sessions |->
            IF k \in (InitFreshASessions \cup InitFreshBSessions) THEN {SeedFile(k)} ELSE {}]
    /\ consumedFiles = [k \in Sessions |-> {}]
    /\ mergedInto = [k \in Sessions |-> "none"]
    /\ parkedOk = IF InitParkedOpen THEN {"p0"} ELSE {}
    /\ deliveredItems = {}
    /\ badOwnerOverwrite = FALSE
    /\ badCrossAccountMerge = FALSE
    /\ badParkRetireEnoent = FALSE
    /\ badRetireClobber = FALSE

-----------------------------------------------------------------------------
(* 1. Start operation *)

StartOpW(w, chosen) ==
    /\ pc[w] = "idle"
    /\ chosen \in WorkerOps(w)
    /\ op' = [op EXCEPT ![w] = chosen]
    /\ wCreateTries' = [wCreateTries EXCEPT ![w] = 0]
    /\ wClaimTries' = [wClaimTries EXCEPT ![w] = 0]
    /\ wClaimSess' = [wClaimSess EXCEPT ![w] = WorkerSess(w)]
    /\ wClaimReturn' = [wClaimReturn EXCEPT ![w] = IF chosen = "Touch" THEN "touch_init" ELSE "none"]
    /\ CASE chosen \in {"Touch", "Park"} ->
            pc' = [pc EXCEPT ![w] = "create_mkdir"]
         [] chosen \in {"Consume", "Merge", "Prune", "Retire"} ->
            IF ~dirExists THEN pc' = [pc EXCEPT ![w] = "done_ok"]
            ELSE pc' = [pc EXCEPT ![w] = IF HasRetire THEN "flock_open" ELSE "flock_lock"]
         [] chosen \in {"Unpark", "Take"} ->
            IF ~HasParked THEN pc' = [pc EXCEPT ![w] = "done_ok"]
            ELSE pc' = [pc EXCEPT ![w] = IF HasRetire THEN "flock_open" ELSE "flock_lock"]
    /\ UNCHANGED <<diskLockVars, diskManifestVars, diskParkVars,
                   wOpenInode, wLockInode, wHeld, wInCrit, wLinkAcc, wClaimedOwner, wAfterOwner,
                   workerDataVars, ghostVars>>

StartOp == \E w \in Workers : \E chosen \in WorkerOps(w) : StartOpW(w, chosen)

-----------------------------------------------------------------------------
(* 2. create() / acquire() / flock.Lock *)

CreateMkdirW(w) ==
    /\ pc[w] = "create_mkdir"
    /\ dirExists' = TRUE
    /\ wCreateTries' = [wCreateTries EXCEPT ![w] = @ + 1]
    /\ pc' = [pc EXCEPT ![w] = IF HasRetire THEN "flock_open" ELSE "flock_lock"]
    /\ UNCHANGED <<lockInode, lockOld, nextInode, diskManifestVars, diskParkVars,
                   op, wOpenInode, wLockInode, wHeld, wInCrit, wClaimTries, wClaimSess,
                   wClaimReturn, wLinkAcc, wClaimedOwner, wAfterOwner, workerDataVars, ghostVars>>

CreateMkdir == \E w \in Workers : CreateMkdirW(w)

FlockOpenW(w) ==
    /\ pc[w] = "flock_open"
    /\ IF ~dirExists THEN
          /\ wHeld' = [wHeld EXCEPT ![w] = FALSE]
          /\ wInCrit' = [wInCrit EXCEPT ![w] = FALSE]
          /\ pc' = [pc EXCEPT ![w] = PostAcquirePC(w, FALSE)]
          /\ UNCHANGED <<diskLockVars, wOpenInode>>
       ELSE IF lockInode = 0 THEN
          /\ nextInode <= MaxInode
          /\ lockInode' = nextInode
          /\ lockOld' = FALSE
          /\ nextInode' = nextInode + 1
          /\ wOpenInode' = [wOpenInode EXCEPT ![w] = nextInode]
          /\ pc' = [pc EXCEPT ![w] = "flock_lock"]
          /\ UNCHANGED <<dirExists, wHeld, wInCrit>>
       ELSE
          /\ wOpenInode' = [wOpenInode EXCEPT ![w] = lockInode]
          /\ pc' = [pc EXCEPT ![w] = "flock_lock"]
          /\ UNCHANGED <<diskLockVars, wHeld, wInCrit>>
    /\ UNCHANGED <<diskManifestVars, diskParkVars, op, wLockInode, wCreateTries, wClaimTries,
                   wClaimSess, wClaimReturn, wLinkAcc, wClaimedOwner, wAfterOwner,
                   workerDataVars, ghostVars>>

FlockOpen == \E w \in Workers : FlockOpenW(w)

FlockAcquireW(w) ==
    /\ pc[w] = "flock_lock"
    /\ IF HasRetire THEN
          LET ino == wOpenInode[w] IN
          /\ ~InodeLockedByOther(w, ino)
          /\ IF (dirExists /\ lockInode = ino) \/ Break = "noFlockHeldCheck" THEN
                /\ wOpenInode' = [wOpenInode EXCEPT ![w] = 0]
                /\ wLockInode' = [wLockInode EXCEPT ![w] = ino]
                /\ wHeld' = [wHeld EXCEPT ![w] = TRUE]
                /\ wInCrit' = [wInCrit EXCEPT ![w] = TRUE]
                /\ pc' = [pc EXCEPT ![w] = PostAcquirePC(w, TRUE)]
                /\ UNCHANGED diskLockVars
             ELSE
                /\ wOpenInode' = [wOpenInode EXCEPT ![w] = 0]
                /\ wLockInode' = [wLockInode EXCEPT ![w] = 0]
                /\ wHeld' = [wHeld EXCEPT ![w] = FALSE]
                /\ wInCrit' = [wInCrit EXCEPT ![w] = FALSE]
                /\ pc' = [pc EXCEPT ![w] = "flock_open"]
                /\ UNCHANGED diskLockVars
       ELSE
          IF ~dirExists THEN
             /\ wHeld' = [wHeld EXCEPT ![w] = FALSE]
             /\ wInCrit' = [wInCrit EXCEPT ![w] = FALSE]
             /\ pc' = [pc EXCEPT ![w] = PostAcquirePC(w, FALSE)]
             /\ UNCHANGED <<diskLockVars, wOpenInode, wLockInode>>
          ELSE IF lockInode = 0 THEN
             /\ nextInode <= MaxInode
             /\ lockInode' = nextInode
             /\ lockOld' = FALSE
             /\ nextInode' = nextInode + 1
             /\ wLockInode' = [wLockInode EXCEPT ![w] = nextInode]
             /\ wHeld' = [wHeld EXCEPT ![w] = TRUE]
             /\ wInCrit' = [wInCrit EXCEPT ![w] = TRUE]
             /\ pc' = [pc EXCEPT ![w] = PostAcquirePC(w, TRUE)]
             /\ UNCHANGED <<dirExists, wOpenInode>>
          ELSE
             /\ ~InodeLockedByOther(w, lockInode)
             /\ wLockInode' = [wLockInode EXCEPT ![w] = lockInode]
             /\ wHeld' = [wHeld EXCEPT ![w] = TRUE]
             /\ wInCrit' = [wInCrit EXCEPT ![w] = TRUE]
             /\ pc' = [pc EXCEPT ![w] = PostAcquirePC(w, TRUE)]
             /\ UNCHANGED <<diskLockVars, wOpenInode>>
    /\ UNCHANGED <<diskManifestVars, diskParkVars, op, wCreateTries, wClaimTries,
                   wClaimSess, wClaimReturn, wLinkAcc, wClaimedOwner, wAfterOwner,
                   workerDataVars, ghostVars>>

FlockTimeoutW(w) ==
    /\ pc[w] = "flock_lock"
    /\ AllowLockTimeout
    /\ LET targetIno == IF HasRetire THEN wOpenInode[w] ELSE lockInode IN
       InodeLockedByOther(w, targetIno)
    /\ wOpenInode' = [wOpenInode EXCEPT ![w] = 0]
    /\ wLockInode' = [wLockInode EXCEPT ![w] = 0]
    /\ wHeld' = [wHeld EXCEPT ![w] = FALSE]
    /\ wInCrit' = [wInCrit EXCEPT ![w] = FALSE]
    /\ pc' = [pc EXCEPT ![w] = PostAcquirePC(w, FALSE)]
    /\ UNCHANGED <<diskLockVars, diskManifestVars, diskParkVars, op, wCreateTries, wClaimTries,
                   wClaimSess, wClaimReturn, wLinkAcc, wClaimedOwner, wAfterOwner,
                   workerDataVars, ghostVars>>

FlockAcquire == \E w \in Workers : FlockAcquireW(w)
FlockTimeout == \E w \in Workers : FlockTimeoutW(w)

CreateCheckMissingW(w) ==
    /\ pc[w] = "create_check_missing"
    /\ IF ~dirExists /\ wCreateTries[w] < MaxCreateRetries THEN
          pc' = [pc EXCEPT ![w] = "create_mkdir"]
       ELSE
          pc' = [pc EXCEPT ![w] = IF op[w] = "Touch" THEN "claim_read_owner" ELSE "park_write"]
    /\ UNCHANGED <<diskLockVars, diskManifestVars, diskParkVars,
                   op, wOpenInode, wLockInode, wHeld, wInCrit, wCreateTries, wClaimTries,
                   wClaimSess, wClaimReturn, wLinkAcc, wClaimedOwner, wAfterOwner,
                   workerDataVars, ghostVars>>

CreateCheckMissing == \E w \in Workers : CreateCheckMissingW(w)

-----------------------------------------------------------------------------
(* 3. claim() & link() / writeExclusive() in owner.go:54-164 *)

ClaimExitSuccess(w, acc) ==
    CASE wClaimReturn[w] = "touch_init" ->
            /\ wClaimedOwner' = [wClaimedOwner EXCEPT ![w] = acc]
            /\ pc' = [pc EXCEPT ![w] = "touch_check_owner"]
            /\ UNCHANGED wAfterOwner
      [] wClaimReturn[w] = "touch_after" ->
            /\ wAfterOwner' = [wAfterOwner EXCEPT ![w] = acc]
            /\ pc' = [pc EXCEPT ![w] = "touch_after_owner_done"]
            /\ UNCHANGED wClaimedOwner
      [] wClaimReturn[w] = "merge_into" ->
            /\ wClaimedOwner' = [wClaimedOwner EXCEPT ![w] = acc]
            /\ pc' = [pc EXCEPT ![w] = "merge_after_claim"]
            /\ UNCHANGED wAfterOwner
      [] wClaimReturn[w] = "consume_reload" ->
            /\ pc' = [pc EXCEPT ![w] = "consume_reload"]
            /\ UNCHANGED <<wClaimedOwner, wAfterOwner>>
      [] wClaimReturn[w] = "merge_reload_dst" ->
            /\ pc' = [pc EXCEPT ![w] = "merge_reload_dst"]
            /\ UNCHANGED <<wClaimedOwner, wAfterOwner>>

ClaimExitError(w) ==
    CASE wClaimReturn[w] = "touch_after" ->
            /\ deltaExists' = [deltaExists EXCEPT ![w] = FALSE]
            /\ pc' = [pc EXCEPT ![w] = "done_conflict"]
            /\ UnlockVars(w)
      [] OTHER ->
            /\ pc' = [pc EXCEPT ![w] = "done_conflict"]
            /\ UNCHANGED deltaExists
            /\ IF Break = "noUnlockOnConflict" THEN
                  UNCHANGED <<wOpenInode, wLockInode, wHeld, wInCrit>>
               ELSE UnlockVars(w)

ClaimReadOwnerW(w) ==
    /\ pc[w] = "claim_read_owner"
    /\ LET k == wClaimSess[w] IN
       CASE ownerFile[k] = "empty" ->
            IF Break = "claimInfiniteRetry" THEN
               /\ wClaimTries' = [wClaimTries EXCEPT ![w] = IF @ = 0 THEN 1 ELSE 0]
               /\ pc' = [pc EXCEPT ![w] = "claim_read_owner"]
               /\ UNCHANGED <<wOpenInode, wLockInode, wHeld, wInCrit,
                              wClaimedOwner, wAfterOwner, deltaExists>>
            ELSE IF wClaimTries[w] + 1 < MaxClaimRetries THEN
               /\ wClaimTries' = [wClaimTries EXCEPT ![w] = @ + 1]
               /\ pc' = [pc EXCEPT ![w] = "claim_read_owner"]
               /\ UNCHANGED <<wOpenInode, wLockInode, wHeld, wInCrit,
                              wClaimedOwner, wAfterOwner, deltaExists>>
            ELSE
               /\ ClaimExitError(w)
               /\ UNCHANGED <<wClaimTries, wClaimedOwner, wAfterOwner>>
         [] ownerFile[k] = "torn" ->
            /\ ClaimExitError(w)
            /\ UNCHANGED <<wClaimTries, wClaimedOwner, wAfterOwner>>
         [] ownerFile[k] \in Accounts ->
            /\ ClaimExitSuccess(w, ownerFile[k])
            /\ UNCHANGED <<wClaimTries, wOpenInode, wLockInode, wHeld, wInCrit, deltaExists>>
         [] ownerFile[k] = "none" ->
            /\ pc' = [pc EXCEPT ![w] = "claim_load"]
            /\ UNCHANGED <<wClaimTries, wOpenInode, wLockInode, wHeld, wInCrit,
                           wClaimedOwner, wAfterOwner, deltaExists>>
    /\ UNCHANGED <<diskLockVars, ownerFile, ownerOld, manifestExists, manifestAccount,
                   manifestFiles, manifestOld, deltaSess, deltaAccount, deltaFiles, deltaOld,
                   diskParkVars, op, wCreateTries, wClaimSess, wClaimReturn, wLinkAcc,
                   workerDataVars, ghostVars>>

ClaimReadOwner == \E w \in Workers : ClaimReadOwnerW(w)

ClaimLoadW(w) ==
    /\ pc[w] = "claim_load"
    /\ LET k == wClaimSess[w] IN
       IF OwnerUnreadable(k) THEN
          /\ ClaimExitError(w)
          /\ UNCHANGED wLinkAcc
       ELSE
          /\ wLinkAcc' = [wLinkAcc EXCEPT ![w] =
                IF SessionExistsInLoad(k) THEN EffectiveAccount(k) ELSE WorkerAccount(w)]
          /\ pc' = [pc EXCEPT ![w] = "claim_link"]
          /\ UNCHANGED <<wOpenInode, wLockInode, wHeld, wInCrit, deltaExists>>
    /\ UNCHANGED <<diskLockVars, ownerFile, ownerOld, manifestExists, manifestAccount,
                   manifestFiles, manifestOld, deltaSess, deltaAccount, deltaFiles, deltaOld,
                   diskParkVars, op, wCreateTries, wClaimTries, wClaimSess, wClaimReturn,
                   wClaimedOwner, wAfterOwner, workerDataVars, ghostVars>>

ClaimLoad == \E w \in Workers : ClaimLoadW(w)

ClaimLinkW(w) ==
    /\ pc[w] = "claim_link"
    /\ LET k == wClaimSess[w]
           acc == wLinkAcc[w] IN
       IF ownerFile[k] = "none" \/ Break = "overwriteOwner" THEN
          /\ dirExists' = TRUE
          /\ ownerFile' = [ownerFile EXCEPT ![k] = acc]
          /\ ownerOld' = [ownerOld EXCEPT ![k] = FALSE]
          /\ badOwnerOverwrite' = (badOwnerOverwrite \/ (ownerFile[k] \in Accounts /\ ownerFile[k] # acc))
          /\ ClaimExitSuccess(w, acc)
          /\ UNCHANGED <<wClaimTries, wOpenInode, wLockInode, wHeld, wInCrit, deltaExists>>
       ELSE
          /\ IF wClaimTries[w] + 1 < MaxClaimRetries THEN
                /\ wClaimTries' = [wClaimTries EXCEPT ![w] = @ + 1]
                /\ pc' = [pc EXCEPT ![w] = "claim_read_owner"]
                /\ UNCHANGED <<wOpenInode, wLockInode, wHeld, wInCrit, deltaExists,
                               wClaimedOwner, wAfterOwner>>
             ELSE
                /\ ClaimExitError(w)
                /\ UNCHANGED <<wClaimTries, wClaimedOwner, wAfterOwner>>
          /\ UNCHANGED <<dirExists, ownerFile, ownerOld, badOwnerOverwrite>>
    /\ UNCHANGED <<lockInode, lockOld, nextInode, manifestExists, manifestAccount,
                   manifestFiles, manifestOld, deltaSess, deltaAccount, deltaFiles, deltaOld,
                   diskParkVars, op, wCreateTries, wClaimSess, wClaimReturn, wLinkAcc,
                   workerDataVars, freshTouchedOk, consumedFiles, mergedInto, parkedOk,
                   deliveredItems, badCrossAccountMerge, badParkRetireEnoent, badRetireClobber>>

ClaimLinkOExclCreateW(w) ==
    /\ pc[w] = "claim_link"
    /\ AllowOExclFallback
    /\ LET k == wClaimSess[w] IN
       /\ ownerFile[k] = "none"
       /\ dirExists' = TRUE
       /\ ownerFile' = [ownerFile EXCEPT ![k] = "empty"]
       /\ ownerOld' = [ownerOld EXCEPT ![k] = FALSE]
       /\ pc' = [pc EXCEPT ![w] = "claim_oexcl_write"]
    /\ UNCHANGED <<lockInode, lockOld, nextInode, manifestExists, manifestAccount,
                   manifestFiles, manifestOld, deltaExists, deltaSess, deltaAccount, deltaFiles, deltaOld,
                   diskParkVars, op, wOpenInode, wLockInode, wHeld, wInCrit, wCreateTries, wClaimTries,
                   wClaimSess, wClaimReturn, wLinkAcc, wClaimedOwner, wAfterOwner,
                   workerDataVars, ghostVars>>

ClaimLinkOExclWriteW(w) ==
    /\ pc[w] = "claim_oexcl_write"
    /\ LET k == wClaimSess[w]
           acc == wLinkAcc[w] IN
       /\ ownerFile' = [ownerFile EXCEPT ![k] = acc]
       /\ ClaimExitSuccess(w, acc)
    /\ UNCHANGED <<diskLockVars, ownerOld, manifestExists, manifestAccount, manifestFiles, manifestOld,
                   deltaExists, deltaSess, deltaAccount, deltaFiles, deltaOld,
                   diskParkVars, op, wOpenInode, wLockInode, wHeld, wInCrit, wCreateTries, wClaimTries,
                   wClaimSess, wClaimReturn, wLinkAcc, workerDataVars, ghostVars>>

ClaimLink == \E w \in Workers : ClaimLinkW(w)
ClaimLinkOExclCreate == \E w \in Workers : ClaimLinkOExclCreateW(w)
ClaimLinkOExclWrite == \E w \in Workers : ClaimLinkOExclWriteW(w)

-----------------------------------------------------------------------------
(* 4. Touch (session.go:201-266) *)

TouchCheckOwnerW(w) ==
    /\ pc[w] = "touch_check_owner"
    /\ IF Conflicts(wClaimedOwner[w], WorkerAccount(w)) /\ Break # "noTouchOwnerCheck" THEN
          /\ pc' = [pc EXCEPT ![w] = "done_conflict"]
          /\ IF Break = "noUnlockOnConflict" THEN
                UNCHANGED <<wOpenInode, wLockInode, wHeld, wInCrit>>
             ELSE UnlockVars(w)
       ELSE IF ~wHeld[w] THEN
          /\ pc' = [pc EXCEPT ![w] = "touch_unlocked_manifest"]
          /\ UNCHANGED <<wOpenInode, wLockInode, wHeld, wInCrit>>
       ELSE
          /\ pc' = [pc EXCEPT ![w] = "touch_locked_load"]
          /\ UNCHANGED <<wOpenInode, wLockInode, wHeld, wInCrit>>
    /\ UNCHANGED <<diskLockVars, diskManifestVars, diskParkVars, op, wCreateTries, wClaimTries,
                   wClaimSess, wClaimReturn, wLinkAcc, wClaimedOwner, wAfterOwner,
                   workerDataVars, ghostVars>>

TouchCheckOwner == \E w \in Workers : TouchCheckOwnerW(w)

TouchUnlockedManifestW(w) ==
    /\ pc[w] = "touch_unlocked_manifest"
    /\ LET k == WorkerSess(w) IN
       IF manifestExists[k] /\ Conflicts(manifestAccount[k], WorkerAccount(w)) THEN
          pc' = [pc EXCEPT ![w] = "done_conflict"]
       ELSE
          pc' = [pc EXCEPT ![w] = "touch_unlocked_write_delta"]
    /\ UNCHANGED <<diskLockVars, diskManifestVars, diskParkVars, op, wOpenInode, wLockInode,
                   wHeld, wInCrit, wCreateTries, wClaimTries, wClaimSess, wClaimReturn,
                   wLinkAcc, wClaimedOwner, wAfterOwner, workerDataVars, ghostVars>>

TouchUnlockedManifest == \E w \in Workers : TouchUnlockedManifestW(w)

TouchUnlockedWriteDeltaW(w) ==
    /\ pc[w] = "touch_unlocked_write_delta"
    /\ LET k == WorkerSess(w)
           acc == IF Break = "noTouchOwnerCheck" THEN WorkerAccount(w) ELSE wClaimedOwner[w] IN
       /\ dirExists' = TRUE
       /\ deltaExists' = [deltaExists EXCEPT ![w] = TRUE]
       /\ deltaSess' = [deltaSess EXCEPT ![w] = k]
       /\ deltaAccount' = [deltaAccount EXCEPT ![w] = acc]
       /\ deltaFiles' = [deltaFiles EXCEPT ![w] = {TouchFile(w)}]
       /\ deltaOld' = [deltaOld EXCEPT ![w] = FALSE]
       /\ IF Break = "noAfterOwnerCheck" THEN
             /\ pc' = [pc EXCEPT ![w] = "done_ok"]
             /\ freshTouchedOk' = [freshTouchedOk EXCEPT ![k] = @ \cup {TouchFile(w)}]
             /\ UNCHANGED <<wClaimTries, wClaimReturn>>
          ELSE
             /\ wClaimTries' = [wClaimTries EXCEPT ![w] = 0]
             /\ wClaimReturn' = [wClaimReturn EXCEPT ![w] = "touch_after"]
             /\ pc' = [pc EXCEPT ![w] = "claim_read_owner"]
             /\ UNCHANGED freshTouchedOk
    /\ UNCHANGED <<lockInode, lockOld, nextInode, ownerFile, ownerOld, manifestExists,
                   manifestAccount, manifestFiles, manifestOld, diskParkVars,
                   op, wOpenInode, wLockInode, wHeld, wInCrit, wCreateTries, wClaimSess,
                   wLinkAcc, wClaimedOwner, wAfterOwner, workerDataVars,
                   consumedFiles, mergedInto, parkedOk, deliveredItems,
                   badOwnerOverwrite, badCrossAccountMerge, badParkRetireEnoent, badRetireClobber>>

TouchUnlockedWriteDelta == \E w \in Workers : TouchUnlockedWriteDeltaW(w)

TouchAfterOwnerDoneW(w) ==
    /\ pc[w] = "touch_after_owner_done"
    /\ LET k == WorkerSess(w) IN
       IF wAfterOwner[w] # wClaimedOwner[w] THEN
          /\ deltaExists' = [deltaExists EXCEPT ![w] = FALSE]
          /\ pc' = [pc EXCEPT ![w] = "done_conflict"]
          /\ UNCHANGED freshTouchedOk
       ELSE
          /\ pc' = [pc EXCEPT ![w] = "done_ok"]
          /\ freshTouchedOk' = [freshTouchedOk EXCEPT ![k] = @ \cup {TouchFile(w)}]
          /\ UNCHANGED deltaExists
    /\ UNCHANGED <<diskLockVars, ownerFile, ownerOld, manifestExists, manifestAccount,
                   manifestFiles, manifestOld, deltaSess, deltaAccount, deltaFiles, deltaOld,
                   diskParkVars, op, wOpenInode, wLockInode, wHeld, wInCrit, wCreateTries,
                   wClaimTries, wClaimSess, wClaimReturn, wLinkAcc, wClaimedOwner, wAfterOwner,
                   workerDataVars, consumedFiles, mergedInto, parkedOk, deliveredItems,
                   badOwnerOverwrite, badCrossAccountMerge, badParkRetireEnoent, badRetireClobber>>

TouchAfterOwnerDone == \E w \in Workers : TouchAfterOwnerDoneW(w)

TouchLockedLoadW(w) ==
    /\ pc[w] = "touch_locked_load"
    /\ LET k == WorkerSess(w) IN
       IF OwnerUnreadable(k) THEN
          /\ pc' = [pc EXCEPT ![w] = "done_conflict"]
          /\ UnlockVars(w)
          /\ UNCHANGED <<wSnapDeltas, wBufFiles, wBufAcc, wBufOld>>
       ELSE
          LET hasM == SessionExistsInLoad(k)
              mAcc == EffectiveAccount(k)
              mFiles == IF hasM THEN EffectiveFiles(k) ELSE {}
              touchedAcc == IF Break = "noTouchOwnerCheck" THEN WorkerAccount(w) ELSE wClaimedOwner[w]
          IN
          IF hasM /\ Conflicts(mAcc, WorkerAccount(w)) /\ Break # "noTouchOwnerCheck" THEN
             /\ pc' = [pc EXCEPT ![w] = "done_conflict"]
             /\ UnlockVars(w)
             /\ UNCHANGED <<wSnapDeltas, wBufFiles, wBufAcc, wBufOld>>
          ELSE
             /\ wSnapDeltas' = [wSnapDeltas EXCEPT ![w] = DeltasFor(k)]
             /\ wBufFiles' = [wBufFiles EXCEPT ![w] = mFiles \cup {TouchFile(w)}]
             /\ wBufAcc' = [wBufAcc EXCEPT ![w] = IF hasM THEN mAcc ELSE touchedAcc]
             /\ wBufOld' = [wBufOld EXCEPT ![w] = FALSE]
             /\ pc' = [pc EXCEPT ![w] = "touch_locked_write"]
             /\ UNCHANGED <<wOpenInode, wLockInode, wHeld, wInCrit>>
    /\ UNCHANGED <<diskLockVars, diskManifestVars, diskParkVars, op, wCreateTries, wClaimTries,
                   wClaimSess, wClaimReturn, wLinkAcc, wClaimedOwner, wAfterOwner,
                   wSrcDeltas, wSrcFiles, wSrcAcc, wPruneTargets, wPruneNoDeltas,
                   wReadOpen, wReadClosed, wReadItems, wTakeQueue, ghostVars>>

TouchLockedLoad == \E w \in Workers : TouchLockedLoadW(w)

TouchLockedWriteW(w) ==
    /\ pc[w] = "touch_locked_write"
    /\ LET k == WorkerSess(w)
           toDrop == IF Break = "removeAllCurrentDeltas" THEN DeltasFor(k) ELSE wSnapDeltas[w] IN
       /\ dirExists' = TRUE
       /\ manifestExists' = [manifestExists EXCEPT ![k] = TRUE]
       /\ manifestAccount' = [manifestAccount EXCEPT ![k] = wBufAcc[w]]
       /\ manifestFiles' = [manifestFiles EXCEPT ![k] = wBufFiles[w]]
       /\ manifestOld' = [manifestOld EXCEPT ![k] = FALSE]
       /\ deltaExists' = [d \in Workers |-> IF d \in toDrop THEN FALSE ELSE deltaExists[d]]
       /\ freshTouchedOk' = [freshTouchedOk EXCEPT ![k] = @ \cup {TouchFile(w)}]
       /\ pc' = [pc EXCEPT ![w] = "done_ok"]
       /\ UnlockVars(w)
    /\ UNCHANGED <<lockInode, lockOld, nextInode, ownerFile, ownerOld,
                   deltaSess, deltaAccount, deltaFiles, deltaOld, diskParkVars,
                   op, wCreateTries, wClaimTries, wClaimSess, wClaimReturn, wLinkAcc,
                   wClaimedOwner, wAfterOwner, workerDataVars,
                   consumedFiles, mergedInto, parkedOk, deliveredItems,
                   badOwnerOverwrite, badCrossAccountMerge, badParkRetireEnoent, badRetireClobber>>

TouchLockedWrite == \E w \in Workers : TouchLockedWriteW(w)

-----------------------------------------------------------------------------
(* 5. Consume (session.go:360-369,496-513) *)

ConsumeLoadW(w) ==
    /\ pc[w] \in {"consume_load", "consume_reload"}
    /\ LET k == WorkerSess(w) IN
       IF ~SessionExistsInLoad(k) THEN
          /\ pc' = [pc EXCEPT ![w] = IF OwnerUnreadable(k) THEN "done_err" ELSE "done_ok"]
          /\ UnlockVars(w)
          /\ UNCHANGED <<wSnapDeltas, wBufFiles, wBufAcc, wBufOld, wClaimTries, wClaimSess, wClaimReturn>>
       ELSE IF pc[w] = "consume_load" /\ Break # "consumeSkipsClaim" THEN
          /\ wClaimTries' = [wClaimTries EXCEPT ![w] = 0]
          /\ wClaimSess' = [wClaimSess EXCEPT ![w] = k]
          /\ wClaimReturn' = [wClaimReturn EXCEPT ![w] = "consume_reload"]
          /\ pc' = [pc EXCEPT ![w] = "claim_read_owner"]
          /\ UNCHANGED <<wOpenInode, wLockInode, wHeld, wInCrit, wSnapDeltas, wBufFiles, wBufAcc, wBufOld>>
       ELSE
          /\ wSnapDeltas' = [wSnapDeltas EXCEPT ![w] = DeltasFor(k)]
          /\ wBufFiles' = [wBufFiles EXCEPT ![w] = EffectiveFiles(k) \ {SeedFile(k)}]
          /\ wBufAcc' = [wBufAcc EXCEPT ![w] = EffectiveAccount(k)]
          /\ wBufOld' = [wBufOld EXCEPT ![w] = EffectiveOld(k)]
          /\ pc' = [pc EXCEPT ![w] = "consume_write"]
          /\ UNCHANGED <<wOpenInode, wLockInode, wHeld, wInCrit, wClaimTries, wClaimSess, wClaimReturn>>
    /\ UNCHANGED <<diskLockVars, diskManifestVars, diskParkVars, op, wCreateTries,
                   wLinkAcc, wClaimedOwner, wAfterOwner,
                   wSrcDeltas, wSrcFiles, wSrcAcc, wPruneTargets, wPruneNoDeltas,
                   wReadOpen, wReadClosed, wReadItems, wTakeQueue, ghostVars>>

ConsumeLoad == \E w \in Workers : ConsumeLoadW(w)

ConsumeWriteW(w) ==
    /\ pc[w] = "consume_write"
    /\ LET k == WorkerSess(w)
           toDrop == IF Break = "removeAllCurrentDeltas" THEN DeltasFor(k) ELSE wSnapDeltas[w] IN
       /\ dirExists' = TRUE
       /\ manifestExists' = [manifestExists EXCEPT ![k] = TRUE]
       /\ manifestAccount' = [manifestAccount EXCEPT ![k] = wBufAcc[w]]
       /\ manifestFiles' = [manifestFiles EXCEPT ![k] = wBufFiles[w]]
       /\ manifestOld' = [manifestOld EXCEPT ![k] = wBufOld[w]]
       /\ deltaExists' = [d \in Workers |-> IF d \in toDrop THEN FALSE ELSE deltaExists[d]]
       /\ consumedFiles' = [consumedFiles EXCEPT ![k] = @ \cup {SeedFile(k)}]
       /\ pc' = [pc EXCEPT ![w] = "done_ok"]
       /\ UnlockVars(w)
    /\ UNCHANGED <<lockInode, lockOld, nextInode, ownerFile, ownerOld, deltaSess, deltaAccount, deltaFiles, deltaOld,
                   diskParkVars, op, wCreateTries, wClaimTries, wClaimSess, wClaimReturn, wLinkAcc,
                   wClaimedOwner, wAfterOwner, workerDataVars,
                   freshTouchedOk, mergedInto, parkedOk, deliveredItems,
                   badOwnerOverwrite, badCrossAccountMerge, badParkRetireEnoent, badRetireClobber>>

ConsumeWrite == \E w \in Workers : ConsumeWriteW(w)

-----------------------------------------------------------------------------
(* 6. Merge (session.go:360-369,515-570) *)

MergeLoadSrcW(w) ==
    /\ pc[w] = "merge_load_src"
    /\ LET from == WorkerFrom(w) IN
       IF ~SessionExistsInLoad(from) THEN
          /\ pc' = [pc EXCEPT ![w] = IF OwnerUnreadable(from) THEN "done_err" ELSE "done_ok"]
          /\ UnlockVars(w)
          /\ UNCHANGED <<wSrcDeltas, wSrcFiles, wSrcAcc>>
       ELSE
          /\ wSrcDeltas' = [wSrcDeltas EXCEPT ![w] = DeltasFor(from)]
          /\ wSrcFiles' = [wSrcFiles EXCEPT ![w] = EffectiveFiles(from)]
          /\ wSrcAcc' = [wSrcAcc EXCEPT ![w] = EffectiveAccount(from)]
          /\ pc' = [pc EXCEPT ![w] = "merge_load_dst"]
          /\ UNCHANGED <<wOpenInode, wLockInode, wHeld, wInCrit>>
    /\ UNCHANGED <<diskLockVars, diskManifestVars, diskParkVars, op, wCreateTries, wClaimTries,
                   wClaimSess, wClaimReturn, wLinkAcc, wClaimedOwner, wAfterOwner,
                   wSnapDeltas, wBufFiles, wBufAcc, wBufOld, wPruneTargets, wPruneNoDeltas,
                   wReadOpen, wReadClosed, wReadItems, wTakeQueue, ghostVars>>

MergeLoadSrc == \E w \in Workers : MergeLoadSrcW(w)

MergeLoadDstW(w) ==
    /\ pc[w] \in {"merge_load_dst", "merge_reload_dst"}
    /\ LET into == WorkerSess(w) IN
       IF OwnerUnreadable(into) THEN
          /\ pc' = [pc EXCEPT ![w] = "done_conflict"]
          /\ UnlockVars(w)
          /\ UNCHANGED <<wSnapDeltas, wBufFiles, wBufAcc, wClaimTries, wClaimSess, wClaimReturn>>
       ELSE IF ~SessionExistsInLoad(into) THEN
          LET eff == OwnerEffective(into, WorkerAccount(w)) IN
          IF wSrcAcc[w] # eff /\ Break # "noMergeAccountCheck" THEN
             /\ pc' = [pc EXCEPT ![w] = "done_conflict"]
             /\ UnlockVars(w)
             /\ UNCHANGED <<wSnapDeltas, wBufFiles, wBufAcc, wClaimTries, wClaimSess, wClaimReturn>>
          ELSE
             /\ wSnapDeltas' = [wSnapDeltas EXCEPT ![w] = DeltasFor(into)]
             /\ wBufFiles' = [wBufFiles EXCEPT ![w] = {}]
             /\ wBufAcc' = [wBufAcc EXCEPT ![w] = "none"]
             /\ wClaimTries' = [wClaimTries EXCEPT ![w] = 0]
             /\ wClaimSess' = [wClaimSess EXCEPT ![w] = into]
             /\ wClaimReturn' = [wClaimReturn EXCEPT ![w] = "merge_into"]
             /\ pc' = [pc EXCEPT ![w] = "claim_read_owner"]
             /\ UNCHANGED <<wOpenInode, wLockInode, wHeld, wInCrit>>
       ELSE IF pc[w] = "merge_load_dst" /\ Break # "mergeSkipsClaim" THEN
          /\ wClaimTries' = [wClaimTries EXCEPT ![w] = 0]
          /\ wClaimSess' = [wClaimSess EXCEPT ![w] = into]
          /\ wClaimReturn' = [wClaimReturn EXCEPT ![w] = "merge_reload_dst"]
          /\ pc' = [pc EXCEPT ![w] = "claim_read_owner"]
          /\ UNCHANGED <<wOpenInode, wLockInode, wHeld, wInCrit, wSnapDeltas, wBufFiles, wBufAcc>>
       ELSE
          LET dAcc == EffectiveAccount(into) IN
          IF wSrcAcc[w] # dAcc /\ Break # "noMergeAccountCheck" THEN
             /\ pc' = [pc EXCEPT ![w] = "done_conflict"]
             /\ UnlockVars(w)
             /\ UNCHANGED <<wSnapDeltas, wBufFiles, wBufAcc, wClaimTries, wClaimSess, wClaimReturn>>
          ELSE
             /\ wSnapDeltas' = [wSnapDeltas EXCEPT ![w] = DeltasFor(into)]
             /\ wBufFiles' = [wBufFiles EXCEPT ![w] = EffectiveFiles(into)]
             /\ wBufAcc' = [wBufAcc EXCEPT ![w] = dAcc]
             /\ pc' = [pc EXCEPT ![w] = "merge_write_into"]
             /\ UNCHANGED <<wOpenInode, wLockInode, wHeld, wInCrit, wClaimTries, wClaimSess, wClaimReturn>>
    /\ UNCHANGED <<diskLockVars, diskManifestVars, diskParkVars, op, wCreateTries,
                   wLinkAcc, wClaimedOwner, wAfterOwner, wSrcDeltas, wBufOld, wSrcFiles, wSrcAcc,
                   wPruneTargets, wPruneNoDeltas, wReadOpen, wReadClosed, wReadItems, wTakeQueue, ghostVars>>

MergeLoadDst == \E w \in Workers : MergeLoadDstW(w)

MergeAfterClaimW(w) ==
    /\ pc[w] = "merge_after_claim"
    /\ IF wSrcAcc[w] # wClaimedOwner[w] /\ Break # "noMergeAccountCheck" THEN
          /\ pc' = [pc EXCEPT ![w] = "done_conflict"]
          /\ UnlockVars(w)
          /\ UNCHANGED wBufAcc
       ELSE
          /\ wBufAcc' = [wBufAcc EXCEPT ![w] = wClaimedOwner[w]]
          /\ pc' = [pc EXCEPT ![w] = "merge_write_into"]
          /\ UNCHANGED <<wOpenInode, wLockInode, wHeld, wInCrit>>
    /\ UNCHANGED <<diskLockVars, diskManifestVars, diskParkVars, op, wCreateTries, wClaimTries,
                   wClaimSess, wClaimReturn, wLinkAcc, wClaimedOwner, wAfterOwner,
                   wSnapDeltas, wSrcDeltas, wBufFiles, wBufOld, wSrcFiles, wSrcAcc,
                   wPruneTargets, wPruneNoDeltas, wReadOpen, wReadClosed, wReadItems, wTakeQueue, ghostVars>>

MergeAfterClaim == \E w \in Workers : MergeAfterClaimW(w)

MergeWriteIntoW(w) ==
    /\ pc[w] = "merge_write_into"
    /\ LET from == WorkerFrom(w)
           into == WorkerSess(w)
           mergedFiles == wBufFiles[w] \cup wSrcFiles[w]
           cross == (wBufAcc[w] \in Accounts /\ \E f \in mergedFiles : FileOwner(f) # wBufAcc[w])
                    \/ (ownerFile[into] \in Accounts /\ wSrcAcc[w] \in Accounts /\ wSrcAcc[w] # ownerFile[into])
       IN
       /\ dirExists' = TRUE
       /\ manifestExists' = [manifestExists EXCEPT ![into] = TRUE]
       /\ manifestAccount' = [manifestAccount EXCEPT ![into] = wBufAcc[w]]
       /\ manifestFiles' = [manifestFiles EXCEPT ![into] = mergedFiles]
       /\ manifestOld' = [manifestOld EXCEPT ![into] = FALSE]
       /\ deltaExists' = [d \in Workers |-> IF d \in wSnapDeltas[w] THEN FALSE ELSE deltaExists[d]]
       /\ mergedInto' = [mergedInto EXCEPT ![from] = into]
       /\ badCrossAccountMerge' = (badCrossAccountMerge \/ cross)
       /\ pc' = [pc EXCEPT ![w] = "merge_remove_from"]
       /\ UNCHANGED <<wOpenInode, wLockInode, wHeld, wInCrit>>
    /\ UNCHANGED <<lockInode, lockOld, nextInode, ownerFile, ownerOld, deltaSess, deltaAccount, deltaFiles, deltaOld,
                   diskParkVars, op, wCreateTries, wClaimTries, wClaimSess, wClaimReturn, wLinkAcc,
                   wClaimedOwner, wAfterOwner, workerDataVars,
                   freshTouchedOk, consumedFiles, parkedOk, deliveredItems,
                   badOwnerOverwrite, badParkRetireEnoent, badRetireClobber>>

MergeWriteInto == \E w \in Workers : MergeWriteIntoW(w)

MergeRemoveFromW(w) ==
    /\ pc[w] = "merge_remove_from"
    /\ LET from == WorkerFrom(w) IN
       /\ manifestExists' = [manifestExists EXCEPT ![from] = FALSE]
       /\ manifestAccount' = [manifestAccount EXCEPT ![from] = "none"]
       /\ manifestFiles' = [manifestFiles EXCEPT ![from] = {}]
       /\ manifestOld' = [manifestOld EXCEPT ![from] = FALSE]
       /\ deltaExists' = [d \in Workers |-> IF d \in wSrcDeltas[w] THEN FALSE ELSE deltaExists[d]]
       /\ pc' = [pc EXCEPT ![w] = "done_ok"]
       /\ UnlockVars(w)
    /\ UNCHANGED <<diskLockVars, ownerFile, ownerOld, deltaSess, deltaAccount, deltaFiles, deltaOld,
                   diskParkVars, op, wCreateTries, wClaimTries, wClaimSess, wClaimReturn, wLinkAcc,
                   wClaimedOwner, wAfterOwner, workerDataVars, ghostVars>>

MergeRemoveFrom == \E w \in Workers : MergeRemoveFromW(w)

-----------------------------------------------------------------------------
(* 7. Prune (session.go:572-582,716-751) & Retire (session.go:584-610) *)

PruneSnapshotW(w) ==
    /\ pc[w] = "prune_snapshot"
    /\ LET targets == {k \in Sessions : SessionExistsInLoad(k) /\ EffectiveOld(k)}
           snapD == {d \in Workers : deltaExists[d] /\ deltaSess[d] \in targets}
       IN
       /\ wPruneTargets' = [wPruneTargets EXCEPT ![w] = targets]
       /\ wSnapDeltas' = [wSnapDeltas EXCEPT ![w] = snapD]
       /\ pc' = [pc EXCEPT ![w] = "prune_delete_manifest"]
    /\ UNCHANGED <<diskLockVars, diskManifestVars, diskParkVars,
                   op, wOpenInode, wLockInode, wHeld, wInCrit, wCreateTries, wClaimTries,
                   wClaimSess, wClaimReturn, wLinkAcc, wClaimedOwner, wAfterOwner,
                   wSrcDeltas, wBufFiles, wBufAcc, wBufOld, wSrcFiles, wSrcAcc,
                   wPruneNoDeltas, wReadOpen, wReadClosed, wReadItems, wTakeQueue, ghostVars>>

PruneSnapshot == \E w \in Workers : PruneSnapshotW(w)

PruneDeleteManifestW(w) ==
    /\ pc[w] = "prune_delete_manifest"
    /\ LET targets == wPruneTargets[w]
           newDeltaExists == [d \in Workers |-> IF d \in wSnapDeltas[w] THEN FALSE ELSE deltaExists[d]]
           noDeltas == {k \in targets :
                            ~(\E d \in Workers : newDeltaExists[d] /\ deltaSess[d] = k)}
       IN
       /\ deltaExists' = newDeltaExists
       /\ manifestExists' = [k \in Sessions |-> IF k \in targets THEN FALSE ELSE manifestExists[k]]
       /\ manifestAccount' = [k \in Sessions |-> IF k \in targets THEN "none" ELSE manifestAccount[k]]
       /\ manifestFiles' = [k \in Sessions |-> IF k \in targets THEN {} ELSE manifestFiles[k]]
       /\ manifestOld' = [k \in Sessions |-> IF k \in targets THEN FALSE ELSE manifestOld[k]]
       /\ wPruneNoDeltas' = [wPruneNoDeltas EXCEPT ![w] = noDeltas]
       /\ pc' = [pc EXCEPT ![w] = "prune_delete_owner"]
    /\ UNCHANGED <<diskLockVars, ownerFile, ownerOld, deltaSess, deltaAccount, deltaFiles, deltaOld,
                   diskParkVars, op, wOpenInode, wLockInode, wHeld, wInCrit, wCreateTries,
                   wClaimTries, wClaimSess, wClaimReturn, wLinkAcc, wClaimedOwner, wAfterOwner,
                   wSnapDeltas, wSrcDeltas, wBufFiles, wBufAcc, wBufOld, wSrcFiles, wSrcAcc,
                   wPruneTargets, wReadOpen, wReadClosed, wReadItems, wTakeQueue, ghostVars>>

PruneDeleteManifest == \E w \in Workers : PruneDeleteManifestW(w)

PruneDeleteOwnerW(w) ==
    /\ pc[w] = "prune_delete_owner"
    /\ LET drop == wPruneNoDeltas[w] IN
       /\ ownerFile' = [k \in Sessions |-> IF k \in drop THEN "none" ELSE ownerFile[k]]
       /\ ownerOld' = [k \in Sessions |-> IF k \in drop THEN FALSE ELSE ownerOld[k]]
       /\ pc' = [pc EXCEPT ![w] = "prune_owners"]
    /\ UNCHANGED <<diskLockVars, manifestExists, manifestAccount, manifestFiles, manifestOld,
                   deltaExists, deltaSess, deltaAccount, deltaFiles, deltaOld, diskParkVars,
                   op, wOpenInode, wLockInode, wHeld, wInCrit, wCreateTries, wClaimTries,
                   wClaimSess, wClaimReturn, wLinkAcc, wClaimedOwner, wAfterOwner,
                   workerDataVars, ghostVars>>

PruneDeleteOwner == \E w \in Workers : PruneDeleteOwnerW(w)

PruneOwnersW(w) ==
    /\ pc[w] = "prune_owners"
    /\ LET loneOld == {k \in Sessions :
            ownerFile[k] # "none" /\ ownerOld[k] /\ ~manifestExists[k] /\ DeltasFor(k) = {}}
       IN
       /\ ownerFile' = [k \in Sessions |-> IF k \in loneOld THEN "none" ELSE ownerFile[k]]
       /\ ownerOld' = [k \in Sessions |-> IF k \in loneOld THEN FALSE ELSE ownerOld[k]]
       /\ IF op[w] = "Retire" THEN
             /\ pc' = [pc EXCEPT ![w] = "retire_check_empty"]
             /\ UNCHANGED <<wOpenInode, wLockInode, wHeld, wInCrit>>
          ELSE
             /\ pc' = [pc EXCEPT ![w] = "done_ok"]
             /\ UnlockVars(w)
    /\ UNCHANGED <<diskLockVars, manifestExists, manifestAccount, manifestFiles, manifestOld,
                   deltaExists, deltaSess, deltaAccount, deltaFiles, deltaOld, diskParkVars,
                   op, wCreateTries, wClaimTries, wClaimSess, wClaimReturn, wLinkAcc,
                   wClaimedOwner, wAfterOwner, workerDataVars, ghostVars>>

PruneOwners == \E w \in Workers : PruneOwnersW(w)

RetireCheckEmptyW(w) ==
    /\ pc[w] = "retire_check_empty"
    /\ IF StoreHasNoData /\ lockInode > 0 /\ lockOld THEN
          /\ pc' = [pc EXCEPT ![w] =
                IF Break = "retireUnlocksBeforeUnlink" THEN "retire_unlock" ELSE "retire_unlink_lock"]
          /\ UNCHANGED <<wOpenInode, wLockInode, wHeld, wInCrit>>
       ELSE
          /\ pc' = [pc EXCEPT ![w] = "done_ok"]
          /\ UnlockVars(w)
    /\ UNCHANGED <<diskLockVars, diskManifestVars, diskParkVars, op, wCreateTries, wClaimTries,
                   wClaimSess, wClaimReturn, wLinkAcc, wClaimedOwner, wAfterOwner,
                   workerDataVars, ghostVars>>

RetireCheckEmpty == \E w \in Workers : RetireCheckEmptyW(w)

RetireUnlinkLockW(w) ==
    /\ pc[w] = "retire_unlink_lock"
    /\ lockInode' = 0
    /\ lockOld' = FALSE
    /\ wInCrit' = [wInCrit EXCEPT ![w] = FALSE]
    /\ pc' = [pc EXCEPT ![w] =
            IF Break = "retireUnlocksBeforeUnlink" THEN "retire_remove_dir" ELSE "retire_unlock"]
    /\ UNCHANGED <<dirExists, nextInode, diskManifestVars, diskParkVars,
                   op, wOpenInode, wLockInode, wHeld, wCreateTries, wClaimTries,
                   wClaimSess, wClaimReturn, wLinkAcc, wClaimedOwner, wAfterOwner,
                   workerDataVars, ghostVars>>

RetireUnlinkLock == \E w \in Workers : RetireUnlinkLockW(w)

RetireUnlockW(w) ==
    /\ pc[w] = "retire_unlock"
    /\ wLockInode' = [wLockInode EXCEPT ![w] = 0]
    /\ wHeld' = [wHeld EXCEPT ![w] = FALSE]
    /\ wInCrit' = [wInCrit EXCEPT ![w] = FALSE]
    /\ pc' = [pc EXCEPT ![w] =
            IF Break = "retireUnlocksBeforeUnlink" THEN "retire_unlink_lock" ELSE "retire_remove_dir"]
    /\ UNCHANGED <<diskLockVars, diskManifestVars, diskParkVars, op, wOpenInode,
                   wCreateTries, wClaimTries, wClaimSess, wClaimReturn, wLinkAcc,
                   wClaimedOwner, wAfterOwner, workerDataVars, ghostVars>>

RetireUnlock == \E w \in Workers : RetireUnlockW(w)

RetireRemoveDirW(w) ==
    /\ pc[w] = "retire_remove_dir"
    /\ IF Break = "retireRemoveAll" THEN
          /\ dirExists' = FALSE
          /\ lockInode' = 0
          /\ lockOld' = FALSE
          /\ ownerFile' = [k \in Sessions |-> "none"]
          /\ ownerOld' = [k \in Sessions |-> FALSE]
          /\ manifestExists' = [k \in Sessions |-> FALSE]
          /\ manifestAccount' = [k \in Sessions |-> "none"]
          /\ manifestFiles' = [k \in Sessions |-> {}]
          /\ manifestOld' = [k \in Sessions |-> FALSE]
          /\ deltaExists' = [d \in Workers |-> FALSE]
          /\ parkedOpen' = {}
          /\ parkedClosed' = [p \in Workers |-> {}]
          /\ badRetireClobber' = (badRetireClobber \/ ~StoreCompletelyEmpty)
          /\ UNCHANGED <<nextInode, deltaSess, deltaAccount, deltaFiles, deltaOld>>
       ELSE IF dirExists /\ StoreCompletelyEmpty THEN
          /\ dirExists' = FALSE
          /\ UNCHANGED <<lockInode, lockOld, nextInode, diskManifestVars, diskParkVars, badRetireClobber>>
       ELSE
          /\ UNCHANGED <<diskLockVars, diskManifestVars, diskParkVars, badRetireClobber>>
    /\ pc' = [pc EXCEPT ![w] = "done_ok"]
    /\ UNCHANGED <<op, wOpenInode, wLockInode, wHeld, wInCrit, wCreateTries, wClaimTries,
                   wClaimSess, wClaimReturn, wLinkAcc, wClaimedOwner, wAfterOwner,
                   workerDataVars, freshTouchedOk, consumedFiles, mergedInto, parkedOk,
                   deliveredItems, badOwnerOverwrite, badCrossAccountMerge, badParkRetireEnoent>>

RetireRemoveDir == \E w \in Workers : RetireRemoveDirW(w)

-----------------------------------------------------------------------------
(* 8. Park, Unpark, Take (session.go:612-705) *)

ParkWriteW(w) ==
    /\ pc[w] = "park_write"
    /\ IF wHeld[w] THEN
          IF ~dirExists THEN
             /\ badRetireClobber' = TRUE
             /\ pc' = [pc EXCEPT ![w] = "done_err"]
             /\ UnlockVars(w)
             /\ UNCHANGED <<dirExists, parkedOpen, parkedClosed, parkedOk, badParkRetireEnoent>>
          ELSE
             /\ parkedOpen' = parkedOpen \cup {TouchFile(w)}
             /\ parkedOk' = parkedOk \cup {TouchFile(w)}
             /\ pc' = [pc EXCEPT ![w] = "done_ok"]
             /\ UnlockVars(w)
             /\ UNCHANGED <<dirExists, parkedClosed, badRetireClobber, badParkRetireEnoent>>
       ELSE
          IF ~dirExists /\ ~FixParkMkdir THEN
             /\ badParkRetireEnoent' = TRUE
             /\ pc' = [pc EXCEPT ![w] = "done_err"]
             /\ UNCHANGED <<dirExists, parkedOpen, parkedClosed, parkedOk,
                            wOpenInode, wLockInode, wHeld, wInCrit, badRetireClobber>>
          ELSE
             /\ dirExists' = TRUE
             /\ parkedClosed' = [parkedClosed EXCEPT ![w] = @ \cup {TouchFile(w)}]
             /\ parkedOk' = parkedOk \cup {TouchFile(w)}
             /\ pc' = [pc EXCEPT ![w] = "done_ok"]
             /\ UNCHANGED <<parkedOpen, wOpenInode, wLockInode, wHeld, wInCrit,
                            badRetireClobber, badParkRetireEnoent>>
    /\ UNCHANGED <<lockInode, lockOld, nextInode, diskManifestVars, op, wCreateTries,
                   wClaimTries, wClaimSess, wClaimReturn, wLinkAcc, wClaimedOwner, wAfterOwner,
                   workerDataVars, freshTouchedOk, consumedFiles, mergedInto, deliveredItems,
                   badOwnerOverwrite, badCrossAccountMerge>>

ParkWrite == \E w \in Workers : ParkWriteW(w)

UnparkReadW(w) ==
    /\ pc[w] = "unpark_read"
    /\ LET closed == {p \in Workers : parkedClosed[p] # {}}
           openHas == parkedOpen # {}
           items == parkedOpen \cup UNION {parkedClosed[p] : p \in closed}
       IN
       IF items = {} THEN
          /\ pc' = [pc EXCEPT ![w] = "done_ok"]
          /\ UnlockVars(w)
          /\ UNCHANGED <<wReadOpen, wReadClosed, wReadItems>>
       ELSE
          /\ wReadOpen' = [wReadOpen EXCEPT ![w] = openHas]
          /\ wReadClosed' = [wReadClosed EXCEPT ![w] = closed]
          /\ wReadItems' = [wReadItems EXCEPT ![w] = items]
          /\ pc' = [pc EXCEPT ![w] = "unpark_deliver"]
          /\ UNCHANGED <<wOpenInode, wLockInode, wHeld, wInCrit>>
    /\ UNCHANGED <<diskLockVars, diskManifestVars, diskParkVars, op, wCreateTries, wClaimTries,
                   wClaimSess, wClaimReturn, wLinkAcc, wClaimedOwner, wAfterOwner,
                   wSnapDeltas, wSrcDeltas, wBufFiles, wBufAcc, wBufOld, wSrcFiles, wSrcAcc,
                   wPruneTargets, wPruneNoDeltas, wTakeQueue, ghostVars>>

UnparkRead == \E w \in Workers : UnparkReadW(w)

UnparkDeliverOkW(w) ==
    /\ pc[w] = "unpark_deliver"
    /\ deliveredItems' = deliveredItems \cup wReadItems[w]
    /\ parkedOpen' = IF wReadOpen[w] \/ Break = "unparkRemovesAllCurrent" THEN {} ELSE parkedOpen
    /\ parkedClosed' = [p \in Workers |->
            IF p \in wReadClosed[w] \/ Break = "unparkRemovesAllCurrent" THEN {} ELSE parkedClosed[p]]
    /\ pc' = [pc EXCEPT ![w] = "done_ok"]
    /\ UnlockVars(w)
    /\ UNCHANGED <<diskLockVars, diskManifestVars, op, wCreateTries, wClaimTries,
                   wClaimSess, wClaimReturn, wLinkAcc, wClaimedOwner, wAfterOwner,
                   workerDataVars, freshTouchedOk, consumedFiles, mergedInto, parkedOk,
                   badOwnerOverwrite, badCrossAccountMerge, badParkRetireEnoent, badRetireClobber>>

UnparkDeliverFailW(w) ==
    /\ pc[w] = "unpark_deliver"
    /\ AllowDeliverFail
    /\ IF Break = "unparkRemovesOnFail" THEN
          /\ parkedOpen' = IF wReadOpen[w] THEN {} ELSE parkedOpen
          /\ parkedClosed' = [p \in Workers |-> IF p \in wReadClosed[w] THEN {} ELSE parkedClosed[p]]
       ELSE
          UNCHANGED <<parkedOpen, parkedClosed>>
    /\ pc' = [pc EXCEPT ![w] = "done_err"]
    /\ UnlockVars(w)
    /\ UNCHANGED <<diskLockVars, diskManifestVars, op, wCreateTries, wClaimTries,
                   wClaimSess, wClaimReturn, wLinkAcc, wClaimedOwner, wAfterOwner,
                   workerDataVars, ghostVars>>

UnparkDeliverOk == \E w \in Workers : UnparkDeliverOkW(w)
UnparkDeliverFail == \E w \in Workers : UnparkDeliverFailW(w)

TakeRenameAndGlobW(w) ==
    /\ pc[w] = "take_rename"
    /\ LET newClosed == IF parkedOpen # {}
                        THEN [parkedClosed EXCEPT ![w] = @ \cup parkedOpen]
                        ELSE parkedClosed
           queue == {p \in Workers : newClosed[p] # {}}
       IN
       /\ parkedOpen' = {}
       /\ parkedClosed' = newClosed
       /\ wTakeQueue' = [wTakeQueue EXCEPT ![w] = queue]
       /\ IF queue = {} THEN
             /\ pc' = [pc EXCEPT ![w] = "done_ok"]
             /\ UnlockVars(w)
          ELSE
             /\ pc' = [pc EXCEPT ![w] = "take_step"]
             /\ UNCHANGED <<wOpenInode, wLockInode, wHeld, wInCrit>>
    /\ UNCHANGED <<diskLockVars, diskManifestVars, op, wCreateTries, wClaimTries,
                   wClaimSess, wClaimReturn, wLinkAcc, wClaimedOwner, wAfterOwner,
                   wSnapDeltas, wSrcDeltas, wBufFiles, wBufAcc, wBufOld, wSrcFiles, wSrcAcc,
                   wPruneTargets, wPruneNoDeltas, wReadOpen, wReadClosed, wReadItems, ghostVars>>

TakeRenameAndGlob == \E w \in Workers : TakeRenameAndGlobW(w)

TakeStepOkW(w, p) ==
    /\ pc[w] = "take_step"
    /\ p \in wTakeQueue[w]
    /\ deliveredItems' = deliveredItems \cup parkedClosed[p]
    /\ parkedClosed' = [parkedClosed EXCEPT ![p] = {}]
    /\ LET rem == wTakeQueue[w] \ {p} IN
       /\ wTakeQueue' = [wTakeQueue EXCEPT ![w] = rem]
       /\ IF rem = {} THEN
             /\ pc' = [pc EXCEPT ![w] = "done_ok"]
             /\ UnlockVars(w)
          ELSE
             /\ pc' = [pc EXCEPT ![w] = "take_step"]
             /\ UNCHANGED <<wOpenInode, wLockInode, wHeld, wInCrit>>
    /\ UNCHANGED <<diskLockVars, diskManifestVars, parkedOpen, op, wCreateTries, wClaimTries,
                   wClaimSess, wClaimReturn, wLinkAcc, wClaimedOwner, wAfterOwner,
                   wSnapDeltas, wSrcDeltas, wBufFiles, wBufAcc, wBufOld, wSrcFiles, wSrcAcc,
                   wPruneTargets, wPruneNoDeltas, wReadOpen, wReadClosed, wReadItems,
                   freshTouchedOk, consumedFiles, mergedInto, parkedOk,
                   badOwnerOverwrite, badCrossAccountMerge, badParkRetireEnoent, badRetireClobber>>

TakeStepFailW(w, p) ==
    /\ pc[w] = "take_step"
    /\ AllowDeliverFail
    /\ p \in wTakeQueue[w]
    /\ IF Break = "takeRemovesOnFail" THEN
          parkedClosed' = [parkedClosed EXCEPT ![p] = {}]
       ELSE
          UNCHANGED parkedClosed
    /\ pc' = [pc EXCEPT ![w] = "done_err"]
    /\ UnlockVars(w)
    /\ UNCHANGED <<diskLockVars, diskManifestVars, parkedOpen, op, wCreateTries, wClaimTries,
                   wClaimSess, wClaimReturn, wLinkAcc, wClaimedOwner, wAfterOwner,
                   workerDataVars, ghostVars>>

TakeStepOk == \E w \in Workers, p \in Workers : TakeStepOkW(w, p)
TakeStepFail == \E w \in Workers, p \in Workers : TakeStepFailW(w, p)

-----------------------------------------------------------------------------
(* 9. Stuttering terminal step *)

Terminated ==
    /\ AllDone
    /\ UNCHANGED vars

-----------------------------------------------------------------------------
Next ==
    \/ StartOp
    \/ CreateMkdir
    \/ FlockOpen
    \/ FlockAcquire
    \/ FlockTimeout
    \/ CreateCheckMissing
    \/ ClaimReadOwner
    \/ ClaimLoad
    \/ ClaimLink
    \/ ClaimLinkOExclCreate
    \/ ClaimLinkOExclWrite
    \/ TouchCheckOwner
    \/ TouchUnlockedManifest
    \/ TouchUnlockedWriteDelta
    \/ TouchAfterOwnerDone
    \/ TouchLockedLoad
    \/ TouchLockedWrite
    \/ ConsumeLoad
    \/ ConsumeWrite
    \/ MergeLoadSrc
    \/ MergeLoadDst
    \/ MergeAfterClaim
    \/ MergeWriteInto
    \/ MergeRemoveFrom
    \/ PruneSnapshot
    \/ PruneDeleteManifest
    \/ PruneDeleteOwner
    \/ PruneOwners
    \/ RetireCheckEmpty
    \/ RetireUnlinkLock
    \/ RetireUnlock
    \/ RetireRemoveDir
    \/ ParkWrite
    \/ UnparkRead
    \/ UnparkDeliverOk
    \/ UnparkDeliverFail
    \/ TakeRenameAndGlob
    \/ TakeStepOk
    \/ TakeStepFail
    \/ Terminated

Spec == Init /\ [][Next]_vars

WorkerProgress(w) ==
    \/ \E chosen \in WorkerOps(w) : StartOpW(w, chosen)
    \/ CreateMkdirW(w)
    \/ FlockOpenW(w)
    \/ FlockAcquireW(w)
    \/ FlockTimeoutW(w)
    \/ CreateCheckMissingW(w)
    \/ ClaimReadOwnerW(w)
    \/ ClaimLoadW(w)
    \/ ClaimLinkW(w)
    \/ ClaimLinkOExclCreateW(w)
    \/ ClaimLinkOExclWriteW(w)
    \/ TouchCheckOwnerW(w)
    \/ TouchUnlockedManifestW(w)
    \/ TouchUnlockedWriteDeltaW(w)
    \/ TouchAfterOwnerDoneW(w)
    \/ TouchLockedLoadW(w)
    \/ TouchLockedWriteW(w)
    \/ ConsumeLoadW(w)
    \/ ConsumeWriteW(w)
    \/ MergeLoadSrcW(w)
    \/ MergeLoadDstW(w)
    \/ MergeAfterClaimW(w)
    \/ MergeWriteIntoW(w)
    \/ MergeRemoveFromW(w)
    \/ PruneSnapshotW(w)
    \/ PruneDeleteManifestW(w)
    \/ PruneDeleteOwnerW(w)
    \/ PruneOwnersW(w)
    \/ RetireCheckEmptyW(w)
    \/ RetireUnlinkLockW(w)
    \/ RetireUnlockW(w)
    \/ RetireRemoveDirW(w)
    \/ ParkWriteW(w)
    \/ UnparkReadW(w)
    \/ UnparkDeliverOkW(w)
    \/ UnparkDeliverFailW(w)
    \/ TakeRenameAndGlobW(w)
    \/ \E p \in Workers : TakeStepOkW(w, p)
    \/ \E p \in Workers : TakeStepFailW(w, p)

LiveSpec == Spec /\ \A w \in Workers : WF_vars(WorkerProgress(w))

-----------------------------------------------------------------------------
(* Invariants & Liveness Properties *)

TypeOK ==
    /\ dirExists \in BOOLEAN
    /\ lockInode \in 0..MaxInode
    /\ lockOld \in BOOLEAN
    /\ nextInode \in 1..(MaxInode + 1)
    /\ ownerFile \in [Sessions -> OwnerStates]
    /\ ownerOld \in [Sessions -> BOOLEAN]
    /\ manifestExists \in [Sessions -> BOOLEAN]
    /\ manifestAccount \in [Sessions -> ManifestAccounts]
    /\ manifestFiles \in [Sessions -> SUBSET Files]
    /\ manifestOld \in [Sessions -> BOOLEAN]
    /\ deltaExists \in [Workers -> BOOLEAN]
    /\ deltaSess \in [Workers -> Sessions]
    /\ deltaAccount \in [Workers -> ManifestAccounts]
    /\ deltaFiles \in [Workers -> SUBSET Files]
    /\ deltaOld \in [Workers -> BOOLEAN]
    /\ parkedOpen \in SUBSET Files
    /\ parkedClosed \in [Workers -> SUBSET Files]
    /\ pc \in [Workers -> AllPCs]
    /\ op \in [Workers -> AllOps \cup {"none"}]
    /\ wOpenInode \in [Workers -> 0..MaxInode]
    /\ wLockInode \in [Workers -> 0..MaxInode]
    /\ wHeld \in [Workers -> BOOLEAN]
    /\ wInCrit \in [Workers -> BOOLEAN]
    /\ wCreateTries \in [Workers -> 0..MaxCreateRetries]
    /\ wClaimTries \in [Workers -> 0..MaxClaimRetries]
    /\ freshTouchedOk \in [Sessions -> SUBSET Files]
    /\ consumedFiles \in [Sessions -> SUBSET Files]
    /\ mergedInto \in [Sessions -> Sessions \cup {"none"}]
    /\ parkedOk \in SUBSET Files
    /\ deliveredItems \in SUBSET Files
    /\ badOwnerOverwrite \in BOOLEAN
    /\ badCrossAccountMerge \in BOOLEAN
    /\ badParkRetireEnoent \in BOOLEAN
    /\ badRetireClobber \in BOOLEAN

StrictAccountIsolation ==
    /\ ~badOwnerOverwrite
    /\ ~badCrossAccountMerge
    /\ \A k \in Sessions :
        /\ (manifestExists[k] /\ ownerFile[k] \in Accounts /\ manifestAccount[k] \in Accounts
            => manifestAccount[k] = ownerFile[k])
        /\ (manifestExists[k] /\ manifestAccount[k] \in Accounts
            => \A f \in manifestFiles[k] : FileOwner(f) = manifestAccount[k])
        /\ (~OwnerUnreadable(k) =>
            LET effAcc == EffectiveAccount(k)
                effFiles == EffectiveFiles(k)
            IN /\ (effAcc \in Accounts => \A f \in effFiles : FileOwner(f) = effAcc)
               /\ ~(\E f1, f2 \in effFiles : FileOwner(f1) # FileOwner(f2)))

TransientEmptyOwner(k) ==
    ownerFile[k] = "empty" /\ \E u \in Workers : pc[u] = "claim_oexcl_write" /\ wClaimSess[u] = k

FileOnDiskDuringOExcl(k, f) ==
    TransientEmptyOwner(k)
    /\ ( (manifestExists[k] /\ f \in manifestFiles[k])
         \/ (\E d \in DeltasFor(k) : f \in deltaFiles[d] /\ deltaAccount[d] = FileOwner(f)) )

NoLostTouchedFile ==
    \A k \in Sessions :
        \A f \in freshTouchedOk[k] :
            f \in consumedFiles[k]
            \/ (~OwnerUnreadable(k) /\ f \in EffectiveFiles(k))
            \/ FileOnDiskDuringOExcl(k, f)
            \/ (mergedInto[k] # "none" /\
                (f \in consumedFiles[mergedInto[k]]
                 \/ (~OwnerUnreadable(mergedInto[k]) /\ f \in EffectiveFiles(mergedInto[k]))
                 \/ FileOnDiskDuringOExcl(mergedInto[k], f)))

LockMutualExclusion ==
    /\ Cardinality({w \in Workers : wInCrit[w]}) <= 1
    /\ \A w1, w2 \in Workers :
        (w1 # w2 /\ wLockInode[w1] > 0) => wLockInode[w1] # wLockInode[w2]
    /\ \A w \in Workers :
        pc[w] \in TerminalPCs => wLockInode[w] = 0 /\ ~wInCrit[w]

NoRetireClobberingLiveWrite ==
    /\ LockMutualExclusion
    /\ ~badRetireClobber
    /\ ~badParkRetireEnoent
    /\ (~dirExists =>
        /\ \A w \in Workers : ~wInCrit[w]
        /\ \A k \in Sessions : \A f \in freshTouchedOk[k] :
            f \in consumedFiles[k] \/ (mergedInto[k] # "none" /\ f \in consumedFiles[mergedInto[k]])
        /\ (parkedOk \ deliveredItems) = {})

NoLostParkedData ==
    \A item \in parkedOk :
        item \in deliveredItems
        \/ item \in parkedOpen
        \/ (\E p \in Workers : item \in parkedClosed[p])

OperationsTerminate == <>AllDone

=============================================================================
