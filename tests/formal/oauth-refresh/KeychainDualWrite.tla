------------------------- MODULE KeychainDualWrite -------------------------
(***************************************************************************)
(* Dual-write consistency between user-credentials.json, OS keychain       *)
(* (internal/account/secret), auth.Locked + tx.after hooks,                *)
(* StaleKeychainItem sweeping, Relocate, and stampGenerations monotonicity *)
(* across concurrent processes, disk/keychain failures, timeouts (MayLand),*)
(* and crashes.                                                            *)
(*                                                                         *)
(* Sync commit: 8ee9054a + fix/auth-keychain-delete-under-lock, where     *)
(* every keychain delete runs under auth.Locked (F3a/F3b/F3c fixed).      *)
(*                                                                         *)
(* Code map:                                                               *)
(*   HydrateResult         internal/account/auth/keychain.go:26-46         *)
(*                         internal/account/auth/tx.go:44-50               *)
(*                         internal/account/auth/store.go:128-141          *)
(*   SaveBegin             internal/account/auth/store.go:183-223          *)
(*                         internal/account/auth/keychain.go:48-61         *)
(*   SaveCommitFile        internal/account/auth/tx.go:86-101              *)
(*                         internal/account/auth/store.go:84-118           *)
(*   SaveFailFile          internal/account/auth/store.go:224-228          *)
(*                         internal/account/auth/keychain.go:96-103        *)
(*   SaveCrash             crash between secret.Set and atomic file rename *)
(*   UpdateBegin           internal/account/auth/tx.go:54-68               *)
(*                         internal/account/auth/keychain.go:48-61         *)
(*   UpdateCommitFile      internal/account/auth/tx.go:86-101              *)
(*   UpdateFailFile        internal/account/auth/tx.go:65-67               *)
(*                         internal/account/auth/keychain.go:96-103        *)
(*   UpdateCrash           crash between secret.Set and atomic file rename *)
(*   AfterSaveRun          internal/account/auth/tx.go:37-40               *)
(*                         internal/account/auth/keychain.go:63-75,96-103  *)
(*   DeleteFileStep        internal/account/auth/store.go:236-248          *)
(*                         internal/account/auth/keychain.go:86-94         *)
(*   DeleteForgetStep      Break "unlockedForget" only (pre-fix F3a)       *)
(*   DeleteOrSignOutIf     internal/account/auth/store.go:250-283          *)
(*   RelocateBegin         internal/account/auth/keychain.go:105-141       *)
(*   RelocateCommitFile    internal/account/auth/keychain.go:124-141       *)
(*   RelocateFailFile      internal/account/auth/keychain.go:142-145       *)
(*   RelocateRollbackStep  Break "unlockedRelocRollback" only (pre-fix F3c)*)
(*   RelocateSweepStep     internal/account/auth/keychain.go:116,63-75     *)
(*   LateKeychainLand      internal/account/secret/secret.go:29-32,137-159 *)
(*   ToggleInsecureMode    config.UpdateFile InsecureStorage toggle        *)
(***************************************************************************)
EXTENDS Integers, FiniteSets, TLC

CONSTANTS
    Workers,           \* concurrent processes (e.g. {p1, p2})
    MaxOps,            \* total mutating operations cap to keep state space tight
    AllowSave,         \* TRUE: SaveCredential enabled
    AllowUpdate,       \* TRUE: UpdateCredential (rotation ver 1->2) enabled
    AllowDelete,       \* TRUE: DeleteCredential enabled
    AllowDeleteIf,     \* TRUE: DeleteIf / SignOutIf enabled
    AllowRelocate,     \* TRUE: Relocate + mode toggle enabled
    AllowDiskFail,     \* TRUE: saveCredentialFile may fail
    AllowKCFail,       \* TRUE: keychain refusal / locked error may occur
    AllowKCTimeout,    \* TRUE: keychain Set may time out (MayLand) and land late
    AllowCrash,        \* TRUE: process may crash between secret.Set and file rename
    InitMode,          \* "empty" | "kc_s1" | "file_s1"
    Break              \* "none" = real Go code; see ASSUME for vacuity breaks

NoOwner == "none"
NoSess == "none"
Sessions == {"s1", "s2", "s3"}
Accounts == {"A", "B"}

\* s1 and s3 belong to account A (tests same-account new session: Generation stays flat);
\* s2 belongs to account B (tests account change: Generation strictly increments).
AccOf(s) ==
    IF s \in {"s1", "s3"} THEN "A"
    ELSE IF s = "s2" THEN "B"
    ELSE "none"

ASSUME MaxOps \in 1..5
ASSUME AllowSave \in BOOLEAN
ASSUME AllowUpdate \in BOOLEAN
ASSUME AllowDelete \in BOOLEAN
ASSUME AllowDeleteIf \in BOOLEAN
ASSUME AllowRelocate \in BOOLEAN
ASSUME AllowDiskFail \in BOOLEAN
ASSUME AllowKCFail \in BOOLEAN
ASSUME AllowKCTimeout \in BOOLEAN
ASSUME AllowCrash \in BOOLEAN
ASSUME InitMode \in {"empty", "kc_s1", "file_s1"}
ASSUME Break \in {
    "none",
    "noSessionIdCheck",
    "noTombstoneGen",
    "noGenIncrement",
    "noDeleteIfCheck",
    "noUnreadReplaceGuard",
    "unlockedForget",
    "unlockedAfterSave",
    "unlockedRelocRollback"
}

