# Verify OAuth refresh token rotation and keychain dual-write (TLA+)

> **Model scope.** The model covers `SESSION_ENDED` and transient recovery failures. Go tests separately cover `401 REFRESH_REPLACED` on both refresh routes. In that case the CLI adopts a newer pair for the same session if available, otherwise it discards only the superseded credential. The model does not verify this race. `StartRefreshRefused` covers every call that still holds a refused access token. The model does not track how long a pause lasts: a call may always try again, so the properties hold for any pause length. Go tests cover the delays, the one-hour cap and the refused-token memory.

Two TLA+ models covering OAuth refresh token rotation, in-doubt tracking, `RefreshBudget` / `sendGuard`, past-budget recovery (`/v1/auth/user/token/recover`, `spentLongAgo`, `SESSION_ENDED`, `pauseRenewal`), `c.unsaved`, `SIGN_IN_RETIRED`, and `user-credentials.json` + OS keychain dual-write recovery (`internal/account/api/` and `internal/account/auth/`):

1. `OAuthRefresh.tla` — 2–3 concurrent workers (both cross-process via `auth.Locked` and mixed in-process `c.mu` / `c.refreshing` / `c.tokenGen` single-flight + cross-process `auth.Locked`) rotating single-use refresh tokens under server superseded grace or strict reuse revocation, `RefreshBudget` + `sendGuard` (`errPastBudget`), pre-connect `notSent` / `bare401` / `429` (`refreshUnspent`), 5xx / dropped-reply `refreshInDoubt` (with immediate `pauseRenewal` for already-in-doubt callers inside budget), `409 REFRESH_SUPERSEDED` single retry + pause (or `spentLongAgo` + pause when its `Retry-After` outlasts the budget), past-budget recovery via `spentLongAgo` + `/v1/auth/user/token/recover` (modeling a terminal response only for `SESSION_ENDED`), `SIGN_IN_RETIRED`, `c.unsaved` and the rotation lock a process keeps while it holds a rotation it could not save, disk write failures (`save`, `settle`, and `recover` mark), process crash and exit, and concurrent re-login via `SaveCredential`.
2. `KeychainDualWrite.tla` — 2 concurrent processes sharing `user-credentials.json`, OS keychain (`internal/account/secret`), `auth.Locked`, and post-unlock `tx.after` hooks across `SaveCredential` (`saveReplacing`), `UpdateCredential` (`tx.Update`), `DeleteCredential`, `DeleteIf` / `SignOutIf`, `Relocate`, `sweepStale`, `hydrate` (`LoadCredential` / `Tx.Load`), and `stampGenerations`, under `InsecureStorage` toggles, keychain refusals, `MayLand` write timeouts with asynchronous late landings, disk write failures, and crashes between `secret.Set` and atomic file rename.

Why TLA+ / TLC: both areas are multi-process and multi-goroutine state machines whose failure modes depend on exact interleavings of OS file locks, post-unlock cleanup hooks, in-memory caches (`c.unsaved`, `c.tokenGen`), server token rotation, and partial disk/keychain failures that unit tests rarely reach.

Sync commit: `575431fe` (`fix/refresh-replay`) for `OAuthRefresh.tla`; `8ee9054a` plus the `fix/auth-keychain-delete-under-lock` change (F3a/F3b/F3c fixed) for `KeychainDualWrite.tla`. `internal/account/auth/` keychain/dual-write paths did not change for `fix/refresh-replay`.

## Properties checked

### `OAuthRefresh.tla`

| Property | Plain meaning | Harm if broken |
|---|---|---|
| `NoCrossSessionDelete` | `endSignIn` / `tx.DeleteIf` / `DeleteCredentialIf` for session `s1` never deletes a newly saved session `s2`. | Background refresh error wipes a fresh re-login. |
| `NoFalseSignOut` | Transient errors, pre-connect failures (`notSent`), past-budget recovery probes, older-server 401/404 answers without `SESSION_ENDED`, or concurrent refreshers (including a live process holding rotated `R2` in RAM after `c.save` failed leaving `c.unsaved`) never wipe an active or server-recoverable sign-in. | Users are permanently signed out of a live or recoverable session after a sleep/connectivity drop, older-server rollout, or unsaved peer rotation. |
| `NoStaleTokenReplay` | Once a rotation is persisted on disk/keychain, no process replays the spent refresh token (nor replays a token already refused by the server). | Replaying a spent refresh token triggers server-side reuse revocation of the whole session family. |
| `NoPostPastBudget` | `sendGuard` (`token_post.go:80-114`) never puts a refresh token on `/v1/auth/user/token` once wall clock has moved past `RefreshBudget`; late recovery uses `/v1/auth/user/token/recover`. | Late retry on the refresh route crosses the server's grace window and triggers reuse revocation. |
| `NoRetiredTokenAccepted` | A refresh of an expired or refused credential, or one that waited behind such a refresh, never returns `nil` (`ok`) while the client holds a retired pair (`token.go:177-182,241-245`). | Caller treats a retired sign-in as valid and sends the retired access token over HTTP (`client.go:210-218`). |
| `NoUnmarkedRecover` | `recoverSignIn` (`recover.go:33-40`) always persists `spentLongAgo` before calling `/v1/auth/user/token/recover`. | A clock jump backward or restart could make a past-budget token look fresh and send it to `/v1/auth/user/token`. |
| `NoUnspentMarkLeft` | When all refreshes finish with zero wire sends and no crashes, no spurious `RefreshInDoubtSince` mark remains on disk. | An unspent token is left marked in doubt, forcing unnecessary recovery later. |
| `LockConsistency` | `c.mu` is always a leaf lock; every worker in `tx` / `redeem` / `recoverSignIn` holds both `c.refreshing` and `auth.Locked`. | Re-entrant lock deadlock or unlocked concurrent mutation of stored credentials. |
| `AllRefreshesTerminate` (liveness) + deadlock check | Under `LiveSpec`, every refresh terminates within `RefreshBudget` (or after a single `/v1/auth/user/token/recover` attempt) without deadlocking `c.mu`, `c.refreshing`, and `auth.Locked` or livelocking on `409 REFRESH_SUPERSEDED`. | Hung CLI command or hook holding the global credential lock until `lockWait` timeout. |

