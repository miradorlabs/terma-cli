--------------------------- MODULE OAuthRefresh ---------------------------
(***************************************************************************)
(* OAuth refresh token rotation, in-doubt tracking, RefreshBudget +        *)
(* sendGuard, /v1/auth/user/token/recover + spentLongAgo + SESSION_ENDED,  *)
(* budget.resumed fast-return, c.unsaved, SignInRetired, concurrent        *)
(* re-login, and lock ordering (c.mu, c.refreshing, auth.Locked) in        *)
(* terma-cli.                                                              *)
(*                                                                         *)
(* Sync branch: fix/refresh-replay (PR #338 + folded monotonic deadline    *)
(* clamping and budget.resumed single-attempt fast-return).                *)
(*                                                                         *)
(* Code map:                                                               *)
(*   StartRefresh          internal/account/api/token.go:116-129,198-210   *)
(*   StartRefreshRefused   internal/account/api/token.go:198-210           *)
(*   AcquireRefreshing     internal/account/api/token.go:172-194,219-228   *)
(*   AcquireFileLock       internal/account/api/token.go:232               *)
(*                         internal/account/auth/tx.go:25-36               *)
(*   TxLoadAndCheck        internal/account/api/token.go:233-258           *)
(*                         internal/account/auth/tx.go:44-50,54-84         *)
(*   RedeemEntry           internal/account/api/refresh.go (redeem)        *)
(*                         internal/account/api/token.go:302-324           *)
(*                         internal/account/auth/rotation.go:12-23         *)
(*   LoopPastBudget        internal/account/api/refresh.go (redeem)        *)
(*   PostNotConnected      api/refresh.go (sendRefresh, redeem)            *)
(*                         internal/account/api/token_post.go:27-57        *)
(*   LoopMark              api/refresh.go (sendRefresh, markInDoubt)       *)
(*                         internal/account/api/token_post.go:29-36        *)
(*                         internal/account/auth/tx.go:70-84               *)
(*   PostHeldBackPastBudget internal/account/api/token_post.go:51-52,80-114*)
(*                         api/refresh.go (redeem, settle)                 *)
(*   PostRotated           internal/account/api/refresh.go (redeem)        *)
(*                         internal/account/api/token.go:262-276,278-324   *)
(*                         internal/account/api/token_post.go:27-78        *)
(*   PostSuperseded        internal/account/api/refresh.go (redeem)        *)
(*                         internal/account/api/recover.go:55-65,75-86     *)
(*   PostInDoubt           api/refresh.go (redeem, refreshBudget)          *)
(*   PostUnspent           api/refresh.go (redeem, settle)                 *)
(*                         internal/account/api/token_post.go:66-71        *)
(*   PostRetired           api/refresh.go (redeem, classifyRefresh)        *)
(*                         internal/account/api/client.go:269-279          *)
(*                         internal/account/auth/account.go:38-44          *)
(*   PostOver              api/refresh.go (redeem, classifyRefresh)        *)
(*                         internal/account/api/recover.go:67-73           *)
(*                         internal/account/auth/store.go:252-281          *)
(*   RecoverMark           internal/account/api/recover.go:29-39           *)
(*   PostRecoverRotated    internal/account/api/recover.go:40-44           *)
(*   PostRecoverOver       internal/account/api/recover.go:45-48,67-73     *)
(*   PostRecoverUnavailable internal/account/api/recover.go:49-52,75-86    *)
(*   WakeSleep             internal/account/api/refresh.go (redeem)        *)
(*   StandaloneDeleteIf    internal/account/auth/store.go:248-281          *)
(*   ExternalRelogin       internal/account/auth/store.go:183-230          *)
(*   ExternalRetire        internal/account/api/client.go:226-229,262-267  *)
(*                         internal/account/auth/account.go:34-44          *)
(*   ExternalServerRevoke  server-side session revocation                  *)
(*   WorkerCrash           process crash releasing OS flock                *)
(*   ProcessExit           a process that kept a rotation lock exits       *)
(*   SaveUnsaved           internal/account/api/token.go:116-170           *)
(*   Tick                  wall clock advance (time.Since / time.Sleep)    *)
(***************************************************************************)
EXTENDS Integers, FiniteSets, TLC

CONSTANTS
    Workers,          \* set of worker identities (e.g. {w1, w2} or {w1, w2, w3})
    ShareProc,        \* TRUE: MainWorker and PeerWorker share one Client (c.mu, c.refreshing, c.tokenGen)
    MainWorker,       \* canonical worker for shared process
    PeerWorker,       \* second worker sharing MainWorker's Client when ShareProc = TRUE
    MaxTok,           \* max refresh token id for session s1 (e.g. 2 or 3)
    Budget,           \* RefreshBudget in discrete ticks (50s in Go)
    Margin,           \* retryWait margin (refreshAttemptBudget / 10 = 5s in Go)
    RetryStep,        \* defaultRetryAfter in ticks (5s in Go)
    MaxTime,          \* upper bound on discrete clock
    MaxTransients,    \* cap on transient network/5xx/429/bare401/notSent/older-server faults
    MaxDiskFails,     \* cap on disk write failures (save / settle / recover mark)
    AllowRelogin,     \* TRUE: concurrent SaveCredential for session s2 may occur
    AllowRetire,      \* TRUE: server / peer may mark session s1 SIGN_IN_RETIRED
    AllowServerRevoke,\* TRUE: server may revoke session s1 (401 UNAUTHENTICATED / SESSION_ENDED)
    AllowSaveFail,    \* TRUE: keepRotation -> c.save or recover markInDoubt may fail
    AllowSettleFail,  \* TRUE: under Break "markBeforeConnect", settle's clear after a refresh that never connected may fail
    AllowUnconsumedClearFail, \* TRUE: settle's clear after a 429 / bare 401 (sent, not spent) may fail
    AllowCrash,       \* TRUE: a worker may crash while holding flock (OS releases flock)
    AllowSecondPass,  \* TRUE: a finished worker may run a second RefreshRefused (tests c.unsaved/spentLongAgo/recover)
    ServerReuseMode,  \* "grace" (409 REFRESH_SUPERSEDED) | "strict" (401 revokes family)
    Break             \* "none" = real Go code; see ASSUME for vacuity breaks

NoOwner == "none"
NoMark == -2
SpentLongAgo == -1
ReloginTok == MaxTok + 1
S1Tokens == 1..MaxTok
AllTokens == 1..ReloginTok

ProcOf(w) == IF ShareProc /\ w = PeerWorker THEN MainWorker ELSE w
Procs == {ProcOf(w) : w \in Workers}

ASSUME ShareProc \in BOOLEAN
ASSUME MainWorker \in Workers
ASSUME PeerWorker \in Workers
ASSUME MaxTok \in 2..4
ASSUME Budget \in 2..10
ASSUME Margin \in 1..(Budget - 1)
ASSUME RetryStep \in 1..Budget
ASSUME MaxTime >= Budget + 2
ASSUME MaxTransients \in 0..3
ASSUME MaxDiskFails \in 0..2
ASSUME AllowRelogin \in BOOLEAN
ASSUME AllowRetire \in BOOLEAN
ASSUME AllowServerRevoke \in BOOLEAN
ASSUME AllowSaveFail \in BOOLEAN
ASSUME AllowSettleFail \in BOOLEAN
ASSUME AllowUnconsumedClearFail \in BOOLEAN
ASSUME AllowCrash \in BOOLEAN
ASSUME AllowSecondPass \in BOOLEAN
ASSUME ServerReuseMode \in {"grace", "strict"}
ASSUME Break \in {
    "none",
    "noDeleteIfCheck",
    "noReloadStored",
    "noSendGuard",
    "noCleanResetOnUnspent",
    "noSupersededCap",
    "reentrantMarkRetired",
    "noStoredRetiredCheck",
    "markBeforeConnect",
    "noRotationHold",
    "endSignInOnBudget",
    "recoverToOldRoute",
    "endOnAnyRecover401",
    "noRecoverMarkBeforeSend"
}

VARIABLES
    now,               \* discrete wall clock 0..MaxTime
    srvActiveTok,      \* server's current active refresh token for s1
    srvSpent,          \* refresh tokens of s1 already rotated by server
    srvStatus,         \* "active" | "retired" | "revoked"
    srvGraceMatch,     \* token rotated on a dropped reply or crash whose successor srvActiveTok may be recovered (0 if none)
    sentOnWire,        \* ghost: subset of S1Tokens that were actually sent to server over network
    persistedMaxTok,   \* ghost: highest s1 refresh token ever persisted to store
    storePresent,      \* user-credentials.json has an active credential
    storeSession,      \* "none" | "s1" | "s2"
    storeTok,          \* 0..ReloginTok
    storeExpired,      \* stored access token expired
    storeInDoubtSince, \* NoMark | SpentLongAgo | 0..MaxTime
    storeInDoubtFor,   \* 0..ReloginTok (RefreshInDoubtFor token hash)
    storeRetired,      \* stored RetiredAt != 0
    fileLock,          \* auth.Locked holder (Workers \cup {NoOwner})
    procRefreshing,    \* [Procs -> Workers \cup {NoOwner}] (c.refreshing)
    procMu,            \* [Procs -> Workers \cup {NoOwner}] (c.mu leaf lock)
    procCrashed,       \* [Procs -> BOOLEAN]
    cSession,          \* [Procs -> {"s1", "s2"}]
    cTok,              \* [Procs -> AllTokens]
    cExpired,          \* [Procs -> BOOLEAN]
    cRetired,          \* [Procs -> BOOLEAN]
    cTokenGen,         \* [Procs -> 0..6]
    cUnsaved,          \* [Procs -> SUBSET S1Tokens]
    cRefused,          \* [Procs -> 0..MaxTok]
    wPC,               \* [Workers -> PCs]
    wGen,              \* [Workers -> 0..6]
    wRefusedTok,       \* [Workers -> 0..AllTokens] (0 = Refresh/Expired check; >0 = RefreshRefused(tok))
    wPasses,           \* [Workers -> 0..2] (bounds second-pass RefreshRefused)
    wHeldTok,          \* [Workers -> AllTokens]
    wHeldSession,      \* [Workers -> {"s1", "s2"}]
    wCurTok,           \* [Workers -> AllTokens]
    wCurSession,       \* [Workers -> {"s1", "s2"}]
    wCurExpired,       \* [Workers -> BOOLEAN]
    wCurRetired,       \* [Workers -> BOOLEAN]
    wFirst,            \* [Workers -> (0..MaxTime) \cup {NoMark, SpentLongAgo}]
    wClean,            \* [Workers -> BOOLEAN]
    wStartedInDoubt,   \* [Workers -> BOOLEAN] (TRUE when redeem entered with a stored RefreshInDoubtSince)
    wSuperseded,       \* [Workers -> BOOLEAN]
    wWakeAt,           \* [Workers -> 0..MaxTime]
    wResult,           \* [Workers -> Results]
    transientsLeft,    \* remaining transient fault budget
    diskFailsLeft,     \* remaining disk failure budget
    reloginDone,       \* ExternalRelogin occurred at most once
    retireDone,        \* ExternalRetire occurred at most once
    revokeDone,        \* ExternalServerRevoke occurred at most once
    standaloneDelDone, \* StandaloneDeleteIf occurred at most once
    badCrossSessionDelete, \* ghost: s1's endSignIn/DeleteIf deleted s2
    badFalseSignOut,       \* ghost: healthy s1 wiped while active/recoverable or live proc holds srvActiveTok
    badStaleTokenReplay,   \* ghost: sent a spent token after successor was persisted (or refused token)
    badPostPastBudget,     \* ghost: postToken sent a token on /v1/auth/user/token past RefreshBudget
    badRetiredAccepted,    \* ghost: a refresh returned ok while a retired pair is held (token.go:178-183,242-246)
    badUnmarkedRecover     \* ghost: /v1/auth/user/token/recover was sent without first persisting spentLongAgo

vars == <<
    now, srvActiveTok, srvSpent, srvStatus, srvGraceMatch, sentOnWire,
    persistedMaxTok, storePresent, storeSession, storeTok, storeExpired,
    storeInDoubtSince, storeInDoubtFor, storeRetired, fileLock,
    procRefreshing, procMu, procCrashed, cSession, cTok, cExpired, cRetired,
    cTokenGen, cUnsaved, cRefused, wPC, wGen, wRefusedTok, wPasses,
    wHeldTok, wHeldSession, wCurTok, wCurSession, wCurExpired, wCurRetired,
    wFirst, wClean, wStartedInDoubt, wSuperseded, wWakeAt, wResult,
    transientsLeft, diskFailsLeft, reloginDone, retireDone, revokeDone,
    standaloneDelDone, badCrossSessionDelete, badFalseSignOut,
    badStaleTokenReplay, badPostPastBudget, badRetiredAccepted,
    badUnmarkedRecover
>>

PCs == {
    "idle", "wait_refreshing", "wait_flock", "in_tx_load",
    "redeem_entry", "loop_mark", "post_token", "sleeping",
    "recover_mark", "post_recover",
    "deadlocked_retire", "done", "crashed"
}

Results == {"none", "ok", "err_transient", "err_unavailable", "err_not_logged_in", "err_retired", "err_save"}

Perms == Permutations(Workers)

WithinBudget(first) ==
    /\ first >= 0
    /\ now >= first
    /\ now - first <= Budget

RetryWaitOK(first) ==
    /\ first >= 0
    /\ now >= first
    /\ Budget - Margin - (now - first) > 0

RetryWaitDur(first) ==
    LET left == Budget - Margin - (now - first)
    IN IF RetryStep <= left THEN RetryStep ELSE left

\* Effective RefreshInDoubtSince after hydrate -> dropForeignMark (store.go:38-42).
EffectiveInDoubtSince ==
    IF storeInDoubtFor # 0 /\ storeInDoubtFor # storeTok
    THEN NoMark
    ELSE storeInDoubtSince

\* token.go:285-331 + auth/rotation.go: a process holds the lock of every token in its
\* c.unsaved (taken before the send, kept when keepRotation's c.save fails, released when a
\* later c.save succeeds); the OS drops it when the process exits or crashes.
RotationHeld(tok) ==
    /\ Break # "noRotationHold"
    /\ \E p \in Procs : ~procCrashed[p] /\ tok \in cUnsaved[p]

\* Whether needed(held, current) returns TRUE (token.go:128 vs 157-159).
NeedsRedeem(w) ==
    wCurExpired[w] \/ (wRefusedTok[w] # 0 /\ wCurTok[w] = wRefusedTok[w])

\* True if any non-crashed process still holds a newer, unsaved rotated token
\* for session s1 in RAM (c.unsaved scenario after keepRotation -> c.save failed).
SomeLiveProcHoldsUnsavedActive ==
    \E p \in Procs :
        /\ ~procCrashed[p]
        /\ cSession[p] = "s1"
        /\ cTok[p] = srvActiveTok
        /\ cTok[p] # storeTok

\* True if deleting s1 right now is a false sign-out of a healthy active session:
\*  (a) a live process holds s1's newer rotated server token in RAM (c.unsaved scenario), OR
\*  (b) store holds s1's active server token, OR
\*  (c) store holds a token still recoverable via /v1/auth/user/token/recover (srvGraceMatch).
IsFalseSignOutOnDelete(isClean, sentNow) ==
    /\ storePresent
    /\ storeSession = "s1"
    /\ srvStatus = "active"
    /\ \/ SomeLiveProcHoldsUnsavedActive
       \/ storeTok = srvActiveTok
       \/ (srvGraceMatch # 0 /\ storeTok = srvGraceMatch)

AllDone ==
    \A w \in Workers : wPC[w] \in {"done", "crashed"}

TypeOK ==
    /\ now \in 0..MaxTime
    /\ srvActiveTok \in S1Tokens
    /\ srvSpent \subseteq S1Tokens
    /\ srvStatus \in {"active", "retired", "revoked"}
    /\ srvGraceMatch \in 0..MaxTok
    /\ sentOnWire \subseteq S1Tokens
    /\ persistedMaxTok \in S1Tokens
    /\ storePresent \in BOOLEAN
    /\ storeSession \in {"none", "s1", "s2"}
    /\ storeTok \in 0..ReloginTok
    /\ storeExpired \in BOOLEAN
    /\ storeInDoubtSince \in (0..MaxTime) \cup {NoMark, SpentLongAgo}
    /\ storeInDoubtFor \in 0..ReloginTok
    /\ storeRetired \in BOOLEAN
    /\ fileLock \in Workers \cup {NoOwner}
    /\ procRefreshing \in [Procs -> Workers \cup {NoOwner}]
    /\ procMu \in [Procs -> Workers \cup {NoOwner}]
    /\ procCrashed \in [Procs -> BOOLEAN]
    /\ cSession \in [Procs -> {"s1", "s2"}]
    /\ cTok \in [Procs -> AllTokens]
    /\ cExpired \in [Procs -> BOOLEAN]
    /\ cRetired \in [Procs -> BOOLEAN]
    /\ cTokenGen \in [Procs -> 0..6]
    /\ cUnsaved \in [Procs -> SUBSET S1Tokens]
    /\ cRefused \in [Procs -> 0..MaxTok]
    /\ wPC \in [Workers -> PCs]
    /\ wGen \in [Workers -> 0..6]
    /\ wRefusedTok \in [Workers -> 0..ReloginTok]
    /\ wPasses \in [Workers -> 0..2]
    /\ wHeldTok \in [Workers -> AllTokens]
    /\ wHeldSession \in [Workers -> {"s1", "s2"}]
    /\ wCurTok \in [Workers -> AllTokens]
    /\ wCurSession \in [Workers -> {"s1", "s2"}]
    /\ wCurExpired \in [Workers -> BOOLEAN]
    /\ wCurRetired \in [Workers -> BOOLEAN]
    /\ wFirst \in [Workers -> (0..MaxTime) \cup {NoMark, SpentLongAgo}]
    /\ wClean \in [Workers -> BOOLEAN]
    /\ wStartedInDoubt \in [Workers -> BOOLEAN]
    /\ wSuperseded \in [Workers -> BOOLEAN]
    /\ wWakeAt \in [Workers -> 0..MaxTime]
    /\ wResult \in [Workers -> Results]
    /\ transientsLeft \in 0..MaxTransients
    /\ diskFailsLeft \in 0..MaxDiskFails
    /\ reloginDone \in BOOLEAN
    /\ retireDone \in BOOLEAN
    /\ revokeDone \in BOOLEAN
    /\ standaloneDelDone \in BOOLEAN
    /\ badCrossSessionDelete \in BOOLEAN
    /\ badFalseSignOut \in BOOLEAN
    /\ badStaleTokenReplay \in BOOLEAN
    /\ badPostPastBudget \in BOOLEAN
    /\ badRetiredAccepted \in BOOLEAN
    /\ badUnmarkedRecover \in BOOLEAN

-----------------------------------------------------------------------------
(* Safety invariants *)

\* 1. endSignIn / DeleteIf for session s1 never deletes a newly saved session s2.
NoCrossSessionDelete == ~badCrossSessionDelete

\* 2. Transient errors, pre-connect failures, budget expirations, older servers, or
\*    concurrent refreshers (including a live process holding unsaved rotated R2 in RAM)
\*    never wipe a healthy active or recoverable s1.
NoFalseSignOut == ~badFalseSignOut

\* 3. Once a rotation is persisted on disk/keychain, no process replays the spent
\*    refresh token (nor replays a token already refused by the server).
NoStaleTokenReplay == ~badStaleTokenReplay

\* 4. sendGuard (token_post.go:80-114) never puts a refresh token on /v1/auth/user/token
\*    once wall clock has moved past RefreshBudget (late retries use /v1/auth/user/token/recover).
NoPostPastBudget == ~badPostPastBudget

\* 5. a refresh never returns ok/nil while the client holds a retired pair (token.go:178-183,242-246).
NoRetiredTokenAccepted == ~badRetiredAccepted

\* 6. Lock consistency: c.mu is always a leaf lock (never held across states),
\*    and fileLock / procRefreshing match active worker states.
LockConsistency ==
    /\ \A p \in Procs : procMu[p] = NoOwner
    /\ \A w \in Workers :
        wPC[w] \in {"in_tx_load", "redeem_entry", "loop_mark", "post_token", "sleeping",
                    "recover_mark", "post_recover", "deadlocked_retire"}
        => /\ fileLock = w
           /\ procRefreshing[ProcOf(w)] = w

\* 7. recoverSignIn (recover.go:33-40) always persists spentLongAgo before calling
\*    /v1/auth/user/token/recover, so a clock step or restart cannot make a late mark look fresh.
NoUnmarkedRecover == ~badUnmarkedRecover

\* 8. When no refresh token was ever sent on the wire and no process crashed (and
\*    unconsumed-clear disk failures are off), finishing all refreshes never leaves an
\*    unspent sign-in stuck marked in doubt on disk.
NoUnspentMarkLeft ==
    (AllDone /\ sentOnWire = {} /\ (\A p \in Procs : ~procCrashed[p]) /\ storePresent /\ storeSession = "s1")
    => (storeInDoubtSince = NoMark)

-----------------------------------------------------------------------------
(* Helpers *)

\* Models tx.DeleteIf(profile, tok) at store.go:252-281.
DoDeleteIf(tok, isClean, sentNow) ==
    LET matches ==
            IF Break = "noDeleteIfCheck"
            THEN storePresent
            ELSE storePresent /\ storeTok = tok
    IN
    IF matches
    THEN /\ storePresent' = FALSE
         /\ storeSession' = "none"
         /\ storeTok' = 0
         /\ storeExpired' = FALSE
         /\ storeInDoubtSince' = NoMark
         /\ storeInDoubtFor' = 0
         /\ storeRetired' = FALSE
         /\ badCrossSessionDelete' = (badCrossSessionDelete \/ storeSession = "s2")
         /\ badFalseSignOut' = (badFalseSignOut \/ IsFalseSignOutOnDelete(isClean, sentNow))
    ELSE UNCHANGED <<storePresent, storeSession, storeTok, storeExpired,
                     storeInDoubtSince, storeInDoubtFor, storeRetired,
                     badCrossSessionDelete, badFalseSignOut>>

\* Models c.replace(cred) at token.go:351-362 (preserves held RetiredAt on same session).
ReplaceProc(p, sess, tok, exp, ret) ==
    LET keepRet == cRetired[p] /\ sess = cSession[p]
        nextGen == IF cTokenGen[p] < 6 THEN cTokenGen[p] + 1 ELSE 6
    IN
    /\ cSession' = [cSession EXCEPT ![p] = sess]
    /\ cTok' = [cTok EXCEPT ![p] = tok]
    /\ cExpired' = [cExpired EXCEPT ![p] = exp]
    /\ cRetired' = [cRetired EXCEPT ![p] = ret \/ keepRet]
    /\ cTokenGen' = [cTokenGen EXCEPT ![p] = nextGen]

ReleaseAllLocks(w) ==
    LET p == ProcOf(w)
    IN
    /\ fileLock' = IF fileLock = w THEN NoOwner ELSE fileLock
    /\ procRefreshing' = [procRefreshing EXCEPT ![p] = IF @ = w THEN NoOwner ELSE @]

-----------------------------------------------------------------------------
(* Initial state *)

Init ==
    /\ now = 0
    /\ srvActiveTok = 1
    /\ srvSpent = {}
    /\ srvStatus = "active"
    /\ srvGraceMatch = 0
    /\ sentOnWire = {}
    /\ persistedMaxTok = 1
    /\ storePresent = TRUE
    /\ storeSession = "s1"
    /\ storeTok = 1
    /\ storeExpired = TRUE
    /\ storeInDoubtSince = NoMark
    /\ storeInDoubtFor = 0
    /\ storeRetired = FALSE
    /\ fileLock = NoOwner
    /\ procRefreshing = [p \in Procs |-> NoOwner]
    /\ procMu = [p \in Procs |-> NoOwner]
    /\ procCrashed = [p \in Procs |-> FALSE]
    /\ cSession = [p \in Procs |-> "s1"]
    /\ cTok = [p \in Procs |-> 1]
    /\ cExpired = [p \in Procs |-> TRUE]
    /\ cRetired = [p \in Procs |-> FALSE]
    /\ cTokenGen = [p \in Procs |-> 0]
    /\ cUnsaved = [p \in Procs |-> {}]
    /\ cRefused = [p \in Procs |-> 0]
    /\ wPC = [w \in Workers |-> "idle"]
    /\ wGen = [w \in Workers |-> 0]
    /\ wRefusedTok = [w \in Workers |-> 0]
    /\ wPasses = [w \in Workers |-> 0]
    /\ wHeldTok = [w \in Workers |-> 1]
    /\ wHeldSession = [w \in Workers |-> "s1"]
    /\ wCurTok = [w \in Workers |-> 1]
    /\ wCurSession = [w \in Workers |-> "s1"]
    /\ wCurExpired = [w \in Workers |-> TRUE]
    /\ wCurRetired = [w \in Workers |-> FALSE]
    /\ wFirst = [w \in Workers |-> NoMark]
    /\ wClean = [w \in Workers |-> TRUE]
    /\ wStartedInDoubt = [w \in Workers |-> FALSE]
    /\ wSuperseded = [w \in Workers |-> FALSE]
    /\ wWakeAt = [w \in Workers |-> 0]
    /\ wResult = [w \in Workers |-> "none"]
    /\ transientsLeft = MaxTransients
    /\ diskFailsLeft = MaxDiskFails
    /\ reloginDone = FALSE
    /\ retireDone = FALSE
    /\ revokeDone = FALSE
    /\ standaloneDelDone = FALSE
    /\ badCrossSessionDelete = FALSE
    /\ badFalseSignOut = FALSE
    /\ badStaleTokenReplay = FALSE
    /\ badPostPastBudget = FALSE
    /\ badRetiredAccepted = FALSE
    /\ badUnmarkedRecover = FALSE

-----------------------------------------------------------------------------
(* Actions — each mapped to exact Go lines in the header *)

\* token.go:116-129: refreshIfNeeded locks c.mu, checks Expired(), reads gen, unlocks c.mu.
StartRefresh(w) ==
    LET p == ProcOf(w)
    IN
    /\ wPC[w] = "idle"
    /\ ~procCrashed[p]
    /\ procMu[p] = NoOwner
    /\ wPasses' = [wPasses EXCEPT ![w] = @ + 1]
    /\ wRefusedTok' = [wRefusedTok EXCEPT ![w] = 0]
    /\ IF cExpired[p]
       THEN /\ wGen' = [wGen EXCEPT ![w] = cTokenGen[p]]
            /\ wPC' = [wPC EXCEPT ![w] = "wait_refreshing"]
            /\ wResult' = [wResult EXCEPT ![w] = "none"]
       ELSE /\ wPC' = [wPC EXCEPT ![w] = "done"]
            /\ wResult' = [wResult EXCEPT ![w] = "ok"]
            /\ UNCHANGED wGen
    /\ UNCHANGED <<now, srvActiveTok, srvSpent, srvStatus, srvGraceMatch, sentOnWire,
                   persistedMaxTok, storePresent, storeSession, storeTok, storeExpired,
                   storeInDoubtSince, storeInDoubtFor, storeRetired, fileLock,
                   procRefreshing, procMu, procCrashed, cSession, cTok, cExpired, cRetired,
                   cTokenGen, cUnsaved, cRefused, wHeldTok, wHeldSession,
                   wCurTok, wCurSession, wCurExpired, wCurRetired, wFirst, wClean,
                   wStartedInDoubt, wSuperseded, wWakeAt, transientsLeft, diskFailsLeft,
                   reloginDone, retireDone, revokeDone, standaloneDelDone,
                   badCrossSessionDelete, badFalseSignOut, badStaleTokenReplay,
                   badPostPastBudget, badRetiredAccepted, badUnmarkedRecover>>

\* token.go:198-210: second-pass RefreshRefused (exercises c.unsaved flush, spentLongAgo & recover).
StartRefreshRefused(w) ==
    LET p == ProcOf(w)
    IN
    /\ AllowSecondPass
    /\ wPC[w] = "done"
    /\ wPasses[w] = 1
    /\ wResult[w] \in {"err_save", "err_unavailable"}
    /\ ~procCrashed[p]
    /\ cTok[p] < MaxTok
    /\ wPasses' = [wPasses EXCEPT ![w] = 2]
    /\ wRefusedTok' = [wRefusedTok EXCEPT ![w] = cTok[p]]
    /\ wGen' = [wGen EXCEPT ![w] = cTokenGen[p]]
    /\ wPC' = [wPC EXCEPT ![w] = "wait_refreshing"]
    /\ wResult' = [wResult EXCEPT ![w] = "none"]
    /\ UNCHANGED <<now, srvActiveTok, srvSpent, srvStatus, srvGraceMatch, sentOnWire,
                   persistedMaxTok, storePresent, storeSession, storeTok, storeExpired,
                   storeInDoubtSince, storeInDoubtFor, storeRetired, fileLock,
                   procRefreshing, procMu, procCrashed, cSession, cTok, cExpired, cRetired,
                   cTokenGen, cUnsaved, cRefused, wHeldTok, wHeldSession,
                   wCurTok, wCurSession, wCurExpired, wCurRetired, wFirst, wClean,
                   wStartedInDoubt, wSuperseded, wWakeAt, transientsLeft, diskFailsLeft,
                   reloginDone, retireDone, revokeDone, standaloneDelDone,
                   badCrossSessionDelete, badFalseSignOut, badStaleTokenReplay,
                   badPostPastBudget, badRetiredAccepted, badUnmarkedRecover>>

\* token.go:172-194,202-206,219-228: acquire c.refreshing, recheck tokenGen (for refreshIfCurrent) & held.RetiredAt.
AcquireRefreshing(w) ==
    LET p == ProcOf(w)
    IN
    /\ wPC[w] = "wait_refreshing"
    /\ ~procCrashed[p]
    /\ procRefreshing[p] = NoOwner
    /\ IF cRetired[p]
       THEN \* token.go:179-181,226-228: held marked retired, whether or not tokenGen moved
            /\ wPC' = [wPC EXCEPT ![w] = "done"]
            /\ wResult' = [wResult EXCEPT ![w] = "err_retired"]
            /\ UNCHANGED <<procRefreshing, wHeldTok, wHeldSession, badRetiredAccepted>>
       ELSE IF wRefusedTok[w] = 0 /\ cTokenGen[p] # wGen[w] /\ ~cExpired[p]
       THEN \* another goroutine in this process already replaced the pair with one still fresh;
            \* returning nil with a retired pair held would let c.do send it
            /\ wPC' = [wPC EXCEPT ![w] = "done"]
            /\ wResult' = [wResult EXCEPT ![w] = "ok"]
            /\ badRetiredAccepted' = (badRetiredAccepted \/ cRetired[p])
            /\ UNCHANGED <<procRefreshing, wHeldTok, wHeldSession>>
       ELSE /\ procRefreshing' = [procRefreshing EXCEPT ![p] = w]
            /\ wHeldTok' = [wHeldTok EXCEPT ![w] = cTok[p]]
            /\ wHeldSession' = [wHeldSession EXCEPT ![w] = cSession[p]]
            /\ wPC' = [wPC EXCEPT ![w] = "wait_flock"]
            /\ UNCHANGED <<wResult, badRetiredAccepted>>
    /\ UNCHANGED <<now, srvActiveTok, srvSpent, srvStatus, srvGraceMatch, sentOnWire,
                   persistedMaxTok, storePresent, storeSession, storeTok, storeExpired,
                   storeInDoubtSince, storeInDoubtFor, storeRetired, fileLock,
                   procMu, procCrashed, cSession, cTok, cExpired, cRetired,
                   cTokenGen, cUnsaved, cRefused, wGen, wRefusedTok, wPasses,
                   wCurTok, wCurSession, wCurExpired, wCurRetired, wFirst, wClean,
                   wStartedInDoubt, wSuperseded, wWakeAt, transientsLeft, diskFailsLeft,
                   reloginDone, retireDone, revokeDone, standaloneDelDone,
                   badCrossSessionDelete, badFalseSignOut, badStaleTokenReplay,
                   badPostPastBudget, badUnmarkedRecover>>

\* token.go:232, tx.go:25-36: acquire auth.Locked file lock.
AcquireFileLock(w) ==
    LET p == ProcOf(w)
    IN
    /\ wPC[w] = "wait_flock"
    /\ ~procCrashed[p]
    /\ fileLock = NoOwner
    /\ fileLock' = w
    /\ wPC' = [wPC EXCEPT ![w] = "in_tx_load"]
    /\ UNCHANGED <<now, srvActiveTok, srvSpent, srvStatus, srvGraceMatch, sentOnWire,
                   persistedMaxTok, storePresent, storeSession, storeTok, storeExpired,
                   storeInDoubtSince, storeInDoubtFor, storeRetired,
                   procRefreshing, procMu, procCrashed, cSession, cTok, cExpired, cRetired,
                   cTokenGen, cUnsaved, cRefused, wGen, wRefusedTok, wPasses,
                   wHeldTok, wHeldSession,
                   wCurTok, wCurSession, wCurExpired, wCurRetired, wFirst, wClean,
                   wStartedInDoubt, wSuperseded, wWakeAt, wResult, transientsLeft, diskFailsLeft,
                   reloginDone, retireDone, revokeDone, standaloneDelDone,
                   badCrossSessionDelete, badFalseSignOut, badStaleTokenReplay,
                   badPostPastBudget, badRetiredAccepted, badUnmarkedRecover>>

\* token.go:233-258: tx.Load(profile), session match check, RetiredAt check, c.spent flush, c.replace.
TxLoadAndCheck(w) ==
    LET p == ProcOf(w)
    IN
    /\ wPC[w] = "in_tx_load"
    /\ fileLock = w
    /\ IF ~storePresent \/ storeSession # wHeldSession[w]
       THEN \* token.go:236-238: machine signed out or in again as another session; dropUnsaved
            /\ cUnsaved' = [cUnsaved EXCEPT ![p] = {}]
            /\ ReleaseAllLocks(w)
            /\ wPC' = [wPC EXCEPT ![w] = "done"]
            /\ wResult' = [wResult EXCEPT ![w] = "err_not_logged_in"]
            /\ UNCHANGED <<persistedMaxTok, storePresent, storeSession, storeTok,
                           storeExpired, storeInDoubtSince, storeInDoubtFor, storeRetired,
                           cSession, cTok, cExpired, cRetired, cTokenGen,
                           wCurTok, wCurSession, wCurExpired, wCurRetired, diskFailsLeft>>
       ELSE IF storeRetired /\ Break # "noStoredRetiredCheck"
       THEN \* token.go:242-246: the stored sign-in is retired; mark the held pair retired
            \* (c.retireHeld, no tokenGen bump), dropUnsaved, and return errRetired before adopting anything
            /\ cRetired' = [cRetired EXCEPT ![p] = TRUE]
            /\ cUnsaved' = [cUnsaved EXCEPT ![p] = {}]
            /\ ReleaseAllLocks(w)
            /\ wPC' = [wPC EXCEPT ![w] = "done"]
            /\ wResult' = [wResult EXCEPT ![w] = "err_retired"]
            /\ UNCHANGED <<persistedMaxTok, storePresent, storeSession, storeTok,
                           storeExpired, storeInDoubtSince, storeInDoubtFor, storeRetired,
                           cSession, cTok, cExpired, cTokenGen,
                           wCurTok, wCurSession, wCurExpired, wCurRetired, diskFailsLeft>>
       ELSE IF storeTok \in cUnsaved[p]
       THEN \* token.go:247-253: stored token is in this process's c.unsaved
            \/ \* c.save succeeds: flush held to store, clear c.unsaved, enter redeem(held, held)
               /\ storeTok' = wHeldTok[w]
               /\ storeExpired' = cExpired[p]
               /\ storeInDoubtSince' = NoMark
               /\ storeInDoubtFor' = 0
               /\ persistedMaxTok' = IF wHeldTok[w] > persistedMaxTok THEN wHeldTok[w] ELSE persistedMaxTok
               /\ cUnsaved' = [cUnsaved EXCEPT ![p] = {}]
               /\ wCurTok' = [wCurTok EXCEPT ![w] = wHeldTok[w]]
               /\ wCurSession' = [wCurSession EXCEPT ![w] = wHeldSession[w]]
               /\ wCurExpired' = [wCurExpired EXCEPT ![w] = cExpired[p]]
               /\ wCurRetired' = [wCurRetired EXCEPT ![w] = cRetired[p]]
               /\ wPC' = [wPC EXCEPT ![w] = "redeem_entry"]
               /\ UNCHANGED <<storePresent, storeSession, storeRetired, fileLock, procRefreshing,
                              cSession, cTok, cExpired, cRetired, cTokenGen, wResult, diskFailsLeft>>
            \/ \* c.save fails again: mark spentLongAgo (token.go:249) and return error
               /\ AllowSaveFail
               /\ diskFailsLeft > 0
               /\ diskFailsLeft' = diskFailsLeft - 1
               /\ storeInDoubtSince' = SpentLongAgo
               /\ storeInDoubtFor' = storeTok
               /\ ReleaseAllLocks(w)
               /\ wPC' = [wPC EXCEPT ![w] = "done"]
               /\ wResult' = [wResult EXCEPT ![w] = "err_save"]
               /\ UNCHANGED <<persistedMaxTok, storePresent, storeSession, storeTok,
                              storeExpired, storeRetired, cSession, cTok, cExpired,
                              cRetired, cTokenGen, cUnsaved, wCurTok, wCurSession,
                              wCurExpired, wCurRetired>>
       ELSE \* token.go:254-258: dropUnsaved, adopt stored pair if different, then enter redeem(held, stored)
            LET useTok == IF Break = "noReloadStored" THEN wHeldTok[w] ELSE storeTok
                useExp == IF Break = "noReloadStored" THEN cExpired[p] ELSE storeExpired
                useRet == IF Break = "noReloadStored" THEN cRetired[p] ELSE storeRetired
                diffPair == (storeTok # wHeldTok[w]) \/ (storeExpired # cExpired[p])
            IN
            /\ IF diffPair /\ Break # "noReloadStored"
               THEN ReplaceProc(p, storeSession, storeTok, storeExpired, storeRetired)
               ELSE UNCHANGED <<cSession, cTok, cExpired, cRetired, cTokenGen>>
            /\ wCurTok' = [wCurTok EXCEPT ![w] = useTok]
            /\ wCurSession' = [wCurSession EXCEPT ![w] = storeSession]
            /\ wCurExpired' = [wCurExpired EXCEPT ![w] = useExp]
            /\ wCurRetired' = [wCurRetired EXCEPT ![w] = useRet]
            /\ cUnsaved' = [cUnsaved EXCEPT ![p] = {}]
            /\ wPC' = [wPC EXCEPT ![w] = "redeem_entry"]
            /\ UNCHANGED <<persistedMaxTok, storePresent, storeSession, storeTok,
                           storeExpired, storeInDoubtSince, storeInDoubtFor, storeRetired,
                           fileLock, procRefreshing, wResult, diskFailsLeft>>
    /\ UNCHANGED <<now, srvActiveTok, srvSpent, srvStatus, srvGraceMatch, sentOnWire,
                   procMu, procCrashed, cRefused, wGen, wRefusedTok, wPasses,
                   wHeldTok, wHeldSession, wFirst, wClean, wStartedInDoubt, wSuperseded, wWakeAt,
                   transientsLeft, reloginDone, retireDone, revokeDone, standaloneDelDone,
                   badCrossSessionDelete, badFalseSignOut, badStaleTokenReplay,
                   badPostPastBudget, badRetiredAccepted, badUnmarkedRecover>>

\* refresh.go (redeem): redeem entry checks (!needed, RetiredAt, wasRefused, holdRotation, !budget.open).
RedeemEntry(w) ==
    LET p == ProcOf(w)
        firstStored == EffectiveInDoubtSince
    IN
    /\ wPC[w] = "redeem_entry"
    /\ fileLock = w
    /\ IF ~NeedsRedeem(w)
       THEN \* refresh.go (redeem): !needed(held, current) returns nil before RetiredAt; a retired
            \* stored pair is refused in TxLoadAndCheck, so only break "noStoredRetiredCheck" gets here
            /\ ReleaseAllLocks(w)
            /\ wPC' = [wPC EXCEPT ![w] = "done"]
            /\ wResult' = [wResult EXCEPT ![w] = "ok"]
            /\ badRetiredAccepted' = (badRetiredAccepted \/ wCurRetired[w])
            /\ UNCHANGED <<storePresent, storeSession, storeTok, storeExpired,
                           storeInDoubtSince, storeInDoubtFor, storeRetired,
                           wFirst, wClean, wStartedInDoubt, wSuperseded,
                           badCrossSessionDelete, badFalseSignOut>>
       ELSE IF wCurRetired[w]
       THEN \* refresh.go (redeem): retired sign-in
            /\ ReleaseAllLocks(w)
            /\ wPC' = [wPC EXCEPT ![w] = "done"]
            /\ wResult' = [wResult EXCEPT ![w] = "err_retired"]
            /\ UNCHANGED <<storePresent, storeSession, storeTok, storeExpired,
                           storeInDoubtSince, storeInDoubtFor, storeRetired,
                           wFirst, wClean, wStartedInDoubt, wSuperseded,
                           badCrossSessionDelete, badFalseSignOut, badRetiredAccepted>>
       ELSE IF cRefused[p] # 0 /\ cRefused[p] = wCurTok[w]
       THEN \* refresh.go (redeem): wasRefused -> tx.DeleteIf + errSessionExpired
            /\ DoDeleteIf(wCurTok[w], FALSE, FALSE)
            /\ ReleaseAllLocks(w)
            /\ wPC' = [wPC EXCEPT ![w] = "done"]
            /\ wResult' = [wResult EXCEPT ![w] = "err_not_logged_in"]
            /\ UNCHANGED <<wFirst, wClean, wStartedInDoubt, wSuperseded, badRetiredAccepted>>
       ELSE IF RotationHeld(wCurTok[w])
       THEN \* refresh.go (redeem): a live process holds this token's rotation unsaved -> ErrRotationHeld,
            \* nothing sent and nothing deleted
            /\ ReleaseAllLocks(w)
            /\ wPC' = [wPC EXCEPT ![w] = "done"]
            /\ wResult' = [wResult EXCEPT ![w] = "err_transient"]
            /\ UNCHANGED <<storePresent, storeSession, storeTok, storeExpired,
                           storeInDoubtSince, storeInDoubtFor, storeRetired,
                           wFirst, wClean, wStartedInDoubt, wSuperseded,
                           badCrossSessionDelete, badFalseSignOut, badRetiredAccepted>>
       ELSE IF firstStored # NoMark /\ ~WithinBudget(firstStored)
       THEN \* refresh.go (redeem): stored in-doubt mark already past RefreshBudget -> recoverSignIn
            /\ wFirst' = [wFirst EXCEPT ![w] = firstStored]
            /\ wClean' = [wClean EXCEPT ![w] = FALSE]
            /\ wStartedInDoubt' = [wStartedInDoubt EXCEPT ![w] = TRUE]
            /\ wSuperseded' = [wSuperseded EXCEPT ![w] = FALSE]
            /\ IF Break = "endSignInOnBudget"
               THEN /\ DoDeleteIf(wCurTok[w], FALSE, FALSE)
                    /\ ReleaseAllLocks(w)
                    /\ wPC' = [wPC EXCEPT ![w] = "done"]
                    /\ wResult' = [wResult EXCEPT ![w] = "err_not_logged_in"]
               ELSE /\ wPC' = [wPC EXCEPT ![w] = "recover_mark"]
                    /\ UNCHANGED <<storePresent, storeSession, storeTok, storeExpired,
                                   storeInDoubtSince, storeInDoubtFor, storeRetired,
                                   fileLock, procRefreshing, wResult,
                                   badCrossSessionDelete, badFalseSignOut>>
            /\ UNCHANGED badRetiredAccepted
       ELSE \* refresh.go (redeem): enter retry loop
            /\ wFirst' = [wFirst EXCEPT ![w] = IF firstStored = NoMark THEN now ELSE firstStored]
            /\ wClean' = [wClean EXCEPT ![w] = (firstStored = NoMark)]
            /\ wStartedInDoubt' = [wStartedInDoubt EXCEPT ![w] = (firstStored # NoMark)]
            /\ wSuperseded' = [wSuperseded EXCEPT ![w] = FALSE]
            /\ wPC' = [wPC EXCEPT ![w] = "loop_mark"]
            /\ UNCHANGED <<storePresent, storeSession, storeTok, storeExpired,
                           storeInDoubtSince, storeInDoubtFor, storeRetired,
                           fileLock, procRefreshing, wResult,
                           badCrossSessionDelete, badFalseSignOut, badRetiredAccepted>>
    /\ UNCHANGED <<now, srvActiveTok, srvSpent, srvStatus, srvGraceMatch, sentOnWire,
                   persistedMaxTok, procMu, procCrashed, cSession, cTok, cExpired, cRetired,
                   cTokenGen, cUnsaved, cRefused, wGen, wRefusedTok, wPasses,
                   wHeldTok, wHeldSession, wCurTok, wCurSession, wCurExpired,
                   wCurRetired, wWakeAt, transientsLeft, diskFailsLeft,
                   reloginDone, retireDone, revokeDone, standaloneDelDone,
                   badStaleTokenReplay, badPostPastBudget, badUnmarkedRecover>>

\* refresh.go (redeem): loop top past budget transitions to recoverSignIn (not endSignIn).
LoopPastBudget(w) ==
    /\ wPC[w] = "loop_mark"
    /\ fileLock = w
    /\ ~wClean[w]
    /\ ~WithinBudget(wFirst[w])
    /\ IF Break = "endSignInOnBudget"
       THEN /\ DoDeleteIf(wCurTok[w], FALSE, FALSE)
            /\ ReleaseAllLocks(w)
            /\ wPC' = [wPC EXCEPT ![w] = "done"]
            /\ wResult' = [wResult EXCEPT ![w] = "err_not_logged_in"]
       ELSE /\ wPC' = [wPC EXCEPT ![w] = "recover_mark"]
            /\ UNCHANGED <<storePresent, storeSession, storeTok, storeExpired,
                           storeInDoubtSince, storeInDoubtFor, storeRetired,
                           fileLock, procRefreshing, wResult,
                           badCrossSessionDelete, badFalseSignOut>>
    /\ UNCHANGED <<now, srvActiveTok, srvSpent, srvStatus, srvGraceMatch, sentOnWire,
                   persistedMaxTok, procMu, procCrashed, cSession, cTok, cExpired, cRetired,
                   cTokenGen, cUnsaved, cRefused, wGen, wRefusedTok, wPasses,
                   wHeldTok, wHeldSession, wCurTok, wCurSession, wCurExpired,
                   wCurRetired, wFirst, wClean, wStartedInDoubt, wSuperseded, wWakeAt,
                   transientsLeft, diskFailsLeft, reloginDone, retireDone, revokeDone,
                   standaloneDelDone, badStaleTokenReplay, badPostPastBudget,
                   badRetiredAccepted, badUnmarkedRecover>>

\* refresh.go (sendRefresh, redeem) + token_post.go:27-57: the dial, DNS or TLS setup fails before a connection
\* exists (notSent). The mark is written only once a connection exists (GotConn), so nothing is on
\* disk to clear. (A connection that fails after GotConn but before the body is read is also
\* notSent, but GotConn wrote the mark first, so it follows PostUnspent.)
\* Break "markBeforeConnect" restores the old order: the mark is written before the dial, and
\* PostUnspent models the failed dial with a clear that may fail (AllowSettleFail).
PostNotConnected(w) ==
    /\ wPC[w] = "loop_mark"
    /\ fileLock = w
    /\ Break # "markBeforeConnect"
    /\ (wClean[w] \/ WithinBudget(wFirst[w]))
    /\ transientsLeft > 0
    /\ transientsLeft' = transientsLeft - 1
    /\ IF ~wClean[w]
       THEN IF wStartedInDoubt[w]
            THEN IF RetryWaitOK(wFirst[w])
                 THEN \* refresh.go (redeem): already in doubt inside budget -> pause immediately (no sleep)
                      /\ ReleaseAllLocks(w)
                      /\ wPC' = [wPC EXCEPT ![w] = "done"]
                      /\ wResult' = [wResult EXCEPT ![w] = "err_unavailable"]
                      /\ UNCHANGED <<storePresent, storeSession, storeTok, storeExpired,
                                     storeInDoubtSince, storeInDoubtFor, storeRetired,
                                     wWakeAt, badCrossSessionDelete, badFalseSignOut>>
                 ELSE IF Break = "endSignInOnBudget"
                 THEN /\ DoDeleteIf(wCurTok[w], FALSE, FALSE)
                      /\ ReleaseAllLocks(w)
                      /\ wPC' = [wPC EXCEPT ![w] = "done"]
                      /\ wResult' = [wResult EXCEPT ![w] = "err_not_logged_in"]
                      /\ UNCHANGED wWakeAt
                 ELSE /\ wPC' = [wPC EXCEPT ![w] = "recover_mark"]
                      /\ UNCHANGED <<storePresent, storeSession, storeTok, storeExpired,
                                     storeInDoubtSince, storeInDoubtFor, storeRetired,
                                     fileLock, procRefreshing, wWakeAt, wResult,
                                     badCrossSessionDelete, badFalseSignOut>>
            ELSE IF RetryWaitOK(wFirst[w])
            THEN \* refresh.go (redeem): in doubt during fresh call -> sleep and retry
                 /\ wWakeAt' = [wWakeAt EXCEPT ![w] = now + RetryWaitDur(wFirst[w])]
                 /\ wPC' = [wPC EXCEPT ![w] = "sleeping"]
                 /\ UNCHANGED <<storePresent, storeSession, storeTok, storeExpired,
                                storeInDoubtSince, storeInDoubtFor, storeRetired,
                                fileLock, procRefreshing, wResult,
                                badCrossSessionDelete, badFalseSignOut>>
            ELSE IF Break = "endSignInOnBudget"
            THEN /\ DoDeleteIf(wCurTok[w], FALSE, FALSE)
                 /\ ReleaseAllLocks(w)
                 /\ wPC' = [wPC EXCEPT ![w] = "done"]
                 /\ wResult' = [wResult EXCEPT ![w] = "err_not_logged_in"]
                 /\ UNCHANGED wWakeAt
            ELSE \* refresh.go (redeem): no retry margin left -> recoverSignIn
                 /\ wPC' = [wPC EXCEPT ![w] = "recover_mark"]
                 /\ UNCHANGED <<storePresent, storeSession, storeTok, storeExpired,
                                storeInDoubtSince, storeInDoubtFor, storeRetired,
                                fileLock, procRefreshing, wWakeAt, wResult,
                                badCrossSessionDelete, badFalseSignOut>>
       ELSE \* refresh.go (redeem, settle): settle; a clean refresh wrote no mark, so there is nothing to clear
            /\ ReleaseAllLocks(w)
            /\ wPC' = [wPC EXCEPT ![w] = "done"]
            /\ wResult' = [wResult EXCEPT ![w] = "err_transient"]
            /\ UNCHANGED <<storePresent, storeSession, storeTok, storeExpired,
                           storeInDoubtSince, storeInDoubtFor, storeRetired,
                           wWakeAt, badCrossSessionDelete, badFalseSignOut>>
    /\ UNCHANGED <<now, srvActiveTok, srvSpent, srvStatus, srvGraceMatch, sentOnWire,
                   persistedMaxTok, procMu, procCrashed,
                   cSession, cTok, cExpired, cRetired, cTokenGen, cUnsaved, cRefused,
                   wGen, wRefusedTok, wPasses, wHeldTok, wHeldSession,
                   wCurTok, wCurSession, wCurExpired, wCurRetired, wFirst, wClean,
                   wStartedInDoubt, wSuperseded, diskFailsLeft, reloginDone, retireDone,
                   revokeDone, standaloneDelDone,
                   badStaleTokenReplay, badPostPastBudget, badRetiredAccepted,
                   badUnmarkedRecover>>

\* refresh.go (sendRefresh, markInDoubt) + token_post.go:29-36: once connected (GotConn), persist
\* RefreshInDoubtSince + RefreshInDoubtFor before the body (the token) is written.
LoopMark(w) ==
    /\ wPC[w] = "loop_mark"
    /\ fileLock = w
    /\ (wClean[w] \/ WithinBudget(wFirst[w]))
    /\ storePresent
    /\ storeSession = wCurSession[w]
    /\ storeInDoubtSince' = wFirst[w]
    /\ storeInDoubtFor' = wCurTok[w]
    /\ wPC' = [wPC EXCEPT ![w] = "post_token"]
    /\ UNCHANGED <<now, srvActiveTok, srvSpent, srvStatus, srvGraceMatch, sentOnWire,
                   persistedMaxTok, storePresent, storeSession, storeTok, storeExpired,
                   storeRetired, fileLock, procRefreshing, procMu, procCrashed,
                   cSession, cTok, cExpired, cRetired, cTokenGen, cUnsaved, cRefused,
                   wGen, wRefusedTok, wPasses, wHeldTok, wHeldSession,
                   wCurTok, wCurSession, wCurExpired, wCurRetired, wFirst, wClean,
                   wStartedInDoubt, wSuperseded, wWakeAt, wResult, transientsLeft,
                   diskFailsLeft, reloginDone, retireDone, revokeDone, standaloneDelDone,
                   badCrossSessionDelete, badFalseSignOut, badStaleTokenReplay,
                   badPostPastBudget, badRetiredAccepted, badUnmarkedRecover>>

\* Helper: check replay and budget invariants when a token actually goes on /v1/auth/user/token.
CheckWireSend(w) ==
    LET p == ProcOf(w)
        tok == wCurTok[w]
    IN
    /\ sentOnWire' = sentOnWire \cup {tok}
    /\ badStaleTokenReplay' = (badStaleTokenReplay \/ (tok < persistedMaxTok) \/ (cRefused[p] = tok))
    /\ badPostPastBudget' = (badPostPastBudget \/ ~WithinBudget(wFirst[w]))
    /\ UNCHANGED badUnmarkedRecover

\* Helper: check invariants when a token goes on /v1/auth/user/token/recover.
CheckRecoverWireSend(w) ==
    LET p == ProcOf(w)
        tok == wCurTok[w]
        unmarked == storePresent /\ storeSession = wCurSession[w] /\ storeTok = tok /\ storeInDoubtSince # SpentLongAgo
    IN
    /\ sentOnWire' = sentOnWire \cup {tok}
    /\ badStaleTokenReplay' = (badStaleTokenReplay \/ (tok < persistedMaxTok) \/ (cRefused[p] = tok))
    /\ badPostPastBudget' = (badPostPastBudget \/ (Break = "recoverToOldRoute" /\ ~WithinBudget(wFirst[w])))
    /\ badUnmarkedRecover' = (badUnmarkedRecover \/ unmarked)

\* token_post.go:51-52,80-114 + refresh.go (redeem): sendGuard holds back send when past budget.
PostHeldBackPastBudget(w) ==
    /\ wPC[w] = "post_token"
    /\ fileLock = w
    /\ ~WithinBudget(wFirst[w])
    /\ Break # "noSendGuard"
    /\ IF ~wClean[w]
       THEN \* refresh.go (redeem): !clean && errPastBudget -> recoverSignIn
            IF Break = "endSignInOnBudget"
            THEN /\ DoDeleteIf(wCurTok[w], FALSE, FALSE)
                 /\ ReleaseAllLocks(w)
                 /\ wPC' = [wPC EXCEPT ![w] = "done"]
                 /\ wResult' = [wResult EXCEPT ![w] = "err_not_logged_in"]
            ELSE /\ wPC' = [wPC EXCEPT ![w] = "recover_mark"]
                 /\ UNCHANGED <<storePresent, storeSession, storeTok, storeExpired,
                                storeInDoubtSince, storeInDoubtFor, storeRetired,
                                fileLock, procRefreshing, wResult,
                                badCrossSessionDelete, badFalseSignOut>>
       ELSE \* clean && errPastBudget -> settle (clears mark if clean)
            /\ IF Break = "noCleanResetOnUnspent"
               THEN UNCHANGED <<storeInDoubtSince, storeInDoubtFor>>
               ELSE /\ storeInDoubtSince' = NoMark
                    /\ storeInDoubtFor' = 0
            /\ ReleaseAllLocks(w)
            /\ wPC' = [wPC EXCEPT ![w] = "done"]
            /\ wResult' = [wResult EXCEPT ![w] = "err_transient"]
            /\ UNCHANGED <<storePresent, storeSession, storeTok, storeExpired, storeRetired,
                           badCrossSessionDelete, badFalseSignOut>>
    /\ UNCHANGED <<now, srvActiveTok, srvSpent, srvStatus, srvGraceMatch, sentOnWire,
                   persistedMaxTok, procMu, procCrashed, cSession, cTok, cExpired, cRetired,
                   cTokenGen, cUnsaved, cRefused, wGen, wRefusedTok, wPasses,
                   wHeldTok, wHeldSession, wCurTok, wCurSession, wCurExpired,
                   wCurRetired, wFirst, wClean, wStartedInDoubt, wSuperseded, wWakeAt,
                   transientsLeft, diskFailsLeft, reloginDone, retireDone, revokeDone,
                   standaloneDelDone, badStaleTokenReplay, badPostPastBudget,
                   badRetiredAccepted, badUnmarkedRecover>>

\* refresh.go (redeem) + token.go:262-276,278-324: server answers 200 OK (rotates active token
\* or returns grace-cached rotation), keepRotation updates RAM + attempts c.save.
PostRotated(w) ==
    LET p == ProcOf(w)
        tok == wCurTok[w]
        canSend == WithinBudget(wFirst[w]) \/ Break = "noSendGuard"
        isFreshRotate == srvStatus = "active" /\ tok = srvActiveTok /\ tok < MaxTok
        isGraceReply  == srvStatus = "active" /\ tok = srvGraceMatch /\ srvGraceMatch # 0
        newTok == IF isFreshRotate THEN tok + 1 ELSE srvActiveTok
    IN
    /\ wPC[w] = "post_token"
    /\ fileLock = w
    /\ canSend
    /\ (isFreshRotate \/ isGraceReply)
    /\ CheckWireSend(w)
    /\ srvActiveTok' = newTok
    /\ srvSpent' = IF isFreshRotate THEN srvSpent \cup {tok} ELSE srvSpent
    /\ srvGraceMatch' = 0
    /\ ReplaceProc(p, "s1", newTok, FALSE, FALSE)
    /\ \/ \* c.save succeeds (token.go:286-290)
          /\ storeTok' = newTok
          /\ storeExpired' = FALSE
          /\ storeInDoubtSince' = NoMark
          /\ storeInDoubtFor' = 0
          /\ persistedMaxTok' = IF newTok > persistedMaxTok THEN newTok ELSE persistedMaxTok
          /\ cUnsaved' = [cUnsaved EXCEPT ![p] = {}]
          /\ ReleaseAllLocks(w)
          /\ wPC' = [wPC EXCEPT ![w] = "done"]
          /\ wResult' = [wResult EXCEPT ![w] = "ok"]
          /\ UNCHANGED diskFailsLeft
       \/ \* c.save fails (token.go:272-274,291-295): RAM has newTok, c.unsaved gains tok, disk keeps old tok + RefreshInDoubtSince!
          /\ AllowSaveFail
          /\ diskFailsLeft > 0
          /\ diskFailsLeft' = diskFailsLeft - 1
          /\ cUnsaved' = [cUnsaved EXCEPT ![p] = @ \cup {tok}]
          /\ ReleaseAllLocks(w)
          /\ wPC' = [wPC EXCEPT ![w] = "done"]
          /\ wResult' = [wResult EXCEPT ![w] = "err_save"]
          /\ UNCHANGED <<storeTok, storeExpired, storeInDoubtSince, storeInDoubtFor, persistedMaxTok>>
    /\ UNCHANGED <<now, srvStatus, storePresent, storeSession, storeRetired,
                   procMu, procCrashed, cRefused, wGen, wRefusedTok, wPasses,
                   wHeldTok, wHeldSession, wCurTok, wCurSession, wCurExpired,
                   wCurRetired, wFirst, wClean, wStartedInDoubt, wSuperseded, wWakeAt,
                   transientsLeft, reloginDone, retireDone, revokeDone, standaloneDelDone,
                   badCrossSessionDelete, badFalseSignOut, badRetiredAccepted>>

\* refresh.go (redeem): server answers 409 REFRESH_SUPERSEDED (spent token in grace mode,
\* or transient conflict). Adopts stored pair if newer, retries once, else pauses (keeps sign-in).
PostSuperseded(w) ==
    LET p == ProcOf(w)
        tok == wCurTok[w]
        canSend == WithinBudget(wFirst[w]) \/ Break = "noSendGuard"
        isSpent == srvStatus = "active" /\ tok \in srvSpent /\ tok # srvGraceMatch /\ ServerReuseMode = "grace"
        isTransient409 == srvStatus = "active" /\ tok = srvActiveTok /\ (transientsLeft > 0 \/ Break = "noSupersededCap")
    IN
    /\ wPC[w] = "post_token"
    /\ fileLock = w
    /\ canSend
    /\ (isSpent \/ isTransient409)
    /\ CheckWireSend(w)
    /\ transientsLeft' = IF isSpent \/ Break = "noSupersededCap" THEN transientsLeft ELSE transientsLeft - 1
    /\ IF storePresent /\ storeSession = wCurSession[w] /\ storeTok # tok
       THEN \* refresh.go (redeem): winner persisted a newer pair -> adopt & return nil
            /\ ReplaceProc(p, storeSession, storeTok, storeExpired, storeRetired)
            /\ ReleaseAllLocks(w)
            /\ wPC' = [wPC EXCEPT ![w] = "done"]
            /\ wResult' = [wResult EXCEPT ![w] = "ok"]
            /\ UNCHANGED <<storePresent, storeSession, storeTok, storeExpired,
                           storeInDoubtSince, storeInDoubtFor, storeRetired,
                           wClean, wSuperseded, badCrossSessionDelete, badFalseSignOut>>
       ELSE IF wSuperseded[w] /\ Break # "noSupersededCap"
       THEN \* refresh.go (redeem): second 409 -> pauseRenewal (keeps sign-in and mark)
            /\ ReleaseAllLocks(w)
            /\ wPC' = [wPC EXCEPT ![w] = "done"]
            /\ wResult' = [wResult EXCEPT ![w] = "err_unavailable"]
            /\ wClean' = [wClean EXCEPT ![w] = FALSE]
            /\ UNCHANGED <<storePresent, storeSession, storeTok, storeExpired,
                           storeInDoubtSince, storeInDoubtFor, storeRetired,
                           cSession, cTok, cExpired, cRetired, cTokenGen, wSuperseded,
                           badCrossSessionDelete, badFalseSignOut>>
       ELSE \/ \* first 409 -> set clean=false, superseded=true, loop back (now may pass first: a
               \* Retry-After that fits the budget is slept out)
               /\ wClean' = [wClean EXCEPT ![w] = FALSE]
               /\ wSuperseded' = [wSuperseded EXCEPT ![w] = TRUE]
               /\ wPC' = [wPC EXCEPT ![w] = "loop_mark"]
               /\ UNCHANGED <<storePresent, storeSession, storeTok, storeExpired,
                              storeInDoubtSince, storeInDoubtFor, storeRetired,
                              fileLock, procRefreshing, cSession, cTok, cExpired, cRetired,
                              cTokenGen, wResult, badCrossSessionDelete, badFalseSignOut>>
            \/ \* first 409 whose Retry-After outlasts the budget -> markInDoubt(spentLongAgo) and
               \* pauseRenewal; a mark that cannot be written ends like the second 409 above
               /\ wClean' = [wClean EXCEPT ![w] = FALSE]
               /\ wSuperseded' = [wSuperseded EXCEPT ![w] = TRUE]
               /\ IF storePresent /\ storeSession = wCurSession[w] /\ storeTok = tok
                  THEN /\ storeInDoubtSince' = SpentLongAgo
                       /\ storeInDoubtFor' = tok
                  ELSE UNCHANGED <<storeInDoubtSince, storeInDoubtFor>>
               /\ ReleaseAllLocks(w)
               /\ wPC' = [wPC EXCEPT ![w] = "done"]
               /\ wResult' = [wResult EXCEPT ![w] = "err_unavailable"]
               /\ UNCHANGED <<storePresent, storeSession, storeTok, storeExpired, storeRetired,
                              cSession, cTok, cExpired, cRetired, cTokenGen,
                              badCrossSessionDelete, badFalseSignOut>>
    /\ UNCHANGED <<now, srvActiveTok, srvSpent, srvStatus, srvGraceMatch, persistedMaxTok,
                   procMu, procCrashed, cUnsaved, cRefused, wGen, wRefusedTok, wPasses,
                   wHeldTok, wHeldSession, wCurTok, wCurSession, wCurExpired,
                   wCurRetired, wFirst, wStartedInDoubt, wWakeAt, diskFailsLeft,
                   reloginDone, retireDone, revokeDone, standaloneDelDone,
                   badRetiredAccepted>>

\* refresh.go (redeem, refreshBudget): 5xx / 408 / dropped reply after connect (refreshInDoubt).
PostInDoubt(w) ==
    LET tok == wCurTok[w]
        canSend == WithinBudget(wFirst[w]) \/ Break = "noSendGuard"
    IN
    /\ wPC[w] = "post_token"
    /\ fileLock = w
    /\ canSend
    /\ srvStatus = "active"
    /\ tok = srvActiveTok
    /\ transientsLeft > 0
    /\ CheckWireSend(w)
    /\ transientsLeft' = transientsLeft - 1
    /\ \/ \* 503 before rotation: server did not rotate
          UNCHANGED <<srvActiveTok, srvSpent, srvGraceMatch>>
       \/ \* Lost reply after server rotated: server rotated tok->tok+1 and caches grace reply
          /\ tok < MaxTok
          /\ srvActiveTok' = tok + 1
          /\ srvSpent' = srvSpent \cup {tok}
          /\ srvGraceMatch' = tok
    /\ wClean' = [wClean EXCEPT ![w] = FALSE]
    /\ IF wStartedInDoubt[w]
       THEN IF RetryWaitOK(wFirst[w])
            THEN \* refresh.go (redeem): already in doubt inside budget -> pause immediately (no sleep)
                 /\ ReleaseAllLocks(w)
                 /\ wPC' = [wPC EXCEPT ![w] = "done"]
                 /\ wResult' = [wResult EXCEPT ![w] = "err_unavailable"]
                 /\ UNCHANGED <<storePresent, storeSession, storeTok, storeExpired,
                                storeInDoubtSince, storeInDoubtFor, storeRetired,
                                wWakeAt, badCrossSessionDelete, badFalseSignOut>>
            ELSE IF Break = "endSignInOnBudget"
            THEN /\ DoDeleteIf(tok, FALSE, TRUE)
                 /\ ReleaseAllLocks(w)
                 /\ wPC' = [wPC EXCEPT ![w] = "done"]
                 /\ wResult' = [wResult EXCEPT ![w] = "err_not_logged_in"]
                 /\ UNCHANGED wWakeAt
            ELSE \* refresh.go (redeem): no margin left -> recoverSignIn
                 /\ wPC' = [wPC EXCEPT ![w] = "recover_mark"]
                 /\ UNCHANGED <<storePresent, storeSession, storeTok, storeExpired,
                                storeInDoubtSince, storeInDoubtFor, storeRetired,
                                fileLock, procRefreshing, wWakeAt, wResult,
                                badCrossSessionDelete, badFalseSignOut>>
       ELSE IF RetryWaitOK(wFirst[w])
       THEN \* refresh.go (redeem): fresh call sleeps and retries inside budget
            /\ wWakeAt' = [wWakeAt EXCEPT ![w] = now + RetryWaitDur(wFirst[w])]
            /\ wPC' = [wPC EXCEPT ![w] = "sleeping"]
            /\ UNCHANGED <<storePresent, storeSession, storeTok, storeExpired,
                           storeInDoubtSince, storeInDoubtFor, storeRetired,
                           fileLock, procRefreshing, wResult,
                           badCrossSessionDelete, badFalseSignOut>>
       ELSE IF Break = "endSignInOnBudget"
       THEN /\ DoDeleteIf(tok, FALSE, TRUE)
            /\ ReleaseAllLocks(w)
            /\ wPC' = [wPC EXCEPT ![w] = "done"]
            /\ wResult' = [wResult EXCEPT ![w] = "err_not_logged_in"]
            /\ UNCHANGED wWakeAt
       ELSE \* refresh.go (redeem): no retry margin left -> recoverSignIn
            /\ wPC' = [wPC EXCEPT ![w] = "recover_mark"]
            /\ UNCHANGED <<storePresent, storeSession, storeTok, storeExpired,
                           storeInDoubtSince, storeInDoubtFor, storeRetired,
                           fileLock, procRefreshing, wWakeAt, wResult,
                           badCrossSessionDelete, badFalseSignOut>>
    /\ UNCHANGED <<now, srvStatus, persistedMaxTok, procMu, procCrashed,
                   cSession, cTok, cExpired, cRetired, cTokenGen, cUnsaved, cRefused,
                   wGen, wRefusedTok, wPasses, wHeldTok, wHeldSession,
                   wCurTok, wCurSession, wCurExpired, wCurRetired, wFirst,
                   wStartedInDoubt, wSuperseded, diskFailsLeft, reloginDone, retireDone,
                   revokeDone, standaloneDelDone, badRetiredAccepted>>

\* refresh.go (redeem, settle) + token_post.go:53-54,67-68: bare401 or 429 after connecting, or a
\* connection that failed before the body started (refreshUnspent: the server never rotated).
\* Under Break "markBeforeConnect" this is also the pre-connect failure (notSent), which then
\* follows a mark that settle must clear.
PostUnspent(w) ==
    LET canSend == WithinBudget(wFirst[w]) \/ Break = "noSendGuard"
    IN
    /\ wPC[w] = "post_token"
    /\ fileLock = w
    /\ canSend
    /\ transientsLeft > 0
    /\ transientsLeft' = transientsLeft - 1
    /\ IF ~wClean[w]
       THEN IF wStartedInDoubt[w]
            THEN IF RetryWaitOK(wFirst[w])
                 THEN \* refresh.go (redeem): already in doubt inside budget -> pause immediately
                      /\ ReleaseAllLocks(w)
                      /\ wPC' = [wPC EXCEPT ![w] = "done"]
                      /\ wResult' = [wResult EXCEPT ![w] = "err_unavailable"]
                      /\ UNCHANGED <<storePresent, storeSession, storeTok, storeExpired,
                                     storeInDoubtSince, storeInDoubtFor, storeRetired,
                                     wWakeAt, diskFailsLeft, badCrossSessionDelete, badFalseSignOut>>
                 ELSE IF Break = "endSignInOnBudget"
                 THEN /\ DoDeleteIf(wCurTok[w], FALSE, FALSE)
                      /\ ReleaseAllLocks(w)
                      /\ wPC' = [wPC EXCEPT ![w] = "done"]
                      /\ wResult' = [wResult EXCEPT ![w] = "err_not_logged_in"]
                      /\ UNCHANGED <<wWakeAt, diskFailsLeft>>
                 ELSE /\ wPC' = [wPC EXCEPT ![w] = "recover_mark"]
                      /\ UNCHANGED <<storePresent, storeSession, storeTok, storeExpired,
                                     storeInDoubtSince, storeInDoubtFor, storeRetired,
                                     fileLock, procRefreshing, wWakeAt, wResult, diskFailsLeft,
                                     badCrossSessionDelete, badFalseSignOut>>
            ELSE IF RetryWaitOK(wFirst[w])
            THEN \* refresh.go (redeem): already in doubt + retryable -> sleep and retry
                 /\ wWakeAt' = [wWakeAt EXCEPT ![w] = now + RetryWaitDur(wFirst[w])]
                 /\ wPC' = [wPC EXCEPT ![w] = "sleeping"]
                 /\ UNCHANGED <<storePresent, storeSession, storeTok, storeExpired,
                                storeInDoubtSince, storeInDoubtFor, storeRetired,
                                fileLock, procRefreshing, wResult, diskFailsLeft,
                                badCrossSessionDelete, badFalseSignOut>>
            ELSE IF Break = "endSignInOnBudget"
            THEN /\ DoDeleteIf(wCurTok[w], FALSE, FALSE)
                 /\ ReleaseAllLocks(w)
                 /\ wPC' = [wPC EXCEPT ![w] = "done"]
                 /\ wResult' = [wResult EXCEPT ![w] = "err_not_logged_in"]
                 /\ UNCHANGED <<wWakeAt, diskFailsLeft>>
            ELSE \* refresh.go (redeem): no retry margin left -> recoverSignIn
                 /\ wPC' = [wPC EXCEPT ![w] = "recover_mark"]
                 /\ UNCHANGED <<storePresent, storeSession, storeTok, storeExpired,
                                storeInDoubtSince, storeInDoubtFor, storeRetired,
                                fileLock, procRefreshing, wWakeAt, wResult, diskFailsLeft,
                                badCrossSessionDelete, badFalseSignOut>>
       ELSE \* refresh.go (redeem, settle): clean -> settle(tx, current, TRUE, err)
            /\ \/ \* markInDoubt(zero) succeeds (normal path)
                  /\ Break # "noCleanResetOnUnspent"
                  /\ storeInDoubtSince' = NoMark
                  /\ storeInDoubtFor' = 0
                  /\ UNCHANGED diskFailsLeft
               \/ \* settle fails to clear the mark (reported, refresh.go (settle)) or break removes clear
                  /\ \/ Break = "noCleanResetOnUnspent"
                     \/ /\ diskFailsLeft > 0
                        /\ \/ AllowSettleFail /\ Break = "markBeforeConnect"
                           \/ AllowUnconsumedClearFail
                  /\ diskFailsLeft' = IF Break = "noCleanResetOnUnspent" THEN diskFailsLeft ELSE diskFailsLeft - 1
                  /\ UNCHANGED <<storeInDoubtSince, storeInDoubtFor>>
            /\ ReleaseAllLocks(w)
            /\ wPC' = [wPC EXCEPT ![w] = "done"]
            /\ wResult' = [wResult EXCEPT ![w] = "err_transient"]
            /\ UNCHANGED <<storePresent, storeSession, storeTok, storeExpired, storeRetired,
                           wWakeAt, badCrossSessionDelete, badFalseSignOut>>
    /\ UNCHANGED <<now, srvActiveTok, srvSpent, srvStatus, srvGraceMatch, sentOnWire,
                   persistedMaxTok, procMu, procCrashed, cSession, cTok, cExpired, cRetired,
                   cTokenGen, cUnsaved, cRefused, wGen, wRefusedTok, wPasses,
                   wHeldTok, wHeldSession, wCurTok, wCurSession, wCurExpired,
                   wCurRetired, wFirst, wClean, wStartedInDoubt, wSuperseded,
                   reloginDone, retireDone, revokeDone, standaloneDelDone,
                   badStaleTokenReplay, badPostPastBudget, badRetiredAccepted,
                   badUnmarkedRecover>>

\* refresh.go (redeem): server answers SIGN_IN_RETIRED -> c.retireHeld + tx.MarkRetired + settle.
PostRetired(w) ==
    LET p == ProcOf(w)
        canSend == WithinBudget(wFirst[w]) \/ Break = "noSendGuard"
    IN
    /\ wPC[w] = "post_token"
    /\ fileLock = w
    /\ canSend
    /\ srvStatus = "retired"
    /\ CheckWireSend(w)
    /\ cRetired' = [cRetired EXCEPT ![p] = TRUE]
    /\ IF Break = "reentrantMarkRetired"
       THEN \* Vacuity break: calling auth.MarkRetired (acquiring flock while holding flock) deadlocks!
            /\ wPC' = [wPC EXCEPT ![w] = "deadlocked_retire"]
            /\ UNCHANGED <<storeRetired, storeInDoubtSince, storeInDoubtFor,
                           fileLock, procRefreshing, wResult>>
       ELSE /\ storeRetired' = IF storePresent /\ storeSession = wCurSession[w] THEN TRUE ELSE storeRetired
            /\ IF wClean[w]
               THEN /\ storeInDoubtSince' = NoMark
                    /\ storeInDoubtFor' = 0
               ELSE UNCHANGED <<storeInDoubtSince, storeInDoubtFor>>
            /\ ReleaseAllLocks(w)
            /\ wPC' = [wPC EXCEPT ![w] = "done"]
            /\ wResult' = [wResult EXCEPT ![w] = "err_retired"]
    /\ UNCHANGED <<now, srvActiveTok, srvSpent, srvStatus, srvGraceMatch, persistedMaxTok,
                   storePresent, storeSession, storeTok, storeExpired,
                   procMu, procCrashed, cSession, cTok, cExpired, cTokenGen, cUnsaved,
                   cRefused, wGen, wRefusedTok, wPasses, wHeldTok, wHeldSession,
                   wCurTok, wCurSession, wCurExpired, wCurRetired, wFirst, wClean,
                   wStartedInDoubt, wSuperseded, wWakeAt, transientsLeft, diskFailsLeft,
                   reloginDone, retireDone, revokeDone, standaloneDelDone,
                   badCrossSessionDelete, badFalseSignOut, badRetiredAccepted>>

\* refresh.go (redeem): server answers 401 UNAUTHENTICATED (revoked session, or strict reuse revocation).
PostOver(w) ==
    LET p == ProcOf(w)
        tok == wCurTok[w]
        canSend == WithinBudget(wFirst[w]) \/ Break = "noSendGuard"
        reuseRevoke == srvStatus = "active" /\ tok \in srvSpent /\ tok # srvGraceMatch /\ ServerReuseMode = "strict"
    IN
    /\ wPC[w] = "post_token"
    /\ fileLock = w
    /\ canSend
    /\ (srvStatus = "revoked" \/ reuseRevoke)
    /\ CheckWireSend(w)
    /\ srvStatus' = "revoked"
    /\ cRefused' = [cRefused EXCEPT ![p] = tok]
    /\ DoDeleteIf(tok, FALSE, TRUE)
    /\ ReleaseAllLocks(w)
    /\ wPC' = [wPC EXCEPT ![w] = "done"]
    /\ wResult' = [wResult EXCEPT ![w] = "err_not_logged_in"]
    /\ UNCHANGED <<now, srvActiveTok, srvSpent, srvGraceMatch, persistedMaxTok,
                   procMu, procCrashed, cSession, cTok, cExpired, cRetired, cTokenGen,
                   cUnsaved, wGen, wRefusedTok, wPasses, wHeldTok, wHeldSession,
                   wCurTok, wCurSession, wCurExpired, wCurRetired, wFirst, wClean,
                   wStartedInDoubt, wSuperseded, wWakeAt, transientsLeft, diskFailsLeft,
                   reloginDone, retireDone, revokeDone, standaloneDelDone,
                   badRetiredAccepted>>

\* recover.go:29-39: recoverSignIn adopts a newer stored pair if present, else persists
\* spentLongAgo before calling /v1/auth/user/token/recover (a failed mark sends nothing).
RecoverMark(w) ==
    LET p == ProcOf(w)
        tok == wCurTok[w]
    IN
    /\ wPC[w] = "recover_mark"
    /\ fileLock = w
    /\ IF storePresent /\ storeSession = wCurSession[w] /\ storeTok # tok
       THEN \* recover.go:30-32: adoptStored -> another process already rotated
            /\ ReplaceProc(p, storeSession, storeTok, storeExpired, storeRetired)
            /\ ReleaseAllLocks(w)
            /\ wPC' = [wPC EXCEPT ![w] = "done"]
            /\ wResult' = [wResult EXCEPT ![w] = "ok"]
            /\ UNCHANGED <<storeInDoubtSince, storeInDoubtFor, diskFailsLeft>>
       ELSE \/ \* recover.go:33: markInDoubt(tx, current, spentLongAgo) succeeds (skipped under break)
               /\ IF Break = "noRecoverMarkBeforeSend" \/ ~(storePresent /\ storeSession = wCurSession[w] /\ storeTok = tok)
                  THEN UNCHANGED <<storeInDoubtSince, storeInDoubtFor>>
                  ELSE /\ storeInDoubtSince' = SpentLongAgo
                       /\ storeInDoubtFor' = tok
               /\ wPC' = [wPC EXCEPT ![w] = "post_recover"]
               /\ UNCHANGED <<fileLock, procRefreshing, cSession, cTok, cExpired, cRetired,
                              cTokenGen, wResult, diskFailsLeft>>
            \/ \* recover.go:34-36: markInDoubt fails on disk -> pauseRenewal, send nothing
               /\ AllowSaveFail
               /\ diskFailsLeft > 0
               /\ storePresent /\ storeSession = wCurSession[w] /\ storeTok = tok
               /\ storeInDoubtSince # SpentLongAgo
               /\ Break # "noRecoverMarkBeforeSend"
               /\ diskFailsLeft' = diskFailsLeft - 1
               /\ ReleaseAllLocks(w)
               /\ wPC' = [wPC EXCEPT ![w] = "done"]
               /\ wResult' = [wResult EXCEPT ![w] = "err_unavailable"]
               /\ UNCHANGED <<storeInDoubtSince, storeInDoubtFor, cSession, cTok, cExpired, cRetired, cTokenGen>>
    /\ UNCHANGED <<now, srvActiveTok, srvSpent, srvStatus, srvGraceMatch, sentOnWire,
                   persistedMaxTok, storePresent, storeSession, storeTok, storeExpired,
                   storeRetired, procMu, procCrashed, cUnsaved, cRefused, wGen,
                   wRefusedTok, wPasses, wHeldTok, wHeldSession, wCurTok, wCurSession,
                   wCurExpired, wCurRetired, wFirst, wClean, wStartedInDoubt, wSuperseded,
                   wWakeAt, transientsLeft, reloginDone, retireDone, revokeDone,
                   standaloneDelDone, badCrossSessionDelete, badFalseSignOut,
                   badStaleTokenReplay, badPostPastBudget, badRetiredAccepted,
                   badUnmarkedRecover>>

\* recover.go:40-44: /v1/auth/user/token/recover answers 200 OK (active token or grace match).
PostRecoverRotated(w) ==
    LET p == ProcOf(w)
        tok == wCurTok[w]
        isFreshRotate == srvStatus = "active" /\ tok = srvActiveTok /\ tok < MaxTok
        isGraceReply  == srvStatus = "active" /\ tok = srvGraceMatch /\ srvGraceMatch # 0
        newTok == IF isFreshRotate THEN tok + 1 ELSE srvActiveTok
    IN
    /\ wPC[w] = "post_recover"
    /\ fileLock = w
    /\ (isFreshRotate \/ isGraceReply)
    /\ CheckRecoverWireSend(w)
    /\ srvActiveTok' = newTok
    /\ srvSpent' = IF isFreshRotate THEN srvSpent \cup {tok} ELSE srvSpent
    /\ srvGraceMatch' = 0
    /\ ReplaceProc(p, "s1", newTok, FALSE, FALSE)
    /\ \/ \* c.save succeeds
          /\ storeTok' = newTok
          /\ storeExpired' = FALSE
          /\ storeInDoubtSince' = NoMark
          /\ storeInDoubtFor' = 0
          /\ persistedMaxTok' = IF newTok > persistedMaxTok THEN newTok ELSE persistedMaxTok
          /\ cUnsaved' = [cUnsaved EXCEPT ![p] = {}]
          /\ ReleaseAllLocks(w)
          /\ wPC' = [wPC EXCEPT ![w] = "done"]
          /\ wResult' = [wResult EXCEPT ![w] = "ok"]
          /\ UNCHANGED diskFailsLeft
       \/ \* c.save fails: RAM has newTok, c.unsaved gains tok, disk keeps old tok + spentLongAgo
          /\ AllowSaveFail
          /\ diskFailsLeft > 0
          /\ diskFailsLeft' = diskFailsLeft - 1
          /\ cUnsaved' = [cUnsaved EXCEPT ![p] = @ \cup {tok}]
          /\ ReleaseAllLocks(w)
          /\ wPC' = [wPC EXCEPT ![w] = "done"]
          /\ wResult' = [wResult EXCEPT ![w] = "err_save"]
          /\ UNCHANGED <<storeTok, storeExpired, storeInDoubtSince, storeInDoubtFor, persistedMaxTok>>
    /\ UNCHANGED <<now, srvStatus, storePresent, storeSession, storeRetired,
                   procMu, procCrashed, cRefused, wGen, wRefusedTok, wPasses,
                   wHeldTok, wHeldSession, wCurTok, wCurSession, wCurExpired,
                   wCurRetired, wFirst, wClean, wStartedInDoubt, wSuperseded, wWakeAt,
                   transientsLeft, reloginDone, retireDone, revokeDone, standaloneDelDone,
                   badCrossSessionDelete, badFalseSignOut, badRetiredAccepted>>

\* recover.go:45-48,67-73: /v1/auth/user/token/recover answers 401 SESSION_ENDED -> endSignIn.
PostRecoverOver(w) ==
    LET p == ProcOf(w)
        tok == wCurTok[w]
        nonGraceSpent == srvStatus = "active" /\ tok \in srvSpent /\ tok # srvGraceMatch
    IN
    /\ wPC[w] = "post_recover"
    /\ fileLock = w
    /\ (srvStatus = "revoked" \/ nonGraceSpent)
    /\ CheckRecoverWireSend(w)
    /\ srvStatus' = "revoked"
    /\ cRefused' = [cRefused EXCEPT ![p] = tok]
    /\ DoDeleteIf(tok, FALSE, TRUE)
    /\ ReleaseAllLocks(w)
    /\ wPC' = [wPC EXCEPT ![w] = "done"]
    /\ wResult' = [wResult EXCEPT ![w] = "err_not_logged_in"]
    /\ UNCHANGED <<now, srvActiveTok, srvSpent, srvGraceMatch, persistedMaxTok,
                   procMu, procCrashed, cSession, cTok, cExpired, cRetired, cTokenGen,
                   cUnsaved, wGen, wRefusedTok, wPasses, wHeldTok, wHeldSession,
                   wCurTok, wCurSession, wCurExpired, wCurRetired, wFirst, wClean,
                   wStartedInDoubt, wSuperseded, wWakeAt, transientsLeft, diskFailsLeft,
                   reloginDone, retireDone, revokeDone, standaloneDelDone,
                   badRetiredAccepted>>

\* recover.go:49-52,75-86: any other /v1/auth/user/token/recover outcome (older server 401/404,
\* 409, 429, 5xx, reset, lost reply, or SIGN_IN_RETIRED) adopts a newer stored pair if present
\* else keeps the sign-in marked spentLongAgo and pauses renewal.
PostRecoverUnavailable(w) ==
    LET p == ProcOf(w)
        tok == wCurTok[w]
    IN
    /\ wPC[w] = "post_recover"
    /\ fileLock = w
    /\ (srvStatus = "retired" \/ transientsLeft > 0)
    /\ CheckRecoverWireSend(w)
    /\ transientsLeft' = IF srvStatus = "retired" THEN transientsLeft ELSE transientsLeft - 1
    /\ \/ \* Older server 401/404, 429, 503, reset, retired: server did not rotate
          UNCHANGED <<srvActiveTok, srvSpent, srvGraceMatch>>
       \/ \* Lost reply after /token/recover rotated active tok -> tok+1 (still recoverable)
          /\ srvStatus = "active"
          /\ tok = srvActiveTok
          /\ tok < MaxTok
          /\ srvActiveTok' = tok + 1
          /\ srvSpent' = srvSpent \cup {tok}
          /\ srvGraceMatch' = tok
    /\ IF Break = "endOnAnyRecover401" /\ srvStatus = "active"
       THEN \* Vacuity break: ending sign-in on older-server/bare 401 without SESSION_ENDED
            /\ cRefused' = [cRefused EXCEPT ![p] = tok]
            /\ DoDeleteIf(tok, FALSE, TRUE)
            /\ ReleaseAllLocks(w)
            /\ wPC' = [wPC EXCEPT ![w] = "done"]
            /\ wResult' = [wResult EXCEPT ![w] = "err_not_logged_in"]
            /\ UNCHANGED <<cSession, cTok, cExpired, cRetired, cTokenGen>>
       ELSE IF storePresent /\ storeSession = wCurSession[w] /\ storeTok # tok
       THEN \* recover.go:49-51: adoptStored after losing a race
            /\ ReplaceProc(p, storeSession, storeTok, storeExpired, storeRetired)
            /\ ReleaseAllLocks(w)
            /\ wPC' = [wPC EXCEPT ![w] = "done"]
            /\ wResult' = [wResult EXCEPT ![w] = "ok"]
            /\ UNCHANGED <<storePresent, storeSession, storeTok, storeExpired,
                           storeInDoubtSince, storeInDoubtFor, storeRetired, cRefused,
                           badCrossSessionDelete, badFalseSignOut>>
       ELSE \* recover.go:52: pauseRenewal (keeps sign-in + spentLongAgo)
            /\ ReleaseAllLocks(w)
            /\ wPC' = [wPC EXCEPT ![w] = "done"]
            /\ wResult' = [wResult EXCEPT ![w] = "err_unavailable"]
            /\ UNCHANGED <<storePresent, storeSession, storeTok, storeExpired,
                           storeInDoubtSince, storeInDoubtFor, storeRetired,
                           cSession, cTok, cExpired, cRetired, cTokenGen, cRefused,
                           badCrossSessionDelete, badFalseSignOut>>
    /\ UNCHANGED <<now, srvStatus, persistedMaxTok, procMu, procCrashed, cUnsaved,
                   wGen, wRefusedTok, wPasses, wHeldTok, wHeldSession,
                   wCurTok, wCurSession, wCurExpired, wCurRetired, wFirst, wClean,
                   wStartedInDoubt, wSuperseded, wWakeAt, diskFailsLeft,
                   reloginDone, retireDone, revokeDone, standaloneDelDone,
                   badRetiredAccepted>>

\* refresh.go (redeem): worker wakes from time.Sleep(delay) when now >= wWakeAt[w].
WakeSleep(w) ==
    /\ wPC[w] = "sleeping"
    /\ fileLock = w
    /\ now >= wWakeAt[w]
    /\ wPC' = [wPC EXCEPT ![w] = "loop_mark"]
    /\ UNCHANGED <<now, srvActiveTok, srvSpent, srvStatus, srvGraceMatch, sentOnWire,
                   persistedMaxTok, storePresent, storeSession, storeTok, storeExpired,
                   storeInDoubtSince, storeInDoubtFor, storeRetired, fileLock,
                   procRefreshing, procMu, procCrashed, cSession, cTok, cExpired, cRetired,
                   cTokenGen, cUnsaved, cRefused, wGen, wRefusedTok, wPasses,
                   wHeldTok, wHeldSession, wCurTok, wCurSession, wCurExpired,
                   wCurRetired, wFirst, wClean, wStartedInDoubt, wSuperseded, wWakeAt,
                   wResult, transientsLeft, diskFailsLeft, reloginDone, retireDone,
                   revokeDone, standaloneDelDone, badCrossSessionDelete, badFalseSignOut,
                   badStaleTokenReplay, badPostPastBudget, badRetiredAccepted,
                   badUnmarkedRecover>>

\* store.go:248-281: standalone DeleteCredentialIf(dir, profile, R1) for a displaced s1 token.
StandaloneDeleteIf ==
    /\ AllowRelogin
    /\ reloginDone
    /\ ~standaloneDelDone
    /\ fileLock = NoOwner
    /\ standaloneDelDone' = TRUE
    /\ DoDeleteIf(1, FALSE, FALSE)
    /\ UNCHANGED <<now, srvActiveTok, srvSpent, srvStatus, srvGraceMatch, sentOnWire,
                   persistedMaxTok, fileLock, procRefreshing, procMu, procCrashed,
                   cSession, cTok, cExpired, cRetired, cTokenGen, cUnsaved, cRefused,
                   wPC, wGen, wRefusedTok, wPasses, wHeldTok, wHeldSession,
                   wCurTok, wCurSession, wCurExpired, wCurRetired, wFirst, wClean,
                   wStartedInDoubt, wSuperseded, wWakeAt, wResult, transientsLeft,
                   diskFailsLeft, reloginDone, retireDone, revokeDone,
                   badStaleTokenReplay, badPostPastBudget, badRetiredAccepted,
                   badUnmarkedRecover>>

\* External concurrent SaveCredential for a fresh session s2 (store.go:183-230, under auth.Locked).
ExternalRelogin ==
    /\ AllowRelogin
    /\ ~reloginDone
    /\ fileLock = NoOwner
    /\ reloginDone' = TRUE
    /\ storePresent' = TRUE
    /\ storeSession' = "s2"
    /\ storeTok' = ReloginTok
    /\ storeExpired' = FALSE
    /\ storeInDoubtSince' = NoMark
    /\ storeInDoubtFor' = 0
    /\ storeRetired' = FALSE
    /\ UNCHANGED <<now, srvActiveTok, srvSpent, srvStatus, srvGraceMatch, sentOnWire,
                   persistedMaxTok, fileLock, procRefreshing, procMu, procCrashed,
                   cSession, cTok, cExpired, cRetired, cTokenGen, cUnsaved, cRefused,
                   wPC, wGen, wRefusedTok, wPasses, wHeldTok, wHeldSession,
                   wCurTok, wCurSession, wCurExpired, wCurRetired, wFirst, wClean,
                   wStartedInDoubt, wSuperseded, wWakeAt, wResult, transientsLeft,
                   diskFailsLeft, retireDone, revokeDone, standaloneDelDone,
                   badCrossSessionDelete, badFalseSignOut, badStaleTokenReplay,
                   badPostPastBudget, badRetiredAccepted, badUnmarkedRecover>>

\* External peer / API call receives SIGN_IN_RETIRED and calls auth.MarkRetired (client.go:262-267).
ExternalRetire ==
    /\ AllowRetire
    /\ ~retireDone
    /\ srvStatus = "active"
    /\ fileLock = NoOwner
    /\ retireDone' = TRUE
    /\ srvStatus' = "retired"
    /\ storeRetired' = IF storePresent /\ storeSession = "s1" THEN TRUE ELSE storeRetired
    /\ UNCHANGED <<now, srvActiveTok, srvSpent, srvGraceMatch, sentOnWire, persistedMaxTok,
                   storePresent, storeSession, storeTok, storeExpired,
                   storeInDoubtSince, storeInDoubtFor, fileLock, procRefreshing, procMu,
                   procCrashed, cSession, cTok, cExpired, cRetired, cTokenGen, cUnsaved,
                   cRefused, wPC, wGen, wRefusedTok, wPasses, wHeldTok, wHeldSession,
                   wCurTok, wCurSession, wCurExpired, wCurRetired, wFirst, wClean,
                   wStartedInDoubt, wSuperseded, wWakeAt, wResult, transientsLeft,
                   diskFailsLeft, reloginDone, revokeDone, standaloneDelDone,
                   badCrossSessionDelete, badFalseSignOut, badStaleTokenReplay,
                   badPostPastBudget, badRetiredAccepted, badUnmarkedRecover>>

\* Server retires session s1 out-of-band (next postToken receives SIGN_IN_RETIRED at refresh.go (redeem)).
ServerRetire ==
    /\ AllowRetire
    /\ ~retireDone
    /\ srvStatus = "active"
    /\ retireDone' = TRUE
    /\ srvStatus' = "retired"
    /\ UNCHANGED <<now, srvActiveTok, srvSpent, srvGraceMatch, sentOnWire, persistedMaxTok,
                   storePresent, storeSession, storeTok, storeExpired,
                   storeInDoubtSince, storeInDoubtFor, storeRetired, fileLock,
                   procRefreshing, procMu, procCrashed, cSession, cTok, cExpired, cRetired,
                   cTokenGen, cUnsaved, cRefused, wPC, wGen, wRefusedTok, wPasses,
                   wHeldTok, wHeldSession, wCurTok, wCurSession, wCurExpired,
                   wCurRetired, wFirst, wClean, wStartedInDoubt, wSuperseded, wWakeAt,
                   wResult, transientsLeft, diskFailsLeft, reloginDone, revokeDone,
                   standaloneDelDone, badCrossSessionDelete, badFalseSignOut,
                   badStaleTokenReplay, badPostPastBudget, badRetiredAccepted,
                   badUnmarkedRecover>>

\* Server revokes session s1 out-of-band (401 UNAUTHENTICATED / SESSION_ENDED).
ExternalServerRevoke ==
    /\ AllowServerRevoke
    /\ ~revokeDone
    /\ srvStatus = "active"
    /\ revokeDone' = TRUE
    /\ srvStatus' = "revoked"
    /\ UNCHANGED <<now, srvActiveTok, srvSpent, srvGraceMatch, sentOnWire, persistedMaxTok,
                   storePresent, storeSession, storeTok, storeExpired,
                   storeInDoubtSince, storeInDoubtFor, storeRetired, fileLock,
                   procRefreshing, procMu, procCrashed, cSession, cTok, cExpired, cRetired,
                   cTokenGen, cUnsaved, cRefused, wPC, wGen, wRefusedTok, wPasses,
                   wHeldTok, wHeldSession, wCurTok, wCurSession, wCurExpired,
                   wCurRetired, wFirst, wClean, wStartedInDoubt, wSuperseded, wWakeAt,
                   wResult, transientsLeft, diskFailsLeft, reloginDone, retireDone,
                   standaloneDelDone, badCrossSessionDelete, badFalseSignOut,
                   badStaleTokenReplay, badPostPastBudget, badRetiredAccepted,
                   badUnmarkedRecover>>

\* Process crash mid-refresh (releases OS flock and in-process refreshing lock;
\* if crashed during post_token or post_recover, server may or may not have rotated the
\* active token, leaving srvGraceMatch recoverable via /v1/auth/user/token/recover).
WorkerCrash(w) ==
    LET p == ProcOf(w)
        tok == wCurTok[w]
    IN
    /\ AllowCrash
    /\ ~ShareProc
    /\ ~procCrashed[p]
    /\ wPC[w] \in {"post_token", "sleeping", "post_recover"}
    /\ fileLock = w
    /\ procCrashed' = [procCrashed EXCEPT ![p] = TRUE]
    /\ ReleaseAllLocks(w)
    /\ wPC' = [wPC EXCEPT ![w] = "crashed"]
    /\ \/ UNCHANGED <<srvActiveTok, srvSpent, srvGraceMatch, sentOnWire>>
       \/ /\ \/ (wPC[w] = "post_token" /\ WithinBudget(wFirst[w]))
             \/ (wPC[w] = "post_recover")
          /\ srvStatus = "active"
          /\ tok = srvActiveTok
          /\ tok < MaxTok
          /\ sentOnWire' = sentOnWire \cup {tok}
          /\ srvActiveTok' = tok + 1
          /\ srvSpent' = srvSpent \cup {tok}
          /\ srvGraceMatch' = tok
    /\ UNCHANGED <<now, srvStatus, persistedMaxTok, storePresent, storeSession, storeTok,
                   storeExpired, storeInDoubtSince, storeInDoubtFor, storeRetired,
                   procMu, cSession, cTok, cExpired, cRetired, cTokenGen, cUnsaved,
                   cRefused, wGen, wRefusedTok, wPasses, wHeldTok, wHeldSession,
                   wCurTok, wCurSession, wCurExpired, wCurRetired, wFirst, wClean,
                   wStartedInDoubt, wSuperseded, wWakeAt, wResult, transientsLeft,
                   diskFailsLeft, reloginDone, retireDone, revokeDone, standaloneDelDone,
                   badCrossSessionDelete, badFalseSignOut, badStaleTokenReplay,
                   badPostPastBudget, badRetiredAccepted, badUnmarkedRecover>>

\* token.go:116-170: a later call on a client whose access token is still fresh saves its
\* unsaved pair best-effort under c.refreshing and auth.Locked (no token is sent), or drops
\* its kept locks once the stored sign-in no longer holds the spent token. A retired stored
\* sign-in is never overwritten: the held pair is marked retired instead. A failed save
\* leaves everything as it was, so it is modeled by not taking this step.
SaveUnsaved(w) ==
    LET p == ProcOf(w)
    IN
    /\ ~procCrashed[p]
    /\ wPC[w] = "done"
    /\ cUnsaved[p] # {}
    /\ ~cExpired[p]
    /\ fileLock = NoOwner
    /\ procRefreshing[p] = NoOwner
    /\ cUnsaved' = [cUnsaved EXCEPT ![p] = {}]
    /\ cRetired' = [cRetired EXCEPT ![p] = @ \/ (storePresent /\ storeSession = cSession[p] /\ storeRetired)]
    /\ IF storePresent /\ storeSession = cSession[p] /\ ~storeRetired /\ storeTok \in cUnsaved[p]
       THEN /\ storeTok' = cTok[p]
            /\ storeExpired' = cExpired[p]
            /\ storeInDoubtSince' = NoMark
            /\ storeInDoubtFor' = 0
            /\ persistedMaxTok' = IF cTok[p] > persistedMaxTok THEN cTok[p] ELSE persistedMaxTok
       ELSE UNCHANGED <<storeTok, storeExpired, storeInDoubtSince, storeInDoubtFor, persistedMaxTok>>
    /\ UNCHANGED <<now, srvActiveTok, srvSpent, srvStatus, srvGraceMatch, sentOnWire,
                   storePresent, storeSession, storeRetired, fileLock,
                   procRefreshing, procMu, procCrashed, cSession, cTok, cExpired,
                   cTokenGen, cRefused, wPC, wGen, wRefusedTok, wPasses,
                   wHeldTok, wHeldSession, wCurTok, wCurSession, wCurExpired,
                   wCurRetired, wFirst, wClean, wStartedInDoubt, wSuperseded, wWakeAt,
                   wResult, transientsLeft, diskFailsLeft, reloginDone, retireDone,
                   revokeDone, standaloneDelDone, badCrossSessionDelete, badFalseSignOut,
                   badStaleTokenReplay, badPostPastBudget, badRetiredAccepted,
                   badUnmarkedRecover>>

\* A finished process that kept a rotation lock (c.unsaved non-empty) exits: the OS
\* releases the lock and its rotated pair is gone with its memory.
ProcessExit(w) ==
    LET p == ProcOf(w)
    IN
    /\ AllowCrash
    /\ ~ShareProc
    /\ ~procCrashed[p]
    /\ wPC[w] = "done"
    /\ cUnsaved[p] # {}
    /\ procCrashed' = [procCrashed EXCEPT ![p] = TRUE]
    /\ wPC' = [wPC EXCEPT ![w] = "crashed"]
    /\ UNCHANGED <<now, srvActiveTok, srvSpent, srvStatus, srvGraceMatch, sentOnWire,
                   persistedMaxTok, storePresent, storeSession, storeTok, storeExpired,
                   storeInDoubtSince, storeInDoubtFor, storeRetired, fileLock,
                   procRefreshing, procMu, cSession, cTok, cExpired, cRetired,
                   cTokenGen, cUnsaved, cRefused, wGen, wRefusedTok, wPasses,
                   wHeldTok, wHeldSession, wCurTok, wCurSession, wCurExpired,
                   wCurRetired, wFirst, wClean, wStartedInDoubt, wSuperseded, wWakeAt,
                   wResult, transientsLeft, diskFailsLeft, reloginDone, retireDone,
                   revokeDone, standaloneDelDone, badCrossSessionDelete, badFalseSignOut,
                   badStaleTokenReplay, badPostPastBudget, badRetiredAccepted,
                   badUnmarkedRecover>>

\* Clock tick: advances time while sleeping, in-flight on post_token, or waiting between refreshes.
CanTick ==
    /\ now < MaxTime
    /\ ~AllDone
    /\ \/ \E w \in Workers : wPC[w] = "sleeping" /\ now < wWakeAt[w]
       \/ \E w \in Workers : wPC[w] = "post_token" /\ now <= wFirst[w] + Budget + 1
       \/ (fileLock = NoOwner /\ storePresent /\ storeInDoubtSince # NoMark /\ storeInDoubtSince >= 0 /\ now <= storeInDoubtSince + Budget + 1)

Tick ==
    /\ CanTick
    /\ now' = now + 1
    /\ UNCHANGED <<srvActiveTok, srvSpent, srvStatus, srvGraceMatch, sentOnWire,
                   persistedMaxTok, storePresent, storeSession, storeTok, storeExpired,
                   storeInDoubtSince, storeInDoubtFor, storeRetired, fileLock,
                   procRefreshing, procMu, procCrashed, cSession, cTok, cExpired, cRetired,
                   cTokenGen, cUnsaved, cRefused, wPC, wGen, wRefusedTok, wPasses,
                   wHeldTok, wHeldSession, wCurTok, wCurSession, wCurExpired,
                   wCurRetired, wFirst, wClean, wStartedInDoubt, wSuperseded, wWakeAt,
                   wResult, transientsLeft, diskFailsLeft, reloginDone, retireDone,
                   revokeDone, standaloneDelDone, badCrossSessionDelete, badFalseSignOut,
                   badStaleTokenReplay, badPostPastBudget, badRetiredAccepted,
                   badUnmarkedRecover>>

\* Stuttering terminal action so clean completion does not trip CHECK_DEADLOCK.
Terminated ==
    /\ AllDone
    /\ UNCHANGED vars

-----------------------------------------------------------------------------
(* Named top-level action disjuncts for statechart labeling *)

DoStartRefresh         == \E w \in Workers : StartRefresh(w)
DoStartRefreshRefused  == \E w \in Workers : StartRefreshRefused(w)
DoAcquireRefreshing    == \E w \in Workers : AcquireRefreshing(w)
DoAcquireFileLock      == \E w \in Workers : AcquireFileLock(w)
DoTxLoadAndCheck       == \E w \in Workers : TxLoadAndCheck(w)
DoRedeemEntry          == \E w \in Workers : RedeemEntry(w)
DoLoopPastBudget       == \E w \in Workers : LoopPastBudget(w)
DoLoopMark             == \E w \in Workers : LoopMark(w)
DoPostHeldBack         == \E w \in Workers : PostHeldBackPastBudget(w)
DoPostRotated          == \E w \in Workers : PostRotated(w)
DoPostSuperseded       == \E w \in Workers : PostSuperseded(w)
DoPostInDoubt          == \E w \in Workers : PostInDoubt(w)
DoPostUnspent          == \E w \in Workers : PostUnspent(w)
DoPostNotConnected     == \E w \in Workers : PostNotConnected(w)
DoPostRetired          == \E w \in Workers : PostRetired(w)
DoPostOver             == \E w \in Workers : PostOver(w)
DoRecoverMark          == \E w \in Workers : RecoverMark(w)
DoPostRecoverRotated   == \E w \in Workers : PostRecoverRotated(w)
DoPostRecoverOver      == \E w \in Workers : PostRecoverOver(w)
DoPostRecoverUnavailable == \E w \in Workers : PostRecoverUnavailable(w)
DoWakeSleep            == \E w \in Workers : WakeSleep(w)
DoWorkerCrash          == \E w \in Workers : WorkerCrash(w)
DoProcessExit          == \E w \in Workers : ProcessExit(w)
DoSaveUnsaved          == \E w \in Workers : SaveUnsaved(w)

Next ==
    \/ DoStartRefresh
    \/ DoStartRefreshRefused
    \/ DoAcquireRefreshing
    \/ DoAcquireFileLock
    \/ DoTxLoadAndCheck
    \/ DoRedeemEntry
    \/ DoLoopPastBudget
    \/ DoLoopMark
    \/ DoPostHeldBack
    \/ DoPostRotated
    \/ DoPostSuperseded
    \/ DoPostInDoubt
    \/ DoPostUnspent
    \/ DoPostNotConnected
    \/ DoPostRetired
    \/ DoPostOver
    \/ DoRecoverMark
    \/ DoPostRecoverRotated
    \/ DoPostRecoverOver
    \/ DoPostRecoverUnavailable
    \/ DoWakeSleep
    \/ StandaloneDeleteIf
    \/ ExternalRelogin
    \/ ExternalRetire
    \/ ServerRetire
    \/ ExternalServerRevoke
    \/ DoWorkerCrash
    \/ DoProcessExit
    \/ DoSaveUnsaved
    \/ Tick
    \/ Terminated

Spec == Init /\ [][Next]_vars

\* Liveness fairness: every worker action and time advance make progress.
LiveSpec ==
    /\ Spec
    /\ \A w \in Workers :
        /\ WF_vars(StartRefresh(w))
        /\ WF_vars(AcquireRefreshing(w))
        /\ WF_vars(AcquireFileLock(w))
        /\ WF_vars(TxLoadAndCheck(w))
        /\ WF_vars(RedeemEntry(w))
        /\ WF_vars(LoopPastBudget(w))
        /\ WF_vars(LoopMark(w))
        /\ WF_vars(PostHeldBackPastBudget(w))
        /\ WF_vars(PostRotated(w))
        /\ WF_vars(PostSuperseded(w))
        /\ WF_vars(PostInDoubt(w))
        /\ WF_vars(PostUnspent(w))
        /\ WF_vars(PostNotConnected(w))
        /\ WF_vars(PostRetired(w))
        /\ WF_vars(PostOver(w))
        /\ WF_vars(RecoverMark(w))
        /\ WF_vars(PostRecoverRotated(w))
        /\ WF_vars(PostRecoverOver(w))
        /\ WF_vars(PostRecoverUnavailable(w))
        /\ WF_vars(WakeSleep(w))
    /\ WF_vars(Tick)

\* Liveness property: every refresh terminates within RefreshBudget without livelock.
AllRefreshesTerminate == <>AllDone

=============================================================================