VARIABLES
    opsLeft,            \* remaining operation budget
    insecureStorage,    \* config.InsecureStorage(dir)
    modeToggled,        \* ToggleInsecureMode happened at most once
    filePresent,        \* file[profile] != nil && file[profile].SessionID != ""
    fileSession,        \* Sessions \cup {NoSess}
    fileAccount,        \* Accounts \cup {"none"} (matches c.lane())
    fileInFile,         \* c.AccessToken != "" (tokens stored in file vs keychain)
    fileTokSess,        \* session of tokens stored in file (NoSess if ~fileInFile)
    fileTokVer,         \* 0..2 token version stored in file
    fileStaleKC,        \* c.StaleKeychainItem
    fileGen,            \* c.Generation
    kcPresent,          \* OS keychain has an item for user-credential/default
    kcSession,          \* tokenPair.SessionID stored in keychain
    kcVer,              \* 0..2 token version stored in keychain
    kcLatePending,      \* a timed-out secret.Set (MayLand) is still in flight
    kcLateSess,         \* session of in-flight timed-out secret.Set
    kcLateVer,          \* version of in-flight timed-out secret.Set
    fileLock,           \* auth.Locked holder (Workers \cup {NoOwner})
    wPC,                \* [Workers -> PCs]
    wPendSess,          \* staged new session before saveCredentialFile
    wPendVer,           \* staged token version
    wPendInFile,        \* staged kept.AccessToken != ""
    wPendStaleKC,       \* staged kept.StaleKeychainItem
    wUnindexed,         \* saveReplacing / tx.Update unindexed flag
    wOverwrittenSess,   \* saveReplacing overwritten session to restore on disk error
    wOverwrittenVer,    \* saveReplacing overwritten ver
    wSaveErr,           \* error result passed to afterSave
    wGonePresent,       \* DeleteCredential snapshot: gone != nil
    wGoneNeedsForget,   \* DeleteCredential snapshot: ~goneInFile \/ goneStaleKC
    wRelocMoved,        \* relocate moved flag
    wOpKind,            \* "none" | "save" | "update" | "reloc_to_kc" | "reloc_to_file"
    badGenMonotonic,    \* ghost: Generation decreased or failed to increment on lane change
    badUnlockedDelete,  \* ghost: unlocked secret.Delete wiped a live committed keychain session
    badCrossSessDelete, \* ghost: DeleteIf / SignOutIf deleted another session/token
    badUnreadReplace    \* ghost: SaveCredential overwrote unread keychain session while !inFile

vars == <<
    opsLeft, insecureStorage, modeToggled,
    filePresent, fileSession, fileAccount, fileInFile, fileTokSess, fileTokVer,
    fileStaleKC, fileGen,
    kcPresent, kcSession, kcVer, kcLatePending, kcLateSess, kcLateVer,
    fileLock, wPC, wPendSess, wPendVer, wPendInFile, wPendStaleKC,
    wUnindexed, wOverwrittenSess, wOverwrittenVer, wSaveErr,
    wGonePresent, wGoneNeedsForget, wRelocMoved, wOpKind,
    badGenMonotonic, badUnlockedDelete, badCrossSessDelete, badUnreadReplace
>>

PCs == {
    "idle",
    "save_write_file",
    "update_write_file",
    "after_save",
    "delete_forget",
    "reloc_write_file",
    "reloc_rollback",
    "reloc_sweep",
    "crashed"
}

Perms == Permutations(Workers)

\* Pure model of LoadCredential / hydrate (keychain.go:26-46) & Tx.Load (tx.go:44-50).
HydrateStatus ==
    IF ~filePresent THEN "not_logged_in"
    ELSE IF fileInFile THEN "ok_file"
    ELSE IF ~kcPresent THEN "err_tokens_gone"
    ELSE IF Break # "noSessionIdCheck" /\ kcSession # NoSess /\ kcSession # fileSession
         THEN "err_tokens_gone"
    ELSE "ok_kc"

HydratedSession ==
    IF HydrateStatus = "ok_file" THEN fileTokSess
    ELSE IF HydrateStatus = "ok_kc" THEN kcSession
    ELSE NoSess

AllCrashed ==
    \A w \in Workers : wPC[w] = "crashed"

AllIdleOrCrashed ==
    \A w \in Workers : wPC[w] \in {"idle", "crashed"}

AllDone ==
    /\ ~kcLatePending
    /\ \/ (opsLeft = 0 /\ AllIdleOrCrashed)
       \/ AllCrashed

TypeOK ==
    /\ opsLeft \in 0..MaxOps
    /\ insecureStorage \in BOOLEAN
    /\ modeToggled \in BOOLEAN
    /\ filePresent \in BOOLEAN
    /\ fileSession \in Sessions \cup {NoSess}
    /\ fileAccount \in Accounts \cup {"none"}
    /\ fileInFile \in BOOLEAN
    /\ fileTokSess \in Sessions \cup {NoSess}
    /\ fileTokVer \in 0..2
    /\ fileStaleKC \in BOOLEAN
    /\ fileGen \in 0..(MaxOps + 2)
    /\ kcPresent \in BOOLEAN
    /\ kcSession \in Sessions \cup {NoSess}
    /\ kcVer \in 0..2
    /\ kcLatePending \in BOOLEAN
    /\ kcLateSess \in Sessions \cup {NoSess}
    /\ kcLateVer \in 0..2
    /\ fileLock \in Workers \cup {NoOwner}
    /\ wPC \in [Workers -> PCs]
    /\ wPendSess \in [Workers -> Sessions \cup {NoSess}]
    /\ wPendVer \in [Workers -> 0..2]
    /\ wPendInFile \in [Workers -> BOOLEAN]
    /\ wPendStaleKC \in [Workers -> BOOLEAN]
    /\ wUnindexed \in [Workers -> BOOLEAN]
    /\ wOverwrittenSess \in [Workers -> Sessions \cup {NoSess}]
    /\ wOverwrittenVer \in [Workers -> 0..2]
    /\ wSaveErr \in [Workers -> BOOLEAN]
    /\ wGonePresent \in [Workers -> BOOLEAN]
    /\ wGoneNeedsForget \in [Workers -> BOOLEAN]
    /\ wRelocMoved \in [Workers -> BOOLEAN]
    /\ wOpKind \in [Workers -> {"none", "save", "update", "reloc_to_kc", "reloc_to_file"}]
    /\ badGenMonotonic \in BOOLEAN
    /\ badUnlockedDelete \in BOOLEAN
    /\ badCrossSessDelete \in BOOLEAN
    /\ badUnreadReplace \in BOOLEAN

-----------------------------------------------------------------------------
(* Safety invariants *)

\* 4a. Fail-closed / no token leak: hydrate NEVER returns tokens belonging to a
\*     different session or account than user-credentials.json indexes.
FailClosedOnKeychainMismatch ==
    HydrateStatus \in {"ok_file", "ok_kc"} =>
        /\ HydratedSession = fileSession
        /\ AccOf(HydratedSession) = fileAccount

