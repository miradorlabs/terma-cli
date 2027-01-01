# Verify hook spool routed flush, background flush turns, and multi-writer routing state CAS (TLA+)

Three TLA+ models covering hook event spool delivery (`internal/spool/`, `internal/delivery/`), which background flushes run, wait or leave (`internal/spool/turn.go`, `internal/cli/spool.go`), and multi-writer routing state CAS (`internal/routing/`, `internal/cli/setup_commit.go`, `internal/relay/daemon/projectrefresh.go`):

1. `SpoolRoutedFlush.tla` — hook `Append` under `flush.lock` racing with `Router.Flush` / `Spool.Flush` under `delivery.lock`, byte-budgeted multi-batch reads, `prune()` above `MaxBytes`, one-shot `userKey` fetch before `sendParcels`, bounded concurrent parcel senders with `revalidate` and `headroom` deadline deferral, `PartialDelivery` requeueing, and `ackBatch`'s `sha256` prefix check.
2. `RoutingStateCAS.tla` — `routing.State.check()` invariants (`Select`, `Deselect`, `ApplyRefresh`, `ApplyOrgAccessLost`, `Project.Epoch`, `Refusals`, `StateAt`), `routing` store CAS primitives (`Update`, `Create`, `Replace`, `ReplaceCorrupt`, `Delete`, `Expect`, `ExpectConsent`, `consentFingerprint`, `Generation`, `ConsentGeneration`, `StateID`), `setup`'s `commitRoutingStateLocked` 3-try retry loop and `verifyActiveLane` / `upsertProject`, and daemon `refreshProject` org-sibling `epochs` snapshots racing with concurrent consent updates, account switches, and teardown.
3. `FlushTurns.tla` — hooks that queue events faster than a flush delivers them, each starting one background flush: `Spool.TakeTurn` (`delivery.lock`, then one of `turnPlaces` waiting places per profile, sign-in and endpoints, else leave), `flushInBackground` leaving when the sign-in changed during its wait, a flush killed at any step, a person's `terma spool flush` competing for `delivery.lock`, and a sign-in switch at any step.

Why TLA+ / TLC: both areas coordinate multiple processes and goroutines across file locks, CAS generations, HTTP delivery windows, and partial failures whose failure modes depend on exact interleavings that unit tests only sample on chosen schedules.

Sync commit: `c4832d89fdb67a8bb1509382e79fa69b8a7fc808`, plus the Finding 1 fix (the parcel worker re-reads `SignIn.Account()` before each POST, `internal/delivery/routed.go:212-215`) and the Finding 2 fix (`setup` pins the baseline `ConsentGeneration`, `internal/cli/setup_commit.go:88, 98`), plus enrollments kept across account switches (`State.departuresTo` and `State.enrollmentFor`, `internal/routing/state.go`).

## Properties checked

### `SpoolRoutedFlush.tla`

Safety invariants are checked at every step and at **POST admission** (`internal/delivery/routed.go:188-216`, under `mu.Lock()` after `p.revalidate`, the `otlpSender` build and the sign-in recheck, before `sender.Send` at line 228). The guarantee ends at admission: a disk change after `mu.Unlock()`, while the request is encoded and sent, is outside it.

| Property | Plain meaning | Harm if broken |
|---|---|---|
| `NoLostConcurrentAppend` | Hook appends arriving while `Flush` releases `flush.lock` during HTTP delivery are never overwritten or dropped by `ackBatch` (including when the spool prefix changes externally). | Committed hook events vanish when a flush rewrites `events.jsonl`. |
| `NoCrossAccountDelivery` | Mid-flush account switches or routing state changes never send Account A's events under Account B's token or to a deselected, refused, blocked, or other-account enrollment. | Telemetry leaks across accounts or lands in a project the user deselected. |
| `NoLostUnsentOnPartialDelivery` | Under `PartialDelivery` across concurrent parcels (HTTP failure, `revalidate` rehold, `rem <= headroom` deferral, `skipSend`, and `prune`), unsent and held events are requeued cleanly without silent loss. | Transient failures or deadline headroom drops silently lose events. |
| `FlushTerminates` (liveness) + deadlock check | Under `LiveSpec`, `Flush` always terminates under `budget` with no infinite requeue loop and no deadlock between `flush.lock` and `delivery.lock`. | Hung or infinite-looping background `terma spool flush`. |
| `NoPostWithStaleSignIn` (Finding 1, **fixed**) | No parcel POST is admitted at `routed.go:188-216` once disk sign-in has already switched away from `p.account` (even before `routing.State` is replaced). | After a user switches sign-in (Step 1 `storeLogin`) before Step 4 replaces `routing.State`, remaining parcels still POST with the cached old token and stripped `terma.user.id`. |