### `KeychainDualWrite.tla`

| Property | Plain meaning | Harm if broken |
|---|---|---|
| `FailClosedOnKeychainMismatch` | Crashes, disk failures, or late-landing `MayLand` keychain writes never cause `hydrate` (`LoadCredential` / `Tx.Load`) to pair `user-credentials.json` with another session's or account's keychain tokens; mismatches fail closed (`errTokensGone` -> `ErrTokensUnreadable`). | Old account's tokens leak into a new sign-in across accounts. |
| `NoCrossSessionKeychainDelete` | Cleanup `secret.Delete` calls from `DeleteCredential`, a failed `SaveCredential` / `UpdateCredential` (`tx.settle`), or a failed `Relocate` never delete a live committed keychain-backed sign-in saved concurrently. | A fresh sign-in loses its OS keychain tokens immediately and breaks with `ErrTokensUnreadable`. |
| `UnreadKeychainBlocksReplace` | `SaveCredential` (in keychain mode) refuses to overwrite a different keychain-backed session when `hydrate` fails with keychain unavailable (`store.go:208-210`). | Displaced session is overwritten without reading its refresh token for server-side revocation. |
| `MonotonicGenerationOnAccountChange` | `stampGenerations` strictly increments `Generation` by 1 on every account/lane change (including sign-out tombstones), leaves it flat on same-account rotations/re-logins, and never decreases it. | Downstreams miss an account switch and mix data across account lanes. |
| `NoCrossSessionDelete` | `tx.DeleteIf` / `tx.SignOutIf` never deletes a credential whose session or refresh token does not match the target. | Automatic or stale sign-out deletes a newer session. |
| `LockConsistency` + deadlock check | File writes always execute under `auth.Locked`, and all operations finish with zero deadlock. | Corrupted `user-credentials.json` or hung credential lock. |

## Code map

### `OAuthRefresh.tla`