\* 4b. Cleanup secret.Delete (DeleteCredential/failed save/failed relocate) never deletes
\*     a live committed keychain-backed session's tokens (fixed F3a/F3b/F3c; the
\*     unlocked* breaks put each delete back outside auth.Locked).
NoCrossSessionKeychainDelete == ~badUnlockedDelete

\* 4c. SaveCredential (!inFile) never replaces an existing keychain-backed session
\*     with a different SessionID when hydrate fails with keychain unavailable (store.go:208-210).
UnreadKeychainBlocksReplace == ~badUnreadReplace

\* 5. stampGenerations strictly increments Generation by 1 on every account/lane change,
\*    leaves it unchanged on same-account writes, and never drops it across sign-out.
MonotonicGenerationOnAccountChange == ~badGenMonotonic

\* 1 (store layer). DeleteIf / SignOutIf never deletes a mismatched session/token.
NoCrossSessionDelete == ~badCrossSessDelete

\* Lock safety: workers in file-write stages always hold fileLock.
LockConsistency ==
    \A w \in Workers :
        wPC[w] \in {"save_write_file", "update_write_file", "reloc_write_file"} => fileLock = w

-----------------------------------------------------------------------------
(* Helper: stampGenerations (store.go:84-118) *)

CommitFileWithGen(newPresent, newSess, newInFile, newTokSess, newTokVer, newStaleKC) ==
    LET beforeAcc == IF filePresent THEN fileAccount ELSE "none"
        nextAcc   == IF newPresent THEN AccOf(newSess) ELSE "none"
        changed   == nextAcc # beforeAcc
        wantGen   == IF changed THEN fileGen + 1 ELSE fileGen
        computedGen ==
            IF Break = "noTombstoneGen" /\ ~newPresent THEN 0
            ELSE IF Break = "noGenIncrement" THEN fileGen
            ELSE wantGen
    IN
    /\ filePresent' = newPresent
    /\ fileSession' = IF newPresent THEN newSess ELSE NoSess
    /\ fileAccount' = nextAcc
    /\ fileInFile' = IF newPresent THEN newInFile ELSE FALSE
    /\ fileTokSess' = IF newPresent /\ newInFile THEN newTokSess ELSE NoSess
    /\ fileTokVer' = IF newPresent /\ newInFile THEN newTokVer ELSE 0
    /\ fileStaleKC' = IF newPresent THEN newStaleKC ELSE FALSE
    /\ fileGen' = computedGen
    /\ badGenMonotonic' = (badGenMonotonic \/ computedGen < fileGen \/ (changed /\ computedGen # fileGen + 1) \/ (~changed /\ computedGen # fileGen))

-----------------------------------------------------------------------------
(* Initial state *)