### `FlushTurns.tla`

| Property | Plain meaning | Harm if broken |
|---|---|---|
| `NoneStranded` | Once no flush is running or waiting, a flush signed in as its owner has tried every event queued for the account signed in now, even when one flush was killed. The only exception is the event whose own flush was killed. | A flush leaves because another is waiting, and its event sits in the queue until some later hook. |
| `FewStay` | At most `turnPlaces` flushes wait for each profile, sign-in and set of endpoints, however many hooks fire. With `OneRuns`, no others stay. | Background flushes pile up during an outage and take the machine's CPU. |
| `SendsAsItStarted` | A background flush sends only as the sign-in it started under. | A flush started with an endpoint override sends the next person's token there. |
| `OneRuns` | Only the holder of `delivery.lock` reads and sends. | Two flushes send the same batch. |
| `EveryFlushEnds` (liveness) | Every flush ends once whoever holds `delivery.lock` resumes or dies. | Flush processes that never exit. |

This model has seven breaks in `breaks.tsv`, besides the ones counted under "Expected verdicts": `leaveWhenBusy` (leave without a waiter), `onePlace` (one waiting place, so one kill strands events), `waitTimesOut` (stop waiting while a frozen flush holds the lock), `placeAcrossSignIns` (one person's flushes hold the places of the next), `noSignInCheck` (send after the sign-in changed), `onePlaceForAll` (one place shared by every profile) and `placeNotHeld`. It describes `turn.go` as committed with it, not the sync commit above.

### `RoutingStateCAS.tla`

| Property | Plain meaning | Harm if broken |
|---|---|---|
| `StateCheckAlwaysHolds` | Every committed routing state satisfies `State.check()`: valid account, unique enrollments, personal project last (at most one), non-personal never global, and every project owns its policy. | Corrupt routing state makes hooks and relay fail closed or route to the wrong project. |
| `NoLostConsentOrAccountClobber` (Finding 2, **fixed**) | `setup` (`ExpectConsent`) racing with daemon `refreshProject` (`Expect{Account}`), account switches, teardown, and concurrent `Select`/`Deselect` consent updates never clobbers another account's state or overwrites a concurrent consent change. | Stale `setup` wipes out another account's state or undoes a concurrent project selection/deselection. |
| `MonotonicPolicyRevisionAndEpoch` | Stale-epoch refreshes, stale-epoch `ApplyOrgAccessLost`, and backwards policy revisions never overwrite a newer policy or a re-enrolled project, and per-enrollment `Epoch` and `Policy.Revision` never decrease. | Stale network replies regress policies or wrongly refuse a freshly re-enrolled project. |

## Code map

### `SpoolRoutedFlush.tla`

| Model action / state | Go code (`c4832d89`) |
|---|---|
| `FlushReadAccount` | `internal/delivery/delivery.go:78-82` (`Router.Flush` reads `account := r.SignIn.Account()` once at start) |
| `FlushAcquireDeliveryLock` | `internal/spool/flush.go:62-66` (`flock.Lock` on `delivery.lock`, held across the flush) |
| `ReadBatchAcquireLock` / `ReadBatchAndRelease` | `internal/spool/flush.go:93-105, 156-215, 242-267` (`readFlushBatch` under `flush.lock`, `prune()` when `budget < 0`, `readBatch(batch, max(budget, 0))`) |
| `AdmitBatch` | `internal/delivery/routed.go:20-55`, `internal/delivery/routed_admit.go:20-68, 92-130` (`inLane`, `batchRoutes.profile`, `routeCache.load`, `admit` grouping into `parcels`) |
| `FetchUserKey` | `internal/delivery/routed.go:65-101`, `internal/delivery/delivery.go:121-133, 159-167`, `internal/cli/relay_signin.go:129-162` (`skipSend`, one-shot `userKey` fetch bound to `p.account`) |
| `DeferAllOnHeadroom` | `internal/delivery/routed.go:167-175` (`rem <= headroom` defers all jobs as `undelivered`) |
| `RevalidateParcel` | `internal/delivery/routed.go:185-216`, `internal/delivery/routed_admit.go:70-90` (under `mu.Lock()`, reloads `routing.State`, checks `SameGeneration` / re-runs `admit`, builds `otlpSender` with cached `job.key`, then reholds the parcel when `SignIn.Account() != p.account`) |
| `ParcelSendOK` / `ParcelSendFail` | `internal/delivery/routed.go:222-238` (`sender.Send(reqCtx, wireEvents)` under bounded concurrency `maxParcelConcurrency`) |
| `SendParcelsFinish` / `CollectOutcomes` | `internal/delivery/routed.go:103-121, 133, 257`, `internal/delivery/delivery.go:135-157` (`wg.Wait()`, `reheld`, `deferred`, `recordOutcome`, `settle` returning `*spool.PartialDelivery`) |
| `AckAcquireLock` / `AckWriteAndRelease` | `internal/spool/flush.go:124-142, 217-240` (`ackBatch` under `flush.lock`, `sha256` prefix check at line 227, atomic `tail + requeue` write, `budget -= Consumed`, loop stop condition) |
| `AppendAcquireLock` / `AppendWriteAndRelease` | `internal/spool/spool.go:117-177` (`Append` / `appendEvents` under `flush.lock`, lane tagging, `O_APPEND` write) |
| `EnvSwitchSignIn` / `EnvSwitchRoutingState` | `internal/cli/signin.go:168-175` (Step 1 credential write) vs `internal/cli/setup_commit.go:86` (Step 4 `routing.Replace`) |
| `EnvDeselectEA2` / `EnvBlockEA2` | `internal/routing/state.go:122-187, 243-251` (mid-flush project deselect, refusal, or policy expiry/block) |
| `EnvExternalResetSpool` | External truncation/reset of `events.jsonl` while `flush.lock` is released during HTTP I/O |

### `FlushTurns.tla`

| Model action / state | Go code |
|---|---|
| `Append` | `internal/spool/spool.go` (`appendEvents`), then `internal/cli/hook.go` (`spawnFlush`) |
| `Try` / `Place` / `GetTurn` / `LeavePlace` | `internal/spool/turn.go` (`TakeTurn`, `waitingPlace`: `TryLock` on `delivery.lock`, `TryLock` on each `next-<sender>-<i>.lock`, the poll, and the deferred release of the place once `delivery.lock` is held) |
| `Start` / `ReadSignIn` | `internal/cli/spool.go` (`flushInBackground` comparing `storedSignIn` before and after `TakeTurn`), `internal/delivery/delivery.go` (`Router.Flush` reading `SignIn.Account()`) |
| `Read` / `Send` | `internal/spool/flush.go` (`Flush` with the turn held); one pass over the queue, detailed in `SpoolRoutedFlush.tla` |
| `PersonLoad` / `PersonLock` | `internal/cli/spool.go` (`flushSpool`), `internal/spool/flush.go` (`Flush` waiting for `delivery.lock` until its timeout) |
| `Kill` | A killed flush: the kernel drops its locks |

### `RoutingStateCAS.tla`

| Model action / state | Go code (sync commit above) |
|---|---|
| `SetupLoadBaseline` | `internal/cli/setup_projects.go:84-96`, `internal/cli/setup_commit.go:50, 113-124` (`loadSetupBaseline` keeps the baseline `b.state` and `b.expectPrev = &Expect{Account, StateID}`; `preFetchTarget`) |
| `SetupLoopRead` | `internal/cli/setup_commit.go:58-62` (3-try loop, `verifyActiveLane(account)`, unlocked `routing.Load`) |
| `SetupTryCommit` | `internal/cli/setup_commit.go:51-57, 63-110, 126-161`, `internal/routing/store.go:31-62, 100-276`, `internal/routing/state.go:122-154, 215-276` (`ReplaceCorrupt`, `Create`, `Replace`, baseline `ConsentGeneration` check at line 88, `Update(b.state.ExpectConsent())`, `upsertProject`, `State.check()`) |
| `DaemonSnapshot` | `internal/relay/daemon/projectrefresh.go:130-140, 199-208` (`loadCommitted`, org-sibling `epochs` snapshot before network fetch) |
| `DaemonCommitPolicy` / `DaemonCommitFailure` | `internal/relay/daemon/projectrefresh.go:211, 227-235`, `internal/routing/state.go:115-154`, `internal/routing/store.go:100-150` (`Update(Expect{Account}, ApplyRefresh)`, `sanitizeProjectPolicy`, ownership/revision/epoch checks) |
| `DaemonCommitOrgAccessLost` | `internal/relay/daemon/projectrefresh.go:213-226`, `internal/routing/state.go:156-187` (`ApplyOrgAccessLost` matching `(orgID, authURL)` and snapshotted `epochs[enrID]`) |
| `PeerConsentDeselect` / `PeerConsentSelectP2` | `internal/routing/store.go:100-150, 262-276`, `internal/routing/state.go:215-251` (`Update(ExpectConsent)` calling `Deselect` / `Select`, keeping `StateID` and bumping `ConsentGeneration`) |
| `PeerSwitchSignIn` / `PeerSwitchBackToA` / `PeerAccountBReplace` | `internal/cli/signin.go:168-175`, `internal/cli/setup_commit.go:86`, `internal/routing/store.go:174-208` (concurrent sign-in switch and Account B `Replace`) |
| `DeparturesTo` / `Returned` | `internal/routing/state.go` (`State.departuresTo`, `State.enrollmentFor`), `internal/routing/store.go` (`writeFresh`): `Replace` for another account records the enrollments it ends, and `Select` gives a returning account its own enrollment back one epoch on, so a refresh from before the switch stays stale, and refuses a policy older than the one it left with |
| `PeerTeardown` | `internal/cli/teardown.go:225-244`, `internal/routing/store.go:278-316` (`Delete` / `DeleteCorrupt`) |

### Lifetime of a departed account's enrollments

`State.Departed` keeps an enrollment until its account signs in to the profile again, teardown deletes the state, or setup replaces a state it cannot read. No timer prunes it. The hook spool (`spool.MaxAge`) and the relay outbox (`maxOutboxAge`) let go of queued records after 14 days, but history progress is stored per enrollment (`sessions` in `internal/history/store.go`) and never expires, so pruning an enrollment would lose the returning account's upload checkpoints. A session it had only partly uploaded would then go to the holdings check instead of resuming, and the platform lists a session as held once it has any of it, so the rest would never be uploaded. The list holds one entry of about 300 bytes per account and project.

A `terma` from before `departed` existed drops the field whenever it writes the state, for example on a policy refresh. If one writes the profile's state between an account's departure and its return, through a rollback or two installed versions, the account gets a new enrollment. What it queued under the old one is discarded and its history progress is lost, as before enrollments were kept. `TestAnOlderTermaWritingBetweenSwitchesCostsTheReturningEnrollment` in `internal/routing/state_test.go` pins this limit. The model has no older writers.

## Confirmed findings on `main` (`c4832d89`)

Both findings below were found by TLC, verified step-by-step against the Go source, and replayed against the real Go code with focused `go test` tests (`TERMA_ENV=dev`). Both are fixed: each finding's config now passes as a regression check, and a break puts the old code back (`noSignInRecheck` for Finding 1, `noBaselineConsentPin` for Finding 2).

### Finding 1 (fixed): Stale cached `userKey` admits parcel POST after mid-flush sign-in switch (`flush-finding-stale-signin`)

- **Violated property:** `NoPostWithStaleSignIn` (note: `NoCrossAccountDelivery` still **holds** — Alice's event is sent with Alice's cached token to Alice's still-active enrollment, never Bob's token or Bob's enrollment).
- **Root cause (`internal/delivery/routed.go:85-90, 188-224` and `internal/cli/spool.go:224-242`):** `pass.routed` fetches `userKey` once before `sendParcels` (lines 85–90). Inside each parcel worker `runOne`, `p.revalidate(job.pc, lane)` (line 188) reloads only `routing.State` from disk and never re-checks `p.r.SignIn.Account()`. Because `terma setup` writes the new account's sign-in in Step 1 (`signin.go:168-175`, also revoking the previous session) before replacing `routing.State` in Step 4 (`setup_commit.go:86`), a sign-in switch from Alice to Bob after line 86 leaves `routing.State` on Alice. `revalidate` passes, `EnrolledUser` (`cli/spool.go:234-240`) detects `Bob != Alice` and silently returns `""` (omitting `terma.user.id`), and `sender.Send` still POSTs the parcel with Alice's cached token.
- **Shortest TLC trace (8 steps):**
  1. `FlushReadAccount` -> `fAccount = "A"`
  2. `FlushAcquireDeliveryLock` -> acquires `delivery.lock`
  3. `ReadBatchAcquireLock` -> acquires `flush.lock`
  4. `ReadBatchAndRelease` -> reads `<<"a1", "a2">>` and releases `flush.lock`
  5. `AdmitBatch` -> groups `a1` (`eA1`) and `a2` (`eA2`)
  6. `FetchUserKey` -> fetches `tok-A` once (`parcelKeyOwner = "A"`)
  7. `EnvSwitchSignIn` -> disk sign-in switches `authAccount = "B"` (`diskRoute` still `"A"`)
  8. `RevalidateParcel` -> reloads `diskRoute` (`"A"`, `Active`) without checking `authAccount`, admits POST (`badStaleSignIn = TRUE`).
- **Fix:** the parcel worker (`internal/delivery/routed.go:212-215`) now re-reads `p.r.SignIn.Account()` under `mu.Lock()` as the last step before every parcel POST in user sign-in mode, after `revalidate` and the `EnrolledUser` lookup. When it no longer equals `p.account`, every event the parcel would have sent is reheld and stays in the spool; the next flush runs in the new account's lane, where these events are held as another account's. The model's `RevalidateParcel` reholds the same way, after `revalidate` has dropped or reheld what routing no longer allows, so `flush-finding-stale-signin` and `flush-safety` now check `NoPostWithStaleSignIn` and pass. The `noSignInRecheck` break removes the recheck, and both configs fail `NoPostWithStaleSignIn` again. The recheck also blocks every trace that the token account check in `SignIn.Token` blocks, so the `noTokenAccountCheck` break now removes both checks. The old must-pass twin `flush-twin-revalidate-signin` modeled this fix and is now the default model, so it was removed.
- **Regression tests (`internal/delivery/signin_test.go`):** `TestASignInSwitchMidFlushHoldsTheParcelsNotYetSent` queues two Alice parcels to two projects with `maxConcurrency = 1` and switches the sign-in to Bob when the first parcel reaches the test server. Before the fix both parcels left with Alice's token; now only the first one does, and the second stays queued. `TestASignInSwitchWhileNamingTheUserHoldsTheParcel` switches the sign-in during the `EnrolledUser` lookup; the parcel stays queued instead of leaving with Alice's token and no `terma.user.id`.

### Finding 2 (fixed): `commitRoutingStateLocked` overwrites concurrent same-`StateID` consent updates (`cas-finding-consent-clobber`)

- **Violated property:** `NoLostConsentOrAccountClobber`.
- **Root cause (`internal/cli/setup_projects.go:84-96` and `internal/cli/setup_commit.go:88-108`):** `loadSetupBaseline` sets `b.expectPrev = &routing.Expect{Account: st.Account, StateID: st.StateID}` without `ConsentGeneration`. In `commitRoutingStateLocked`, line 88 checks only `existing.StateID != b.expectPrev.StateID`, and line 98 passes `existing.ExpectConsent()` (re-read inside the loop, not `b.state.ExpectConsent()`) with a `continue` retry on `ErrStaleGeneration` (line 104). If a concurrent consent writer commits `routing.Update(ExpectConsent)` calling `Deselect(enr1)` or `Select(p2)` (bumping `ConsentGeneration` `1 -> 2` while keeping `StateID` unchanged), `commitRoutingStateLocked` either enters line 90 (`!sameSingleProject`) immediately on try 1, or fails `ExpectConsent()` on try 1, retries, reloads the mutated state on try 2, enters line 90, and runs `routing.Replace(&existing.Expect(), account, applyFresh)` — silently re-enrolling the deselected project or deleting `p2`.
- **Scope note:** On `main` (`c4832d89`, after solo-only commit `5961e7ad`), `terma setup` is currently the only production CLI command that mutates project selections (`Select`/`Deselect`), so `cas-safety` (production writers only: `setup` + daemon `refreshProject` + account switch + teardown) passes. The bug triggers against any concurrent caller of `internal/routing`'s exported `Update(ExpectConsent)` + `Select`/`Deselect` CAS contract.
- **Shortest TLC trace (4 steps):**
  1. `SetupLoadBaseline` -> loads `S0` (`Account = A, StateID = 1, ConsentGen = 1, Projects = [p1]`)
  2. `PeerConsentDeselect` -> commits `S1` (`StateID = 1, ConsentGen = 2, Projects = []`)
  3. `SetupLoopRead` -> loads `S1` (`StateID = 1`)
  4. `SetupTryCommit` -> passes line 88 (`StateID 1 == 1`), hits line 90 (`!sameSingleProject`), runs `Replace(&S1.Expect())` -> commits `[p1]` (`badLostConsent = TRUE`).
- **Fix:** `commitRoutingStateLocked` now also returns `ErrStaleGeneration` at `setup_commit.go:88` when `existing.ConsentGeneration` differs from the baseline `b.state.ConsentGeneration`, and its `Update` at line 98 expects `b.state.ExpectConsent()` instead of the state re-read inside the loop. A concurrent `Select` or `Deselect` therefore makes `setup` fail instead of being overwritten, and the retry can no longer fall through to `Replace`. Daemon `refreshProject` writes bump `Generation` only, so `setup` still succeeds across them: the `Update` path does not check `Generation`, and the `Replace` path retries. The account-switch `Replace` (line 86) is unchanged. In the model, branch 4 of `SetupTryCommit` rejects `consentGen` drift and branch 6 expects the baseline's `consentGen`; `cas-finding-consent-clobber` now passes, and the `noBaselineConsentPin` break restores the old checks and fails `NoLostConsentOrAccountClobber` on both `cas-finding-consent-clobber` and `cas-peer-consent`. The old `PinBaselineConsent` constant is gone, and its must-pass twin `cas-twin-pin-consent` is now `cas-peer-consent`, the all-writers config with concurrent `Select`/`Deselect`.
- **Regression tests (`internal/cli/setup_consent_race_test.go`):** `TestSetupDoesNotUndoAConcurrentSelect` and `TestSetupDoesNotUndoAConcurrentDeselect` run a real `terma setup --desktop-grant` and commit a `Select` of a second project, or a `Deselect` of the setup's project, while it fetches the policy. Before the fix setup succeeded and dropped the selected project or re-selected the deselected one; now it fails with `ErrStaleGeneration` and the change stays. `TestSetupSucceedsAcrossAConcurrentDaemonRefresh` and `TestSetupSucceedsAcrossADaemonRefreshOfAMultiProjectState` commit a daemon-style `Update(Expect{Account}, ApplyRefresh)` in the same window, and setup still succeeds. `TestSetupCommitNeverLosesARacingConsentChange` runs `commitRoutingStateLocked` and a `Select` from the same baseline in parallel 40 times and checks that a `Select` that committed is never lost.

## Expected verdicts

`expect.tsv` lists every config and its expected verdict; `breaks.tsv` lists the 25 per-rule vacuity checks (every guarded invariant and temporal property fails on its own mirrored break).

| Config | Expect | Purpose |
|---|---|---|
| `flush-safety` | `pass` | Current code: concurrent hook `Append`, 2 concurrent parcels, `PartialDelivery`, `prune()` (`MaxBytes = 3`), headroom deferral, sign-in/routing switch, deselect, block, external reset. Proves `NoLostConcurrentAppend`, `NoCrossAccountDelivery`, `NoLostUnsentOnPartialDelivery`, `NoPostWithStaleSignIn`, deadlock-freedom. |
| `flush-liveness` | `pass` (`FlushTerminates`) | `LiveSpec` on current code: proves `Flush` terminates under `budget` with requeued held/failed events and concurrent `Append`, with no lock deadlock. |
| `flush-finding-stale-signin` | `pass` | Regression check for Finding 1 (fixed): sign-in switches `A -> B` after the one-shot `userKey` fetch and before `routing.State` updates; the parcel worker reholds the parcel. Fails `NoPostWithStaleSignIn` under the `noSignInRecheck` break. |
| `flush-chart` | `pass` | Chart-sized config (`282` states <= 500) for `statechart` with `flush-view.mjs`. |
| `turns-safety` | `pass` | Four hooks under one sign-in, one flush killed at any step, a person's flush, and a sign-in switch. |
| `turns-profiles` | `pass` | Four hooks under two profiles sharing one spool, with a sign-in switch: neither profile leaves its events to the other's flush. |
| `turns-liveness` | `pass` (`EveryFlushEnds`) | Three hooks, one kill and a person's flush: every flush ends. |
| `cas-safety` | `pass` | Current code with production writers (`setup` + daemon `refreshProject` + `OrgAccessLost` + backwards rev + bad policy payloads + account switch + teardown). Proves all 3 CAS invariants and deadlock-freedom. |
| `cas-account-switch` | `pass` | Current code replacing Bob's baseline state (`bob_p2`) with Alice's state while Bob may re-sign in or replace concurrently. |
| `cas-corrupt` | `pass` | Current code recovering corrupt state via `ReplaceCorrupt` / `DeleteCorrupt` / `Create` with concurrent teardown and account switches. |
| `cas-finding-consent-clobber` | `pass` | Regression check for Finding 2 (fixed): one concurrent same-`StateID` `Deselect`/`Select` while `setup` runs. Fails `NoLostConsentOrAccountClobber` under the `noBaselineConsentPin` break. |
| `cas-peer-consent` | `pass` | All writers, including concurrent `Select`/`Deselect`, daemon refreshes, account switches and teardown. |
| `cas-chart` | `pass` | Chart-sized config (`439` states <= 500) for `statechart` with `cas-view.mjs`. |

Vacuity breaks in `breaks.tsv` (25 checks, all verified failing on their targeted rule):
- `SpoolRoutedFlush`: `noFlushLockOnAck`, `noPrefixCheck`, `noLaneCheck`, `noTokenAccountCheck` (also drops the sign-in recheck), `noRevalidate`, `noSignInRecheck` (on `flush-safety` and `flush-finding-stale-signin`), `dropUndeliveredOnPartial`, `dropReheldOnRevalidate`, `dropDeferredOnHeadroom`, `noBudgetCap`, `reverseLockOrder`.
- `RoutingStateCAS`: `noPersonalLast`, `noGlobalSanitize`, `noPolicyOwnershipCheck`, `noVerifyActiveLane`, `noAccountExpectOnSetup`, `noExpectConsent`, `noBaselineConsentPin` (on `cas-peer-consent` and `cas-finding-consent-clobber`), `noEpochCheckOnRefresh`, `noEpochCheckOnOrgLost`, `noRevCheckOnRefresh`, `sameEpochOnReturn`, `noRevCheckOnReturn` (both on `cas-safety`).

## Run it

From the repo root (via offload where it is installed):

```sh
tests/formal/run.sh spool-routing              # all configs and vacuity breaks
tests/formal/run.sh spool-routing configs      # expect.tsv only
tests/formal/run.sh spool-routing breaks       # breaks.tsv only
tests/formal/run.sh spool-routing one cas-finding-consent-clobber
tests/formal/run.sh spool-routing one flush-finding-stale-signin
```

## Bounds and assumptions

- **`SpoolRoutedFlush`:** Scales `DefaultBatch = 200` to `BatchSize = 2`, `MaxBytes = 16 MiB` to `MaxBytes = 3..4` (1 byte unit per event line), `maxParcelConcurrency = 4` to `MaxConcurrency = 2`, 2 accounts (`A`, `B`), 2 active enrollments (`eA1`, `eA2`) plus `eB1`, up to 4 events (`a1`, `a2`, `a3`, `b1`), and `MaxEnvChanges = 1`. `sha256` prefix comparison is modeled as exact prefix equality (collision-free). Safety is checked at POST admission (`routed.go:188-216`); a disk change landing after `mu.Unlock()` while HTTP I/O is already on the wire is outside admission control.
- **`SpoolRoutedFlush` left out:** `serverKey` mode (`NoPersonLane`, `keystore.Get`, `wrongServerKeyProject`), multi-profile `profileConfig` loading, `noDest` loss recording (`recordNoDestination` / `ImportLosses`), `MaxAge` expiration, `MinInterval` / spool-wide backoff files, `Writable()` probe, HTTP 401/403 `SignIn.Refused` / `SignIn.Retired` callbacks, and `waveTimeout` per-wave cancellation.
- **`FlushTurns`:** 4 hooks with one event each, 2 places, at most one killed flush and one sign-in switch. A frozen flush is one that takes no step for a while. A pass tries every queued event of its sign-in once; whether the server accepts it, and the retry windows after a failure, are left out. With as many kills as places, events can still wait for the next hook. The sign-in check after the wait and the account read that follows it are one step here; in the code a sign-in can land between them. Every flush already had that gap before background flushes took turns. A hook and the flush it starts are assumed to see the same active profile, and flushes that share a place to be equally able to read the sign-in and reach the network; reporting abandoned pushes, which happens before the turn, is left out.
- **`RoutingStateCAS`:** Models one profile, 2 accounts (`A`, `B`), 2 projects (`p1`, `p2`) sharing `org1` (to exercise `ApplyOrgAccessLost` across org siblings), policy revisions `1..3`, bounded `MaxPeerOps = 1..3`, single `setup` actor + single daemon `refreshProject` actor + bounded peer consent/switch/teardown steps. `flock.Locked` is modeled by atomic store transitions, while the unlocked `routing.Load` at `setup_commit.go:62` and daemon snapshot at `projectrefresh.go:200-208` are separate pre-lock steps so all real TOCTOU races are explored.
- **`RoutingStateCAS` left out:** `setup_serverkey.go`'s `checkSetupBaseline` + `keepServerKey` sequence, `history.go:275`'s `OnOrgAccessLost` caller (identical CAS call to `projectrefresh.go:211`), `serverkey_migrate.go`, multi-profile routing files, `WithRoutingRelayGate` outer process serialization, and `persistCommittedPolicies` secondary policy cache writes.

## Real bug or modeling error?

1. Inspect the counterexample trace (via `statechart` with `flush-view.mjs` or `cas-view.mjs`, or `tests/formal/run.sh --local spool-routing one <config>` inside an offload machine) and match every action against the code maps above.
2. If a step cannot happen in the Go code, fix the `.tla` model rather than weakening an invariant.
3. If every step matches the Go code, replay it with a focused `go test` (`TERMA_ENV=dev`, zero Go comments) before calling it confirmed, keep the failing config in `expect.tsv` with a sibling must-pass twin, and report it.
4. A `MISMATCH` where a break or finding config passes means the model lost reach to exercise that guard.

## Keeping it in step

When covered Go code changes, update the matching actions and code maps, add a vacuity break for any new guard, rerun `tests/formal/run.sh spool-routing`, and advance the sync commit only after every config and break reports `OK`.