| Model action / state | Go code (`575431fe`) |
|---|---|
| `StartRefresh` / `StartRefreshRefused` | `internal/account/api/token.go:115-128` (`refreshIfNeeded`), `internal/account/api/token.go:197-209` (`RefreshRefused`) |
| `AcquireRefreshing` | `internal/account/api/token.go:171-193` (`refreshIfCurrent`, `lockRefresh`), `internal/account/api/token.go:218-227` (`held` + `RetiredAt` check) |
| `AcquireFileLock` | `internal/account/api/token.go:231`, `internal/account/auth/tx.go:25-36` (`auth.Locked`) |
| `TxLoadAndCheck` | `internal/account/api/token.go:232-257` (`tx.Load`, session check, stored `RetiredAt` -> `c.retireHeld` + `errRetired`, `c.spent`/`c.unsaved` flush, `spentLongAgo`, `c.replace`), `internal/account/auth/tx.go:44-50,54-84` |
| `RedeemEntry` | `internal/account/api/refresh.go` (`redeem`) (`!needed`, `RetiredAt`, `wasRefused`, `renewalPaused`, rotation lock, `budget.resumed`, `!budget.open()` -> `recoverSignIn`, `budget`, `clean`, `superseded`), `internal/account/api/token.go:309-331` (`holdRotation`), `internal/account/auth/rotation.go:12-23` (`Tx.HoldRotation`: `ErrRotationHeld` while a live process holds the token's lock) |
| `LoopPastBudget` / `LoopMark` | `internal/account/api/refresh.go` (`redeem`, `sendRefresh`, `markInDoubt`) (`!clean && !budget.open()` -> `recoverSignIn`, `markInDoubt` in `onConnect`), `internal/account/api/token_post.go:29-36` (`GotConn`), `internal/account/auth/tx.go:70-84` (`Tx.MarkRefreshInDoubt`) |
| `PostNotConnected` | `internal/account/api/refresh.go` (`sendRefresh`, `redeem`) and `internal/account/api/token_post.go:27-57` (dial, DNS or TLS fails before `GotConn`: no mark was written, so `settle` has nothing to clear); break `markBeforeConnect` writes the mark before the dial |
| `PostHeldBackPastBudget` | `internal/account/api/token_post.go:51-52,80-114` (`sendGuard`, `errPastBudget`), `internal/account/api/refresh.go` (`redeem`, `settle`) (`!clean` -> `recoverSignIn`, `clean` -> `settle`) |
| `PostRotated` | `internal/account/api/refresh.go` (`redeem`), `internal/account/api/token.go:261-276,285-331` (`resumeRenewal`, `keepRotation`, `save`, `c.unsaved`, `replace`), `internal/account/api/token_post.go:27-78` |
| `PostSuperseded` | `internal/account/api/refresh.go` (`redeem`) (`refreshSuperseded`: `adoptStored`, single retry after any `Retry-After`, then `pauseRenewal` instead of `endSignIn`; a delay past the budget marks `spentLongAgo` and pauses at once) |
| `PostInDoubt` | `internal/account/api/refresh.go` (`redeem`, `refreshBudget`) (`refreshInDoubt`: `budget.resumed` pauses immediately inside budget or calls `recoverSignIn` past margin; fresh call sleeps `retryWait` or calls `recoverSignIn`) |
| `PostUnspent` | `internal/account/api/refresh.go` (`redeem`, `settle`) (`refreshUnspent` after connecting: `bare401Error`, `429`, `settle` on clean calls; `budget.resumed` pause / `retryWait` / `recoverSignIn` on dirty calls), `internal/account/api/token_post.go:67-68`; under break `markBeforeConnect` also the pre-connect `notSent` |
| `PostRetired` | `internal/account/api/refresh.go` (`redeem`, `classifyRefresh`), `internal/account/api/client.go:269-279` (`retireHeld`), `internal/account/auth/account.go:38-44` (`Tx.MarkRetired`) |
| `PostOver` | `internal/account/api/refresh.go` (`redeem`, `classifyRefresh`), `internal/account/api/recover.go:67-73` (`endSignIn`), `internal/account/auth/store.go:252-281` |
| `RecoverMark` | `internal/account/api/recover.go:29-36` (`adoptStored`, then `markInDoubt(..., spentLongAgo)` before calling `/v1/auth/user/token/recover`; write error -> `pauseRenewal`) |
| `PostRecoverRotated` | `internal/account/api/recover.go:40-44` (`postToken` to `recoverPath`, `resumeRenewal`, `keepRotation`) |
| `PostRecoverOver` | `internal/account/api/recover.go:45-48,67-73` (401 with reason `SESSION_ENDED` -> `resumeRenewal`, `endSignIn`) |
| `PostRecoverUnavailable` | `internal/account/api/recover.go:49-52,75-86` (5xx, lost reply, older-server 401/404 without `SESSION_ENDED`: `adoptStored` or `pauseRenewal`, keeping sign-in and `spentLongAgo`) |
| `WakeSleep` | `internal/account/api/refresh.go` (`redeem`) (`time.Sleep(delay)`) |
| `StandaloneDeleteIf` | `internal/account/auth/store.go:248-281` (`DeleteCredentialIf` / `tx.DeleteIf`) |
| `ExternalRelogin` | `internal/account/auth/store.go:183-230` (`SaveCredential`) |
| `SaveUnsaved` | `internal/account/api/token.go:115-169` (`refreshIfNeeded` -> `saveUnsaved`: a call on a client whose access token is still fresh saves its `c.unsaved` pair best-effort under `c.refreshing` and `auth.Locked`, sending nothing; it drops the kept locks once the stored sign-in no longer holds the spent token, and marks the held pair retired instead of saving over a stored `RetiredAt`) |
| `ProcessExit` | A process that kept a rotation lock (`c.unsaved` non-empty) exits; the OS releases its `flock` / `LockFileEx` lock (`internal/flock`) |
| `ExternalRetire` | `internal/account/api/client.go:226-229,262-267`, `internal/account/auth/account.go:34-44` (`auth.MarkRetired`) |

### `KeychainDualWrite.tla`

| Model action / state | Go code (`8ee9054a` + the F3 fix) |
|---|---|
| `HydrateStatus` / `HydratedSession` | `internal/account/auth/keychain.go:26-46` (`hydrate`), `internal/account/auth/tx.go:44-50` (`Tx.Load`), `internal/account/auth/store.go:128-141` (`LoadCredential`) |
| `SaveBegin` / `CommitFileWrite` / `FailFileWrite` | `internal/account/auth/store.go:183-230` (`SaveCredential`, `saveReplacing`, `overwritten` restore), `internal/account/auth/keychain.go:48-61` (`keep`), `internal/account/auth/keychain.go:96-103` (`tx.settle`: unindexed take-back under `auth.Locked`), `internal/account/auth/tx.go:86-101` (`mutateIf`), `internal/account/auth/store.go:84-118` (`stampGenerations`) |
| `UpdateBegin` | `internal/account/auth/store.go:232-234`, `internal/account/auth/tx.go:54-68` (`Tx.Update`), `internal/account/auth/keychain.go:48-61` |
| `AfterSaveRun` | `internal/account/auth/tx.go:37-40` (`tx.after` after `unlock()`), `internal/account/auth/keychain.go:63-75,96-103` (`sweepStale` queued by `tx.settle`); the unlocked delete branch is break `unlockedAfterSave` only |
| `DeleteFileStep` | `internal/account/auth/store.go:236-248` (`DeleteCredential`: file delete and `forget` in one `lockedWrite`), `internal/account/auth/keychain.go:86-94` (`forget`) |
| `DeleteForgetStep` | Break `unlockedForget` only: the pre-fix `forget` after `mutateCredentialFile` released `auth.Locked` |
| `DeleteOrSignOutIf` | `internal/account/auth/store.go:250-283` (`DeleteCredentialIf`, `Tx.DeleteIf`, `Tx.SignOutIf`) |
| `RelocateBegin` / `RelocateSweepStep` | `internal/account/auth/keychain.go:105-146` (`Relocate`, `relocate`, `Tx.relocate` with its take-back under `auth.Locked`, `sweepStale`) |
| `RelocateRollbackStep` | Break `unlockedRelocRollback` only: the pre-fix take-back after `mutateCredentialFile` released `auth.Locked` |
| `LateKeychainLand` | `internal/account/secret/secret.go:29-32,137-159` (`MayLand` timed-out `Set` landing asynchronously) |

## Confirmed findings on `c4832d89` (replayed against real Go code)

F1, F2a, F2b, F3a, F3b and F3c are fixed (see below). Every finding config below was confirmed against the unmodified Go code at `c4832d89` via a focused `go test` replay (temporary replay tests were run to confirm and then removed so the worktree stays green). Each finding has a sibling must-pass twin with that fault switched off so unrelated regressions stay caught.

### F1 — `oauth-finding-unsaved-wipe` (fixed; was `fail:NoFalseSignOut`)
- **Code (before the fix):** `internal/account/api/token.go:205-219,228-239`, `internal/account/api/refresh.go:69-81`
- **Plain-English trace:** Process A marks `R1` in doubt on disk (`RefreshInDoubtSince = t0`), rotates `R1 -> R2` on the server, updates its in-memory credential to `R2`, and fails `c.save` (e.g., transient read-only dir / disk-full error in file-backed storage). Process A records `R1` only in its process-local `c.unsaved` slice and releases `auth.Locked`, leaving `R1` on disk with an in-budget `RefreshInDoubtSince`. Disk recovers and Process B acquires `auth.Locked`, loads `R1`, sees `withinBudget`, and replays spent `R1` to the server. The server answers `409 REFRESH_SUPERSEDED`; Process B reloads disk (still `R1`), replays `R1` a second time, gets `409` again, and calls `endSignIn` -> `tx.DeleteIf(profile, R1)`, wiping `user-credentials.json` while Process A still holds live `R2` in memory (and causing Process A's next refresh to fail with `ErrNotLoggedIn`).
- **Real-code replay proof:** Two `api.Client` instances sharing an `InsecureStorage` dir against a single-use rotating `httptest.Server` returning `409 REFRESH_SUPERSEDED` for spent tokens; server `chmod 0o500`s `dir` on rotation 1 (mirroring `token_unix_test.go:158`), then test restores `0o700` and calls `clientB.Refresh`:
  ```text
  F1 REPRODUCED: presented=[refresh-0 refresh-0 refresh-0]
    errA=persist refreshed credential: create temp file: ... permission denied
    errB=not logged in: the sign-in could not be renewed; run `terma setup` to sign in again
    loadErr=not logged in
    errA2=not logged in: this machine signed out or in again since
  ```
- **Fix:** before it presents a refresh token, a process takes a lock named after that token (`refresh-<hash>.lock` next to `user-credentials.json`, `Tx.HoldRotation` in `internal/account/auth/rotation.go`, taken in `redeem` at `refresh.go` while `auth.Locked` is held). It releases the lock when the refresh ends, except when `keepRotation` could not save the new pair: then the token is in `c.unsaved` and the client keeps the lock (`token.go:309-331`) until a later `c.save` succeeds, which releases every kept lock (`token.go:285-307`). The OS drops the lock if the process exits or crashes. Any process that finds the lock held stops with `auth.ErrRotationHeld` (not `ErrNotLoggedIn`): it sends nothing, marks nothing and deletes nothing, so neither the second `409 REFRESH_SUPERSEDED` nor a mark past `RefreshBudget` can end a sign-in whose successor a live process still holds. Once that process saves the peer adopts the saved pair. It tries on every later call through the client: `refreshIfNeeded` runs `saveUnsaved` while the access token is still fresh (best-effort and opportunistic: it skips when `c.refreshing` is busy, waits at most `unsavedLockWait` (2 s) for `auth.Locked`, sends nothing and ignores a failed save; a stored `RetiredAt` is never saved over, the call returns `errRetired` instead), and an expired token takes the existing `c.spent` path (`token.go:247-253`). When the stored sign-in no longer holds the spent token (signed out, signed in again, or moved on), `saveUnsaved`, or `refresh` on the expired path, drops the kept lock instead, since no peer can present that token any more; once it exits without saving, the successor is gone and the peer ends the sign-in as before. A lock that cannot be created ends the refresh before anything is sent (`record the refresh before sending it`), like a mark that cannot be written. The same lock check runs on Windows (`LockFileEx`) and Unix (`flock`), through `internal/flock`.
- **Go regression tests:** `internal/account/api/refresh_unsaved_test.go` (`TestAPeerNeverEndsASignInAnotherLiveProcessRenewedButCouldNotSave` replays the trace above, fails on base with the peer's `not logged in`, and then requires the renewing process's next ordinary call to save the pair for the peer without sending a token; `TestASignInRenewedOnlyByAProcessThatExitedEndsOnASecondSupersededAnswer` keeps the old ending once the renewing process is gone; `TestAWorkerSharingTheRenewingClientSavesItsPair` checks the same client saves and releases; `TestARenewingProcessKeepsWorkingWhileTheStoreStillFails` checks an ordinary call keeps working while the save still fails and saves once the store works; `TestARetirementMarkedWhileARenewalWasUnsavedIsKept`, `TestARenewingProcessLetsGoOnceTheMachineSignsInAgain`, `TestAnExpiredRenewingClientLetsGoOnceTheMachineSignsInAgain` and `TestAPendingSaveNeverStallsACallBehindABusyStore` cover the retired, signed-in-again and busy-store cases). `TestASpentStoredTokenIsNeverPresented` now expects `ErrRotationHeld` from the other process while the renewing one is alive, and the sign-in ended once it is gone. `TestASecondSupersededRefreshEndsTheSignIn` is unchanged.
- **Model:** `RotationHeld` (a live process with the token in `cUnsaved`) stops `RedeemEntry` with `err_transient` before the past-budget check. `ProcessExit` lets a process that kept a lock exit, and `SaveUnsaved` lets a live one save its pair later (or drop it, or take a stored retirement). The model never lets a save clear `storeRetired`, so the Go test, not TLC, guards the retired check in `saveUnsaved`. The config, now with `AllowCrash = TRUE`, passes, and so do the new twins `oauth-safety-2p-savefail` and `oauth-safety-3w-savefail`, which turn save failures on inside the full fault mix; break `noRotationHold` drops the check and must fail `NoFalseSignOut`.
- **Remaining limit:** a process that exits without saving takes the successor with it, so the sign-in still ends then; nothing on disk can hold a pair that was never written. While the renewing process is alive and the store still refuses writes, other processes get `ErrRotationHeld`; the first call that process makes after the store recovers saves the pair. A renewing process that makes no further calls keeps the peers waiting until it exits.

### F2a — `oauth-finding-retired-adopt` (fixed; was `fail:NoRetiredTokenAccepted`)
- **Code (before the fix):** `internal/account/api/refresh.go:15-21`, `internal/account/api/token.go:198-201`, `internal/account/api/client.go:210-218`
- **Plain-English trace:** Process B rotates `R1 -> R2` (non-expired `A2`) and saves to disk; the session is then retired (`SIGN_IN_RETIRED` -> `auth.MarkRetired` sets `RetiredAt` on disk). Process A (still holding expired `A1, R1` with `RetiredAt == 0`) calls `Refresh` or `Get`. Inside `refresh`, Process A loads stored `(A2, R2, RetiredAt != 0)`, calls `c.replace(stored)`, and calls `redeem`. Because `refresh.go:16` checks `if !redeem(held, current) { return nil }` **before** checking `if !current.RetiredAt.IsZero()` at line 19, `redeem` sees `!stored.Expired()` and returns `nil`. In `c.do()` (`client.go:210-218`), `c.retired()` already ran before `refreshIfNeeded`, so `c.do()` proceeds straight to `c.attempt()` and sends the retired `Bearer access-1` over HTTP.
- **Real-code replay proof:** `clientB.Refresh` rotates to fresh `access-1`, `auth.MarkRetired` marks disk retired, then `clientA.Refresh` and `clientAForGet.Get` run:
  ```text
  F2a REPRODUCED: clientA.Refresh()=<nil> (RetiredAt=true)
    clientAForGet.Get()=this sign-in is retired: update terma and run `terma login`: not logged in: retired (UNAUTHENTICATED, SIGN_IN_RETIRED)
    apiCallsWithRetired=1
  ```

- **Fix:** `refresh` checks the stored `RetiredAt` right after the session check and before it adopts anything (`token.go:194-197`). It marks the held pair retired (`c.retireHeld`, which does not bump `tokenGen`) and returns `errRetired`. A goroutine that waited behind it in the same process then sees an unchanged `tokenGen`, runs `refresh`, and gets `errRetired` too, instead of returning `nil` and sending the retired pair. When `tokenGen` did move (the first refresh adopted an expired pair and the server then answered `SIGN_IN_RETIRED`), the waiter checks `c.retired()` and returns `errRetired` (`token.go:131-136`).
- **Go regression test:** `internal/account/api/refresh_retired_test.go` (`TestASignInRetiredAfterAnotherProcessRotatedItIsNeverPresented` replays the trace above and fails if a first or second `Refresh`, a refresh that waited behind the first, or `Get` returns `nil`, or the server sees any bearer).
- **Scope:** this closes retired sends on the refresh path, which is what `NoRetiredTokenAccepted` covers. `Client.do()` (`client.go:211`) still checks only the in-memory `c.retired()` before it sends a fresh (unexpired) access token, so a process already holding a fresh pair can send one more request after a peer marks the sign-in retired on disk, until the server answers `SIGN_IN_RETIRED` and `markRetired` runs.
- **Model:** `TxLoadAndCheck` refuses a retired stored pair and sets `cRetired`. `AcquireRefreshing` checks `cRetired` before the `tokenGen` recheck and flags `badRetiredAccepted` if a waiting worker returns `ok` with a retired pair held. `oauth-finding-retired-adopt` (two processes) and `oauth-finding-retired-adopt-shared` (two workers sharing one client plus a peer process) pass; break `noStoredRetiredCheck` drops the check and must fail `NoRetiredTokenAccepted` on both.

### F2b — `oauth-finding-settle-clear-fail` (fixed; was `fail:NoFalseSignOut`)
- **Code (before the fix):** `internal/account/api/refresh.go:45-49,164-169,28-31`
- **Plain-English trace:** Process A persists `RefreshInDoubtSince = t0`, then `postToken` fails before connecting (`notSent` / `net.OpError{Op: "dial"}` — zero bytes leave the machine). `settle` calls `_, _ = c.markInDoubt(tx, current, time.Time{})` (`refresh.go:166`) and discards any write error. If that clear write fails transiently, `RefreshInDoubtSince = t0` stays on disk; once `RefreshBudget` elapses, the next refresh hits `refresh.go:29` (`!withinBudget(first, 0)`) and calls `endSignIn` -> `tx.DeleteIf`, wiping a completely unspent sign-in.
- **Real-code replay proof:** `shortRetries(t, 120ms, 20ms)`, transport `chmod 0o500`s `dir` and returns `&net.OpError{Op: "dial"}`, restore `0o700`, sleep `160ms`, call `clientB.Refresh`:
  ```text
  F2b REPRODUCED: serverHits=0
    errA=POST /v1/auth/user/token: Post "...": dial tcp: connection refused
    midInDoubt=true(err=<nil>)
    errB=not logged in: the sign-in could not be renewed; run `terma setup` to sign in again
    loadAfter=not logged in
  ```
- **Fix:** the in-doubt mark is written once a connection to the auth host exists (`GotConn`, `token_post.go:29-36`, `refresh.go` (`sendRefresh`)) and before the body, which holds the refresh token, is written. The body guard sends nothing until the mark is on disk, and a failed mark ends the refresh with nothing sent. A dial, DNS or TLS failure therefore leaves nothing to clear. A request that connected but failed before its body was first read now counts as not sent (`token_post.go:50`), so it is settled as unspent rather than retried as in doubt until `endSignIn`; base classified it as in doubt. That covers, for example, an attempt deadline that fires between `GotConn` and the first body read, or an HTTP/2 stream refused before its DATA frames. A closed idle HTTP/1.1 connection rarely reaches it: the transport copies the headers and this small JSON body into its 4 KB write buffer before flushing, so the body counts as read and the error stays in doubt, which is the conservative side. When a clear after a refresh that did connect fails (a 429, a bare 401, a `SIGN_IN_RETIRED` answer or a held-back send), `settle` now returns that error with the answer instead of dropping it (`refresh.go` (`retryable`, `notSent`)).
- **Go regression tests:** `internal/account/api/refresh_settle_unix_test.go` (`TestARefreshThatNeverConnectedSurvivesAStoreThatCannotBeWritten` replays the trace above and requires a later refresh to renew the sign-in; `TestAClearTheStoreRefusesIsReported` requires the failed clear in the error). `TestClient_AStoreThatCannotRecordTheRefreshSendsNothing` now counts only requests that carry a refresh token: a store that cannot take the mark lets the connection open, so the server may see a request with headers and no body, as with `errPastBudget`.
- **Model:** `PostNotConnected` writes no mark. The config passes; break `markBeforeConnect` writes the mark before the dial and must fail `NoUnspentMarkLeft`.
- **Resolved limit (`oauth-limit-unconsumed-clear-fail`, now `pass`):** Previously `fail:NoFalseSignOut`. After a 429 or a bare 401 (or a connection that fired `GotConn` and failed before the body was read), the mark was written and must be cleared; if that clear failed and `RefreshBudget` elapsed, a later refresh previously called `endSignIn` and deleted the unspent sign-in. With past-budget recovery (`recoverSignIn` -> `POST /v1/auth/user/token/recover`), a later refresh instead recovers the unspent token rather than deleting it, so `oauth-limit-unconsumed-clear-fail` now passes (`endSignInOnBudget` restores the old budget-deletion behavior and must fail `NoFalseSignOut`).

### Interrupted-refresh recovery — `oauth-finding-budget-recover` (`pass`)
- **Code:** `internal/account/api/refresh.go` (`redeem`, `sendRefresh`), `internal/account/api/recover.go:29-110`
- **Behavior verified:** Once `RefreshBudget` elapses on an in-doubt refresh (sleep, crash, lost reply, or retries exhausted), the client adopts a newer stored token if present, persists `spentLongAgo` before sending anything (`NoUnmarkedRecover`), and calls `POST /v1/auth/user/token/recover` instead of `/v1/auth/user/token` (`NoPostPastBudget`). In the model, only a 401 with reason `SESSION_ENDED` ends the sign-in. Older-server 401/404 responses, 5xx, or lost replies keep the sign-in and pause renewal (`ErrSignInUnavailable`), and already-in-doubt refreshes inside budget pause immediately on transient failure without sleeping under `auth.Locked`.
- **Model & vacuity breaks:** `oauth-finding-budget-recover` checks two processes across lost replies, crashes, save/recover-mark failures, server revocation, and second-pass retries (`AllowSecondPass = TRUE`). Breaks `endSignInOnBudget` (`NoFalseSignOut`), `endOnAnyRecover401` (`NoFalseSignOut`), `recoverToOldRoute` (`NoPostPastBudget`), and `noRecoverMarkBeforeSend` (`NoUnmarkedRecover`) must each fail on both `oauth-finding-budget-recover` and `oauth-safety-2p`.

### F3a / F3b / F3c — `keychain-finding-{delete,aftersave,relocate}-race` (fixed; were `fail:NoCrossSessionKeychainDelete`)
- **Code:**
  - **F3a:** `internal/account/auth/store.go:236-246` (`DeleteCredential` runs `forget` -> `secret.Delete` after `mutateCredentialFile` releases `auth.Locked`)
  - **F3b:** `internal/account/auth/tx.go:37-40`, `internal/account/auth/store.go:228`, `internal/account/auth/keychain.go:94-101` (`tx.after` runs `afterSave`'s `unindexed` rollback `secret.Delete` after `unlock()` releases `auth.Locked`)
  - **F3c:** `internal/account/auth/keychain.go:118-138` (`relocate` runs `if err != nil && moved { _ = secret.Delete(...) }` after `mutateCredentialFile` releases `auth.Locked`)
- **Plain-English trace:** In all three paths, Process A finishes or fails its file mutation and releases `auth.Locked` before calling `secret.Delete(dir, itemName(profile))`. Process B acquires `auth.Locked`, runs `SaveCredential(dir, profile, s2)` (writing `s2` to both keychain and `user-credentials.json`), and releases `auth.Locked`. Process A then executes its unlocked `secret.Delete`, wiping `s2`'s keychain item while `user-credentials.json` still indexes `s2`. Subsequent `LoadCredential` fails with `errTokensGone` (`ErrNotLoggedIn`) and `Tx.Load` fails with `ErrTokensUnreadable`. (Note: `FailClosedOnKeychainMismatch` still holds — no cross-account token leak occurs — but the live sign-in `s2` is broken.)
- **Real-code replay proofs:**
  - **F3a (`DeleteCredential` + concurrent `SaveCredential(s2)` with `GOMAXPROCS(4)`):**
    ```text
    F3a REPRODUCED on attempt 10066: file indexes s2,
      LoadCredential=not logged in: the system keychain has no tokens for this sign-in,
      Tx.Load=user-credentials.json lists this sign-in, but its tokens could not be read from the system keychain
    ```
  - **F3b (failed `saveReplacing(s1)` with `tx.after` racing `SaveCredential(s2)`):**
    ```text
    F3b REPRODUCED: err1=transient disk full save2Err=<nil> fileSession="s2"(idErr=<nil>)
      LoadCredential=not logged in: the system keychain has no tokens for this sign-in
      Tx.Load=user-credentials.json lists this sign-in, but its tokens could not be read from the system keychain
    ```
  - **F3c (failed `Relocate(dir)` moving file->keychain racing `SaveCredential(s2)`):**
    ```text
    F3c REPRODUCED on attempt 3923: file indexes s2,
      LoadCredential=not logged in: the system keychain has no tokens for this sign-in,
      Tx.Load=user-credentials.json lists this sign-in, but its tokens could not be read from the system keychain
    ```
- **Fix:** every cleanup `secret.Delete` now runs while the process still holds `auth.Locked`. `DeleteCredential` runs `forget` inside the same `lockedWrite` as the file delete. `saveReplacing` and `Tx.Update` call `tx.settle`, which takes back an unindexed keychain item at once and queues only `sweepStale` (which takes the lock itself) in `tx.after`. `relocate` runs its take-back inside its `lockedWrite`. The added time under the lock is one `secret.Delete` (5 s `readTimeout`) on failure paths that already exclude the `overwritten` restore, so the worst case stays inside `lockWait`.
- **Go regression tests:** `internal/account/auth/keychain_race_test.go` (`TestSigningOutNeverTakesANewSignInsKeychainItem`, `TestAFailedFirstSaveNeverTakesANewSignInsKeychainItem`, `TestAFailedRelocationNeverTakesANewSignInsKeychainItem`). Each one runs `SaveCredential(s2)` at the moment of the cleanup delete whenever `auth.Locked` is free, and fails if `s2` loses its keychain item.
- **Model:** the finding configs now pass on fixed code. The breaks `unlockedForget`, `unlockedAfterSave` and `unlockedRelocRollback` put each delete back after the unlock and must fail `NoCrossSessionKeychainDelete`.

## Expected verdicts

`expect.tsv` lists every config and its expected verdict; `breaks.tsv` lists the per-rule vacuity checks.

| Config | Expect | Purpose |
|---|---|---|
| `oauth-safety-2p` | `pass` | Must-pass twin (save and settle failures off): 2 processes under transient 5xx/lost-reply/429/bare401/notSent/409, past-budget `/token/recover`, process crash, server revocation, concurrent re-login (`s2`), and standalone `DeleteCredentialIf`. All 8 safety invariants + deadlock-freedom pass. |
| `oauth-safety-3w-mixed` | `pass` | Must-pass twin: 3 workers (`w1, w2` sharing Process 1's `c.mu`/`c.refreshing`/`c.tokenGen` single-flight; `w3` in Process 2 contending on `auth.Locked`) + concurrent re-login and transient faults. |
| `oauth-safety-2p-savefail` | `pass` | `oauth-safety-2p` with `c.save` failures on (`AllowSaveFail`, one disk failure): the F1 fault together with crash, process exit, revocation, re-login and transient faults. Break `noRotationHold` must fail. |
| `oauth-safety-3w-savefail` | `pass` | `oauth-safety-3w-mixed` with `c.save` failures on: the renewing client's other worker flushes `c.unsaved` and releases its locks while a second process contends. |
| `oauth-liveness` | `pass` (`AllRefreshesTerminate`) | `LiveSpec` (no symmetry): every refresh terminates within `RefreshBudget` (or after `/token/recover`) with zero deadlock or livelock under transient faults, server revocation, and re-login. |
| `oauth-chart` | `pass` | Chart-sized clean `OAuthRefresh` config (156 states, <=500 states for `statechart`). |
| `oauth-finding-unsaved-wipe` | `pass` | Regression for fixed F1: a process whose `c.save` failed keeps `R1`'s rotation lock, so a peer stops with `ErrRotationHeld` instead of replaying `R1` and ending the sign-in. Break `noRotationHold` must fail. |
| `oauth-finding-retired-adopt` | `pass` | Regression for fixed F2a: `refresh` refuses a retired stored pair before adopting it. Break `noStoredRetiredCheck` must fail. |
| `oauth-finding-retired-adopt-shared` | `pass` | F2a with two workers sharing one client (`c.refreshing`, `tokenGen`) and a peer process. Break `noStoredRetiredCheck` must fail. |
| `oauth-finding-settle-clear-fail` | `pass` | Regression for fixed F2b: a refresh that never connected wrote no mark, so a failed disk leaves nothing behind. Break `markBeforeConnect` must fail `NoUnspentMarkLeft`. |
| `oauth-finding-budget-recover` | `pass` | Regression for past-budget recovery: late refreshes persist `spentLongAgo` and route to `/v1/auth/user/token/recover`, modeling a terminal response only for `SESSION_ENDED`. Breaks `endSignInOnBudget`, `endOnAnyRecover401`, `recoverToOldRoute`, and `noRecoverMarkBeforeSend` must fail. |
| `oauth-limit-unconsumed-clear-fail` | `pass` | Formerly `fail:NoFalseSignOut`: a failed clear after a 429 / bare 401 now recovers via `/v1/auth/user/token/recover` once `RefreshBudget` elapses instead of ending the sign-in. Break `endSignInOnBudget` must fail `NoFalseSignOut`. |
| `keychain-safety` | `pass` | Must-pass config on fixed code: 2 concurrent processes across `SaveCredential`, `UpdateCredential`, `DeleteCredential`, `DeleteIf`/`SignOutIf`, `Relocate`, `sweepStale`, disk/keychain failures, `MayLand` late-landing writes, and crashes. All 6 safety invariants + deadlock-freedom pass. |
| `keychain-chart` | `pass` | Chart-sized clean `KeychainDualWrite` config (260 states, <=500 states for `statechart`). |
| `keychain-finding-delete-race` | `pass` | Regression for fixed F3a: `DeleteCredential` runs `forget` (`secret.Delete`) under `auth.Locked`. Break `unlockedForget` must fail. |
| `keychain-finding-aftersave-race` | `pass` | Regression for fixed F3b: a failed first `SaveCredential` takes its keychain item back in `tx.settle` under `auth.Locked`. Break `unlockedAfterSave` must fail. |
| `keychain-finding-relocate-race` | `pass` | Regression for fixed F3c: a failed `Relocate` takes its keychain copy back under `auth.Locked`. Break `unlockedRelocRollback` must fail. |

Vacuity breaks in `breaks.tsv` prove every guarded invariant, temporal property, and deadlock check fails on its own mirrored break:
- `OAuthRefresh.tla`: `noDeleteIfCheck` (`NoCrossSessionDelete`), `noCleanResetOnUnspent` and `markBeforeConnect` (`NoUnspentMarkLeft`), `endSignInOnBudget`, `endOnAnyRecover401` and `noRotationHold` (`NoFalseSignOut`), `noStoredRetiredCheck` (`NoRetiredTokenAccepted`), `noReloadStored` (`NoStaleTokenReplay`), `noSendGuard` and `recoverToOldRoute` (`NoPostPastBudget`), `noRecoverMarkBeforeSend` (`NoUnmarkedRecover`), `noSupersededCap` (`AllRefreshesTerminate`), `reentrantMarkRetired` (`Deadlock`).
- `KeychainDualWrite.tla`: `noSessionIdCheck` (`FailClosedOnKeychainMismatch`), `noTombstoneGen` and `noGenIncrement` (`MonotonicGenerationOnAccountChange`), `noDeleteIfCheck` (`NoCrossSessionDelete`), `noUnreadReplaceGuard` (`UnreadKeychainBlocksReplace`), and `unlockedForget`, `unlockedAfterSave`, `unlockedRelocRollback` (`NoCrossSessionKeychainDelete`, one per fixed F3 path).

## Run it

From the repo root (via the shared Boat/local wrapper once wired into `tests/formal/run.sh`, or inside a `--type large` Boat sandbox):

```sh
tests/formal/run.sh oauth-refresh              # all configs and vacuity breaks
tests/formal/run.sh oauth-refresh configs      # expect.tsv only
tests/formal/run.sh oauth-refresh breaks       # breaks.tsv only
tests/formal/run.sh oauth-refresh one oauth-finding-unsaved-wipe
```

## Bounds and assumptions

- **`OAuthRefresh.tla`:** 2 processes (`w1, w2`) in `oauth-safety-2p`, `oauth-safety-2p-savefail`, `oauth-liveness`, and finding configs; 3 workers (`w1, w2` sharing Process 1 + `w3` in Process 2) in `oauth-safety-3w-mixed` and `oauth-safety-3w-savefail`; `MaxTok = 2` (rotation `R1 -> R2` plus `s2` token `ReloginTok = 3`); `RefreshBudget = 50s` scaled to `Budget = 2..4` ticks with `Margin = 1` tick (`RefreshBudget/10`) and `RetryStep = 1` tick; `MaxTransients = 0..2`; `MaxDiskFails = 0..1`. `RotationHeld` is derived from `cUnsaved` and `procCrashed`, because the Go client keeps a lock for exactly the tokens in `c.unsaved`. `wStartedInDoubt` tracks refreshes that entered with a stored in-doubt mark (pausing immediately via `pauseRenewal` on transient failure inside budget instead of sleeping under `auth.Locked`). `RecoverMark` and `PostRecover*` model `recoverSignIn` persisting `spentLongAgo` before calling `/v1/auth/user/token/recover`. `PostUnspent` does not add the token to `sentOnWire`, so `NoUnspentMarkLeft` checks that zero wire sends and zero crashes leave no mark on disk. `AllowSettleFail` only acts under break `markBeforeConnect`; `AllowUnconsumedClearFail` lets the clear after a 429 / bare 401 fail.
- **Network transit boundary (`sendGuard`):** `PostHeldBackPastBudget` checks `WithinBudget` at the moment `guardedBody.Read` (`token_post.go:101`) decides whether to send. In real networks, a request admitted just before `RefreshBudget` expires can still arrive at the server slightly later, which the server's grace window (>50s) and `retryWait`'s 10% margin absorb.
- **`OAuthRefresh.tla` left out:** `c.profile == ""` anonymous/in-memory mode, caller `ctx` cancellation mid-`lockRefresh` or before `exchange := context.WithoutCancel(ctx)`, `RefreshRefused` SHA-256 hashing details, `ErrWrongEnvironment` checks, `renewalPauses` wall-clock backoff timing details (modeled via `err_unavailable` return + second-pass retry), and `flock` lock-wait timeout (`lockWait = 5m`).
- **`KeychainDualWrite.tla`:** single profile (`default`), 2 concurrent processes (`p1, p2`), 3 sessions (`s1`, `s3` on Account A; `s2` on Account B), token versions `1..2`, `MaxOps = 2..3`, at most 1 in-flight timed-out `MayLand` write (`kcLatePending`) and 1 `InsecureStorage` mode toggle.
- **`KeychainDualWrite.tla` left out:** multiple profiles in `user-credentials.json`, legacy pre-`SessionID` keychain items where `pair.SessionID == ""` (note `keychain.go:39-40` intentionally tolerates empty `SessionID` for backward compatibility with pre-`SessionID` items), `secret.inFlight` 4-slot semaphore contention, and corrupt JSON on disk. Each `secret.Delete` is one atomic step: the model has no late-landing delete. A delete that hits its 5 s `readTimeout` can still finish in the backend after the lock is released, and a sign-in saved in that window would lose its item. That needs a hung keychain plus a concurrent sign-in, and timed-out `secret.Set` calls (`LateKeychainLand`) carry the same kind of gap; closing it would need a keychain item per sign-in.

## Real bug or modeling error?

1. Inspect the counterexample trace (via `statechart` with `oauth-refresh-view.mjs` or `keychain-dual-write-view.mjs`, or `bash tests/formal/oauth-refresh/run.sh one <config>` inside a Boat sandbox) and match each action against the code map above.
2. If a step cannot occur in the Go code, fix the `.tla` model rather than weakening an invariant.
3. If every step matches the Go code, replay it with a focused `go test` (`TERMA_ENV=dev`) in `internal/account/api/` or `internal/account/auth/` before treating it as confirmed, keep the failing config with a sibling must-pass twin, and report it.
4. A `MISMATCH` where a break or finding config passes means the model lost reach to check that guard.

## Keeping it in step

When covered files in `internal/account/api/` or `internal/account/auth/` change, update the matching actions and code map, add a vacuity break for any new guard, rerun `oauth-refresh/run.sh` in a `--type large` Boat sandbox, and advance the sync commit above only once every config and break reports `OK`. The `maintain-formal-verification-skill` skill describes the routine.