Init ==
    /\ opsLeft = MaxOps
    /\ insecureStorage = (InitMode = "file_s1")
    /\ modeToggled = FALSE
    /\ filePresent = (InitMode # "empty")
    /\ fileSession = IF InitMode = "empty" THEN NoSess ELSE "s1"
    /\ fileAccount = IF InitMode = "empty" THEN "none" ELSE "A"
    /\ fileInFile = (InitMode = "file_s1")
    /\ fileTokSess = IF InitMode = "file_s1" THEN "s1" ELSE NoSess
    /\ fileTokVer = IF InitMode = "file_s1" THEN 1 ELSE 0
    /\ fileStaleKC = FALSE
    /\ fileGen = IF InitMode = "empty" THEN 0 ELSE 1
    /\ kcPresent = (InitMode = "kc_s1")
    /\ kcSession = IF InitMode = "kc_s1" THEN "s1" ELSE NoSess
    /\ kcVer = IF InitMode = "kc_s1" THEN 1 ELSE 0
    /\ kcLatePending = FALSE
    /\ kcLateSess = NoSess
    /\ kcLateVer = 0
    /\ fileLock = NoOwner
    /\ wPC = [w \in Workers |-> "idle"]
    /\ wPendSess = [w \in Workers |-> NoSess]
    /\ wPendVer = [w \in Workers |-> 0]
    /\ wPendInFile = [w \in Workers |-> FALSE]
    /\ wPendStaleKC = [w \in Workers |-> FALSE]
    /\ wUnindexed = [w \in Workers |-> FALSE]
    /\ wOverwrittenSess = [w \in Workers |-> NoSess]
    /\ wOverwrittenVer = [w \in Workers |-> 0]
    /\ wSaveErr = [w \in Workers |-> FALSE]
    /\ wGonePresent = [w \in Workers |-> FALSE]
    /\ wGoneNeedsForget = [w \in Workers |-> FALSE]
    /\ wRelocMoved = [w \in Workers |-> FALSE]
    /\ wOpKind = [w \in Workers |-> "none"]
    /\ badGenMonotonic = FALSE
    /\ badUnlockedDelete = FALSE
    /\ badCrossSessDelete = FALSE
    /\ badUnreadReplace = FALSE

-----------------------------------------------------------------------------
(* Actions *)

\* SaveCredential step 1: acquire auth.Locked, hydrate old, call keep (store.go:183-219, keychain.go:48-61).
SaveBegin(w, sess) ==
    LET inFile == insecureStorage
        oldPresent == filePresent
        baseStale == oldPresent /\ (~fileInFile \/ fileStaleKC)
        hydOk == oldPresent /\ (fileInFile \/ (kcPresent /\ (kcSession = fileSession \/ Break = "noSessionIdCheck")))
        overSess == IF oldPresent /\ ~fileInFile /\ hydOk THEN kcSession ELSE NoSess
        overVer  == IF oldPresent /\ ~fileInFile /\ hydOk THEN kcVer ELSE 0
    IN
    /\ AllowSave
    /\ opsLeft > 0
    /\ wPC[w] = "idle"
    /\ fileLock = NoOwner
    /\ opsLeft' = opsLeft - 1
    /\ \/ \* Path A: keychain unavailable when hydrating a different existing keychain session -> abort (store.go:208-210)
          /\ AllowKCFail
          /\ oldPresent /\ ~fileInFile
          /\ ~inFile /\ fileSession # sess
          /\ IF Break = "noUnreadReplaceGuard"
             THEN \* Break: proceeds to overwrite unread session in file fallback
                  /\ fileLock' = w
                  /\ wPC' = [wPC EXCEPT ![w] = "save_write_file"]
                  /\ wPendSess' = [wPendSess EXCEPT ![w] = sess]
                  /\ wPendVer' = [wPendVer EXCEPT ![w] = 1]
                  /\ wPendInFile' = [wPendInFile EXCEPT ![w] = TRUE]
                  /\ wPendStaleKC' = [wPendStaleKC EXCEPT ![w] = TRUE]
                  /\ wUnindexed' = [wUnindexed EXCEPT ![w] = FALSE]
                  /\ wOverwrittenSess' = [wOverwrittenSess EXCEPT ![w] = NoSess]
                  /\ wOverwrittenVer' = [wOverwrittenVer EXCEPT ![w] = 0]
                  /\ wOpKind' = [wOpKind EXCEPT ![w] = "save"]
                  /\ badUnreadReplace' = TRUE
                  /\ UNCHANGED <<kcPresent, kcSession, kcVer, kcLatePending, kcLateSess, kcLateVer>>
             ELSE \* Real code: refuses to replace unread sign-in, returns error cleanly
                  /\ UNCHANGED <<fileLock, wPC, wPendSess, wPendVer, wPendInFile, wPendStaleKC,
                                 wUnindexed, wOverwrittenSess, wOverwrittenVer, wOpKind,
                                 kcPresent, kcSession, kcVer, kcLatePending, kcLateSess, kcLateVer,
                                 badUnreadReplace>>
       \/ \* Path B: proceed into keep()
          /\ fileLock' = w
          /\ wPC' = [wPC EXCEPT ![w] = "save_write_file"]
          /\ wPendSess' = [wPendSess EXCEPT ![w] = sess]
          /\ wPendVer' = [wPendVer EXCEPT ![w] = 1]
          /\ wOverwrittenSess' = [wOverwrittenSess EXCEPT ![w] = overSess]
          /\ wOverwrittenVer' = [wOverwrittenVer EXCEPT ![w] = overVer]
          /\ wOpKind' = [wOpKind EXCEPT ![w] = "save"]
          /\ UNCHANGED badUnreadReplace
          /\ \/ \* B1: inFile = TRUE -> keep in file
                /\ inFile
                /\ wPendInFile' = [wPendInFile EXCEPT ![w] = TRUE]
                /\ wPendStaleKC' = [wPendStaleKC EXCEPT ![w] = baseStale]
                /\ wUnindexed' = [wUnindexed EXCEPT ![w] = FALSE]
                /\ UNCHANGED <<kcPresent, kcSession, kcVer, kcLatePending, kcLateSess, kcLateVer>>
             \/ \* B2: !inFile, secret.Set succeeds -> keychain stores (sess, 1)
                /\ ~inFile
                /\ kcPresent' = TRUE
                /\ kcSession' = sess
                /\ kcVer' = 1
                /\ wPendInFile' = [wPendInFile EXCEPT ![w] = FALSE]
                /\ wPendStaleKC' = [wPendStaleKC EXCEPT ![w] = FALSE]
                /\ wUnindexed' = [wUnindexed EXCEPT ![w] = ~oldPresent]
                /\ UNCHANGED <<kcLatePending, kcLateSess, kcLateVer>>
             \/ \* B3: !inFile, secret.Set refused (!MayLand) -> fallback to file
                /\ ~inFile /\ AllowKCFail
                /\ wPendInFile' = [wPendInFile EXCEPT ![w] = TRUE]
                /\ wPendStaleKC' = [wPendStaleKC EXCEPT ![w] = baseStale]
                /\ wUnindexed' = [wUnindexed EXCEPT ![w] = FALSE]
                /\ UNCHANGED <<kcPresent, kcSession, kcVer, kcLatePending, kcLateSess, kcLateVer>>
             \/ \* B4: !inFile, secret.Set times out (MayLand) -> fallback to file + StaleKeychainItem=TRUE + async late write
                /\ ~inFile /\ AllowKCTimeout /\ ~kcLatePending
                /\ kcLatePending' = TRUE
                /\ kcLateSess' = sess
                /\ kcLateVer' = 1
                /\ wPendInFile' = [wPendInFile EXCEPT ![w] = TRUE]
                /\ wPendStaleKC' = [wPendStaleKC EXCEPT ![w] = TRUE]
                /\ wUnindexed' = [wUnindexed EXCEPT ![w] = FALSE]
                /\ UNCHANGED <<kcPresent, kcSession, kcVer>>
    /\ UNCHANGED <<insecureStorage, modeToggled,
                   filePresent, fileSession, fileAccount, fileInFile, fileTokSess, fileTokVer,
                   fileStaleKC, fileGen, wSaveErr, wGonePresent, wGoneNeedsForget, wRelocMoved,
                   badGenMonotonic, badUnlockedDelete, badCrossSessDelete>>

\* SaveCredential / UpdateCredential / Relocate step 2a: atomic file write commits + unlock.
CommitFileWrite(w) ==
    /\ wPC[w] \in {"save_write_file", "update_write_file", "reloc_write_file"}
    /\ fileLock = w
    /\ CommitFileWithGen(TRUE, wPendSess[w], wPendInFile[w], wPendSess[w], wPendVer[w], wPendStaleKC[w])
    /\ fileLock' = NoOwner
    /\ wSaveErr' = [wSaveErr EXCEPT ![w] = FALSE]
    /\ wPC' = [wPC EXCEPT ![w] = IF wPC[w] = "reloc_write_file" THEN "reloc_sweep" ELSE "after_save"]
    /\ UNCHANGED <<opsLeft, insecureStorage, modeToggled,
                   kcPresent, kcSession, kcVer, kcLatePending, kcLateSess, kcLateVer,
                   wPendSess, wPendVer, wPendInFile, wPendStaleKC,
                   wUnindexed, wOverwrittenSess, wOverwrittenVer,
                   wGonePresent, wGoneNeedsForget, wRelocMoved, wOpKind,
                   badUnlockedDelete, badCrossSessDelete, badUnreadReplace>>

\* SaveCredential / UpdateCredential / Relocate step 2b: saveCredentialFile fails!
FailFileWrite(w) ==
    /\ AllowDiskFail
    /\ wPC[w] \in {"save_write_file", "update_write_file", "reloc_write_file"}
    /\ fileLock = w
    /\ fileLock' = NoOwner
    /\ wSaveErr' = [wSaveErr EXCEPT ![w] = TRUE]
    /\ IF wPC[w] = "save_write_file"
       THEN \* store.go:224-228 restores overwritten or (tx.settle) takes back an unindexed item, both under auth.Locked
            /\ IF wOverwrittenSess[w] # NoSess
               THEN /\ kcPresent' = TRUE
                    /\ kcSession' = wOverwrittenSess[w]
                    /\ kcVer' = wOverwrittenVer[w]
               ELSE IF Break # "unlockedAfterSave" /\ wUnindexed[w]
               THEN /\ kcPresent' = FALSE
                    /\ kcSession' = NoSess
                    /\ kcVer' = 0
               ELSE UNCHANGED <<kcPresent, kcSession, kcVer>>
            /\ wPC' = [wPC EXCEPT ![w] = IF Break # "unlockedAfterSave" THEN "idle" ELSE "after_save"]
       ELSE IF wPC[w] = "update_write_file"
       THEN \* tx.Update does NOT restore overwritten; tx.settle takes back an unindexed item under auth.Locked
            /\ IF Break # "unlockedAfterSave" /\ wUnindexed[w]
               THEN /\ kcPresent' = FALSE
                    /\ kcSession' = NoSess
                    /\ kcVer' = 0
               ELSE UNCHANGED <<kcPresent, kcSession, kcVer>>
            /\ wPC' = [wPC EXCEPT ![w] = IF Break # "unlockedAfterSave" THEN "idle" ELSE "after_save"]
       ELSE \* reloc_write_file: keychain.go:142-144 takes back the moved item under auth.Locked
            /\ IF Break # "unlockedRelocRollback" /\ wRelocMoved[w]
               THEN /\ kcPresent' = FALSE
                    /\ kcSession' = NoSess
                    /\ kcVer' = 0
                    /\ wPC' = [wPC EXCEPT ![w] = "idle"]
               ELSE /\ UNCHANGED <<kcPresent, kcSession, kcVer>>
                    /\ wPC' = [wPC EXCEPT ![w] = IF wRelocMoved[w] THEN "reloc_rollback" ELSE "idle"]
    /\ UNCHANGED <<opsLeft, insecureStorage, modeToggled,
                   filePresent, fileSession, fileAccount, fileInFile, fileTokSess, fileTokVer,
                   fileStaleKC, fileGen, kcLatePending, kcLateSess, kcLateVer,
                   wPendSess, wPendVer, wPendInFile, wPendStaleKC,
                   wUnindexed, wOverwrittenSess, wOverwrittenVer,
                   wGonePresent, wGoneNeedsForget, wRelocMoved, wOpKind,
                   badGenMonotonic, badUnlockedDelete, badCrossSessDelete, badUnreadReplace>>

\* Process crash right after secret.Set and before saveCredentialFile atomic rename.
CrashBeforeFileWrite(w) ==
    /\ AllowCrash
    /\ wPC[w] \in {"save_write_file", "update_write_file", "reloc_write_file"}
    /\ fileLock = w
    /\ fileLock' = NoOwner
    /\ wPC' = [wPC EXCEPT ![w] = "crashed"]
    /\ UNCHANGED <<opsLeft, insecureStorage, modeToggled,
                   filePresent, fileSession, fileAccount, fileInFile, fileTokSess, fileTokVer,
                   fileStaleKC, fileGen,
                   kcPresent, kcSession, kcVer, kcLatePending, kcLateSess, kcLateVer,
                   wPendSess, wPendVer, wPendInFile, wPendStaleKC,
                   wUnindexed, wOverwrittenSess, wOverwrittenVer, wSaveErr,
                   wGonePresent, wGoneNeedsForget, wRelocMoved, wOpKind,
                   badGenMonotonic, badUnlockedDelete, badCrossSessDelete, badUnreadReplace>>

\* UpdateCredential step 1: rotate token ver 1->2 for current session (tx.go:54-68).
UpdateBegin(w) ==
    LET inFile == insecureStorage \/ (filePresent /\ fileInFile)
        baseStale == filePresent /\ (~fileInFile \/ fileStaleKC)
    IN
    /\ AllowUpdate
    /\ opsLeft > 0
    /\ wPC[w] = "idle"
    /\ fileLock = NoOwner
    /\ filePresent
    /\ opsLeft' = opsLeft - 1
    /\ fileLock' = w
    /\ wPC' = [wPC EXCEPT ![w] = "update_write_file"]
    /\ wPendSess' = [wPendSess EXCEPT ![w] = fileSession]
    /\ wPendVer' = [wPendVer EXCEPT ![w] = 2]
    /\ wOverwrittenSess' = [wOverwrittenSess EXCEPT ![w] = NoSess]
    /\ wOverwrittenVer' = [wOverwrittenVer EXCEPT ![w] = 0]
    /\ wOpKind' = [wOpKind EXCEPT ![w] = "update"]
    /\ \/ /\ inFile
          /\ wPendInFile' = [wPendInFile EXCEPT ![w] = TRUE]
          /\ wPendStaleKC' = [wPendStaleKC EXCEPT ![w] = baseStale]
          /\ wUnindexed' = [wUnindexed EXCEPT ![w] = FALSE]
          /\ UNCHANGED <<kcPresent, kcSession, kcVer, kcLatePending, kcLateSess, kcLateVer>>
       \/ /\ ~inFile
          /\ kcPresent' = TRUE
          /\ kcSession' = fileSession
          /\ kcVer' = 2
          /\ wPendInFile' = [wPendInFile EXCEPT ![w] = FALSE]
          /\ wPendStaleKC' = [wPendStaleKC EXCEPT ![w] = FALSE]
          /\ wUnindexed' = [wUnindexed EXCEPT ![w] = FALSE]
          /\ UNCHANGED <<kcLatePending, kcLateSess, kcLateVer>>
       \/ /\ ~inFile /\ AllowKCFail
          /\ wPendInFile' = [wPendInFile EXCEPT ![w] = TRUE]
          /\ wPendStaleKC' = [wPendStaleKC EXCEPT ![w] = baseStale]
          /\ wUnindexed' = [wUnindexed EXCEPT ![w] = FALSE]
          /\ UNCHANGED <<kcPresent, kcSession, kcVer, kcLatePending, kcLateSess, kcLateVer>>
       \/ /\ ~inFile /\ AllowKCTimeout /\ ~kcLatePending
          /\ kcLatePending' = TRUE
          /\ kcLateSess' = fileSession
          /\ kcLateVer' = 2
          /\ wPendInFile' = [wPendInFile EXCEPT ![w] = TRUE]
          /\ wPendStaleKC' = [wPendStaleKC EXCEPT ![w] = TRUE]
          /\ wUnindexed' = [wUnindexed EXCEPT ![w] = FALSE]
          /\ UNCHANGED <<kcPresent, kcSession, kcVer>>
    /\ UNCHANGED <<insecureStorage, modeToggled,
                   filePresent, fileSession, fileAccount, fileInFile, fileTokSess, fileTokVer,
                   fileStaleKC, fileGen, wSaveErr, wGonePresent, wGoneNeedsForget, wRelocMoved,
                   badGenMonotonic, badUnlockedDelete, badCrossSessDelete, badUnreadReplace>>

\* tx.after -> sweepStale queued by tx.settle (tx.go:38-40, keychain.go:96-103,63-75).
AfterSaveRun(w) ==
    /\ wPC[w] = "after_save"
    /\ IF ~wSaveErr[w]
       THEN \* sweepStale acquires fileLock (keychain.go:68) and deletes only if fileStaleKC /\ fileInFile
            /\ fileLock = NoOwner
            /\ IF filePresent /\ fileStaleKC /\ fileInFile
               THEN /\ kcPresent' = FALSE
                    /\ kcSession' = NoSess
                    /\ kcVer' = 0
                    /\ fileStaleKC' = FALSE
               ELSE UNCHANGED <<kcPresent, kcSession, kcVer, fileStaleKC>>
            /\ wPC' = [wPC EXCEPT ![w] = "idle"]
            /\ UNCHANGED badUnlockedDelete
       ELSE IF wUnindexed[w]
       THEN \* Break "unlockedAfterSave" (pre-fix F3b): secret.Delete runs OUTSIDE fileLock
            /\ badUnlockedDelete' = (badUnlockedDelete \/ (filePresent /\ ~fileInFile /\ kcPresent /\ kcSession = fileSession))
            /\ kcPresent' = FALSE
            /\ kcSession' = NoSess
            /\ kcVer' = 0
            /\ wPC' = [wPC EXCEPT ![w] = "idle"]
            /\ UNCHANGED fileStaleKC
       ELSE /\ wPC' = [wPC EXCEPT ![w] = "idle"]
            /\ UNCHANGED <<kcPresent, kcSession, kcVer, fileStaleKC, badUnlockedDelete>>
    /\ UNCHANGED <<opsLeft, insecureStorage, modeToggled,
                   filePresent, fileSession, fileAccount, fileInFile, fileTokSess, fileTokVer,
                   fileGen, kcLatePending, kcLateSess, kcLateVer, fileLock,
                   wPendSess, wPendVer, wPendInFile, wPendStaleKC,
                   wUnindexed, wOverwrittenSess, wOverwrittenVer, wSaveErr,
                   wGonePresent, wGoneNeedsForget, wRelocMoved, wOpKind,
                   badGenMonotonic, badCrossSessDelete, badUnreadReplace>>

\* DeleteCredential (store.go:236-248): deletes the entry, stamps generation and runs forget under auth.Locked.
DeleteFileStep(w) ==
    LET needsForget == filePresent /\ (~fileInFile \/ fileStaleKC)
    IN
    /\ AllowDelete
    /\ opsLeft > 0
    /\ wPC[w] = "idle"
    /\ fileLock = NoOwner
    /\ filePresent
    /\ opsLeft' = opsLeft - 1
    /\ CommitFileWithGen(FALSE, NoSess, FALSE, NoSess, 0, FALSE)
    /\ IF Break # "unlockedForget"
       THEN /\ IF needsForget
               THEN /\ kcPresent' = FALSE
                    /\ kcSession' = NoSess
                    /\ kcVer' = 0
               ELSE UNCHANGED <<kcPresent, kcSession, kcVer>>
            /\ wPC' = [wPC EXCEPT ![w] = "idle"]
            /\ UNCHANGED <<wGonePresent, wGoneNeedsForget>>
       ELSE \* Break "unlockedForget" (pre-fix F3a): lock released before forget()
            /\ wGonePresent' = [wGonePresent EXCEPT ![w] = filePresent]
            /\ wGoneNeedsForget' = [wGoneNeedsForget EXCEPT ![w] = needsForget]
            /\ wPC' = [wPC EXCEPT ![w] = "delete_forget"]
            /\ UNCHANGED <<kcPresent, kcSession, kcVer>>
    /\ UNCHANGED <<insecureStorage, modeToggled,
                   kcLatePending, kcLateSess, kcLateVer, fileLock,
                   wPendSess, wPendVer, wPendInFile, wPendStaleKC,
                   wUnindexed, wOverwrittenSess, wOverwrittenVer, wSaveErr,
                   wRelocMoved, wOpKind,
                   badUnlockedDelete, badCrossSessDelete, badUnreadReplace>>

\* Break "unlockedForget" step 2: forget() calls secret.Delete OUTSIDE fileLock.
DeleteForgetStep(w) ==
    /\ wPC[w] = "delete_forget"
    /\ IF wGonePresent[w] /\ wGoneNeedsForget[w]
       THEN \* pre-fix F3a: wipes a concurrent SaveCredential's newly saved keychain item
            /\ badUnlockedDelete' = (badUnlockedDelete \/ (filePresent /\ ~fileInFile /\ kcPresent /\ kcSession = fileSession))
            /\ kcPresent' = FALSE
            /\ kcSession' = NoSess
            /\ kcVer' = 0
       ELSE UNCHANGED <<kcPresent, kcSession, kcVer, badUnlockedDelete>>
    /\ wPC' = [wPC EXCEPT ![w] = "idle"]
    /\ UNCHANGED <<opsLeft, insecureStorage, modeToggled,
                   filePresent, fileSession, fileAccount, fileInFile, fileTokSess, fileTokVer,
                   fileStaleKC, fileGen, kcLatePending, kcLateSess, kcLateVer, fileLock,
                   wPendSess, wPendVer, wPendInFile, wPendStaleKC,
                   wUnindexed, wOverwrittenSess, wOverwrittenVer, wSaveErr,
                   wGonePresent, wGoneNeedsForget, wRelocMoved, wOpKind,
                   badGenMonotonic, badCrossSessDelete, badUnreadReplace>>

\* DeleteIf / SignOutIf for a specific target (sess, ver), atomic inside auth.Locked (store.go:250-283).
DeleteOrSignOutIf(w, targetSess, targetVer, doForget) ==
    LET loadedVer == IF HydrateStatus = "ok_file" THEN fileTokVer ELSE kcVer
        tokenMatches == HydrateStatus \in {"ok_file", "ok_kc"} /\ HydratedSession = targetSess /\ loadedVer = targetVer
        shouldDelete == IF Break = "noDeleteIfCheck" THEN filePresent ELSE tokenMatches
        needsForget == doForget /\ filePresent /\ (~fileInFile \/ fileStaleKC)
    IN
    /\ AllowDeleteIf
    /\ opsLeft > 0
    /\ wPC[w] = "idle"
    /\ fileLock = NoOwner
    /\ opsLeft' = opsLeft - 1
    /\ IF shouldDelete
       THEN /\ CommitFileWithGen(FALSE, NoSess, FALSE, NoSess, 0, FALSE)
            /\ badCrossSessDelete' = (badCrossSessDelete \/ fileSession # targetSess \/ (HydrateStatus \in {"ok_file", "ok_kc"} /\ loadedVer # targetVer))
            /\ IF needsForget
               THEN /\ kcPresent' = FALSE
                    /\ kcSession' = NoSess
                    /\ kcVer' = 0
               ELSE UNCHANGED <<kcPresent, kcSession, kcVer>>
       ELSE UNCHANGED <<filePresent, fileSession, fileAccount, fileInFile, fileTokSess, fileTokVer,
                       fileStaleKC, fileGen, kcPresent, kcSession, kcVer,
                       badGenMonotonic, badCrossSessDelete>>
    /\ UNCHANGED <<insecureStorage, modeToggled,
                   kcLatePending, kcLateSess, kcLateVer, fileLock,
                   wPC, wPendSess, wPendVer, wPendInFile, wPendStaleKC,
                   wUnindexed, wOverwrittenSess, wOverwrittenVer, wSaveErr,
                   wGonePresent, wGoneNeedsForget, wRelocMoved, wOpKind,
                   badUnlockedDelete, badUnreadReplace>>

\* Relocate step 1 (keychain.go:105-141): move tokens between file and keychain.
RelocateBegin(w) ==
    /\ AllowRelocate
    /\ opsLeft > 0
    /\ wPC[w] = "idle"
    /\ fileLock = NoOwner
    /\ filePresent
    /\ opsLeft' = opsLeft - 1
    /\ IF ~insecureStorage /\ fileInFile
       THEN \* file -> keychain (keychain.go:131-134)
            /\ fileLock' = w
            /\ wPC' = [wPC EXCEPT ![w] = "reloc_write_file"]
            /\ wPendSess' = [wPendSess EXCEPT ![w] = fileSession]
            /\ wPendVer' = [wPendVer EXCEPT ![w] = fileTokVer]
            /\ wOpKind' = [wOpKind EXCEPT ![w] = "reloc_to_kc"]
            /\ \/ \* secret.Set succeeds -> moved = TRUE
                  /\ kcPresent' = TRUE
                  /\ kcSession' = fileSession
                  /\ kcVer' = fileTokVer
                  /\ wPendInFile' = [wPendInFile EXCEPT ![w] = FALSE]
                  /\ wPendStaleKC' = [wPendStaleKC EXCEPT ![w] = FALSE]
                  /\ wRelocMoved' = [wRelocMoved EXCEPT ![w] = TRUE]
                  /\ UNCHANGED <<kcLatePending, kcLateSess, kcLateVer>>
               \/ \* secret.Set times out (MayLand) -> stays in file with StaleKeychainItem=TRUE
                  /\ AllowKCTimeout /\ ~kcLatePending
                  /\ kcLatePending' = TRUE
                  /\ kcLateSess' = fileSession
                  /\ kcLateVer' = fileTokVer
                  /\ wPendInFile' = [wPendInFile EXCEPT ![w] = TRUE]
                  /\ wPendStaleKC' = [wPendStaleKC EXCEPT ![w] = TRUE]
                  /\ wRelocMoved' = [wRelocMoved EXCEPT ![w] = FALSE]
                  /\ UNCHANGED <<kcPresent, kcSession, kcVer>>
       ELSE IF insecureStorage /\ ~fileInFile /\ HydrateStatus = "ok_kc"
       THEN \* keychain -> file (keychain.go:135-139): sets StaleKeychainItem=TRUE, writes file
            /\ fileLock' = w
            /\ wPC' = [wPC EXCEPT ![w] = "reloc_write_file"]
            /\ wPendSess' = [wPendSess EXCEPT ![w] = fileSession]
            /\ wPendVer' = [wPendVer EXCEPT ![w] = kcVer]
            /\ wPendInFile' = [wPendInFile EXCEPT ![w] = TRUE]
            /\ wPendStaleKC' = [wPendStaleKC EXCEPT ![w] = TRUE]
            /\ wRelocMoved' = [wRelocMoved EXCEPT ![w] = FALSE]
            /\ wOpKind' = [wOpKind EXCEPT ![w] = "reloc_to_file"]
            /\ UNCHANGED <<kcPresent, kcSession, kcVer, kcLatePending, kcLateSess, kcLateVer>>
       ELSE \* no-op (already in target location or hydrate failed)
            UNCHANGED <<fileLock, wPC, wPendSess, wPendVer, wPendInFile, wPendStaleKC,
                        wRelocMoved, wOpKind, kcPresent, kcSession, kcVer,
                        kcLatePending, kcLateSess, kcLateVer>>
    /\ UNCHANGED <<insecureStorage, modeToggled,
                   filePresent, fileSession, fileAccount, fileInFile, fileTokSess, fileTokVer,
                   fileStaleKC, fileGen, wUnindexed, wOverwrittenSess, wOverwrittenVer,
                   wSaveErr, wGonePresent, wGoneNeedsForget,
                   badGenMonotonic, badUnlockedDelete, badCrossSessDelete, badUnreadReplace>>

\* Break "unlockedRelocRollback" (pre-fix F3c): relocate rollback outside fileLock.
RelocateRollbackStep(w) ==
    /\ wPC[w] = "reloc_rollback"
    /\ badUnlockedDelete' = (badUnlockedDelete \/ (filePresent /\ ~fileInFile /\ kcPresent /\ kcSession = fileSession))
    /\ kcPresent' = FALSE
    /\ kcSession' = NoSess
    /\ kcVer' = 0
    /\ wPC' = [wPC EXCEPT ![w] = "idle"]
    /\ UNCHANGED <<opsLeft, insecureStorage, modeToggled,
                   filePresent, fileSession, fileAccount, fileInFile, fileTokSess, fileTokVer,
                   fileStaleKC, fileGen, kcLatePending, kcLateSess, kcLateVer, fileLock,
                   wPendSess, wPendVer, wPendInFile, wPendStaleKC,
                   wUnindexed, wOverwrittenSess, wOverwrittenVer, wSaveErr,
                   wGonePresent, wGoneNeedsForget, wRelocMoved, wOpKind,
                   badGenMonotonic, badCrossSessDelete, badUnreadReplace>>

\* Relocate trailing sweepStale (keychain.go:116,63-75).
RelocateSweepStep(w) ==
    /\ wPC[w] = "reloc_sweep"
    /\ fileLock = NoOwner
    /\ IF filePresent /\ fileStaleKC /\ fileInFile
       THEN /\ kcPresent' = FALSE
            /\ kcSession' = NoSess
            /\ kcVer' = 0
            /\ fileStaleKC' = FALSE
       ELSE UNCHANGED <<kcPresent, kcSession, kcVer, fileStaleKC>>
    /\ wPC' = [wPC EXCEPT ![w] = "idle"]
    /\ UNCHANGED <<opsLeft, insecureStorage, modeToggled,
                   filePresent, fileSession, fileAccount, fileInFile, fileTokSess, fileTokVer,
                   fileGen, kcLatePending, kcLateSess, kcLateVer, fileLock,
                   wPendSess, wPendVer, wPendInFile, wPendStaleKC,
                   wUnindexed, wOverwrittenSess, wOverwrittenVer, wSaveErr,
                   wGonePresent, wGoneNeedsForget, wRelocMoved, wOpKind,
                   badGenMonotonic, badUnlockedDelete, badCrossSessDelete, badUnreadReplace>>

\* Timed-out secret.Set (MayLand) finally lands asynchronously in the OS keychain!
LateKeychainLand ==
    /\ kcLatePending
    /\ kcPresent' = TRUE
    /\ kcSession' = kcLateSess
    /\ kcVer' = kcLateVer
    /\ kcLatePending' = FALSE
    /\ kcLateSess' = NoSess
    /\ kcLateVer' = 0
    /\ UNCHANGED <<opsLeft, insecureStorage, modeToggled,
                   filePresent, fileSession, fileAccount, fileInFile, fileTokSess, fileTokVer,
                   fileStaleKC, fileGen, fileLock,
                   wPC, wPendSess, wPendVer, wPendInFile, wPendStaleKC,
                   wUnindexed, wOverwrittenSess, wOverwrittenVer, wSaveErr,
                   wGonePresent, wGoneNeedsForget, wRelocMoved, wOpKind,
                   badGenMonotonic, badUnlockedDelete, badCrossSessDelete, badUnreadReplace>>

\* User toggles config.InsecureStorage (enables Relocate in opposite direction).
ToggleInsecureMode ==
    /\ AllowRelocate
    /\ ~modeToggled
    /\ opsLeft > 0
    /\ modeToggled' = TRUE
    /\ insecureStorage' = ~insecureStorage
    /\ UNCHANGED <<opsLeft,
                   filePresent, fileSession, fileAccount, fileInFile, fileTokSess, fileTokVer,
                   fileStaleKC, fileGen,
                   kcPresent, kcSession, kcVer, kcLatePending, kcLateSess, kcLateVer, fileLock,
                   wPC, wPendSess, wPendVer, wPendInFile, wPendStaleKC,
                   wUnindexed, wOverwrittenSess, wOverwrittenVer, wSaveErr,
                   wGonePresent, wGoneNeedsForget, wRelocMoved, wOpKind,
                   badGenMonotonic, badUnlockedDelete, badCrossSessDelete, badUnreadReplace>>

\* Stuttering terminal action so TLC deadlock checking catches only real deadlocks.
Terminated ==
    /\ AllDone
    /\ UNCHANGED vars

-----------------------------------------------------------------------------
(* Named top-level action disjuncts for statechart labeling *)

DoSaveBegin            == \E w \in Workers, s \in Sessions : SaveBegin(w, s)
DoCommitFileWrite      == \E w \in Workers : CommitFileWrite(w)
DoFailFileWrite        == \E w \in Workers : FailFileWrite(w)
DoCrashBeforeFileWrite == \E w \in Workers : CrashBeforeFileWrite(w)
DoUpdateBegin          == \E w \in Workers : UpdateBegin(w)
DoAfterSaveRun         == \E w \in Workers : AfterSaveRun(w)
DoDeleteFileStep       == \E w \in Workers : DeleteFileStep(w)
DoDeleteForgetStep     == \E w \in Workers : DeleteForgetStep(w)
DoDeleteOrSignOutIf    == \E w \in Workers, s \in {"s1", "s2"}, v \in {1, 2}, f \in BOOLEAN : DeleteOrSignOutIf(w, s, v, f)
DoRelocateBegin        == \E w \in Workers : RelocateBegin(w)
DoRelocateRollbackStep == \E w \in Workers : RelocateRollbackStep(w)
DoRelocateSweepStep    == \E w \in Workers : RelocateSweepStep(w)

Next ==
    \/ DoSaveBegin
    \/ DoCommitFileWrite
    \/ DoFailFileWrite
    \/ DoCrashBeforeFileWrite
    \/ DoUpdateBegin
    \/ DoAfterSaveRun
    \/ DoDeleteFileStep
    \/ DoDeleteForgetStep
    \/ DoDeleteOrSignOutIf
    \/ DoRelocateBegin
    \/ DoRelocateRollbackStep
    \/ DoRelocateSweepStep
    \/ LateKeychainLand
    \/ ToggleInsecureMode
    \/ Terminated

Spec == Init /\ [][Next]_vars

=============================================================================
