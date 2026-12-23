# Verify live relay account-switch fencing, hold queues, and project outbox delivery (TLA+)

Two TLA+ models covering live relay account-switch fencing, two-file sign-in pairing, arrival cutoff dropping, bounded hold/pinned queues, and project outbox delivery (`internal/relay/`, `internal/relay/daemon/`, `internal/routing/`, and `internal/cli/relay_signin.go`):

1. `RelayFencing.tla` — concurrent HTTP `/v1/*` export goroutines running `arrivalLane` retries, `observeOnce` / `activate` / `persistedLane` cutoff persistence, two-file `config.json` + `credentials.json` pairing (`readLaneAsOne`, `pairedLane`), `decode(cutoff)` pre-lane dropping, `routePiece` / `sweep` / `sweepPinned` `bindable` confirmation, `holdInto` / `evictOldestLocked` bounded holds, and outbox `SignIn.Token` + `postBatch` pre-send lane fencing across `A -> signed_out -> B -> A` ABA switches and unreadable credential glitches.
2. `RelayOutboxSender.tla` — the project outbox `sender.loop` (`nextBatch` `scanAfter` / `scanFound` / `scanWait` cursor with `ScanCap` pagination, buffered-1 `s.stateChange` and `s.wake` channels, `s.blocked` / `s.keyless` / `backoff`, `enqueueProject`), `resolveBatchPolicy` + `filterQueued` + `postBatch` pre-send `fence()` (lane check, `Recheck` `Generation` + `StateID` check, `ProjectWaits`, `Entry`), background policy refresh + `OnStateChange`, HTTP 401 `Refused` / 403 `ORG_NOT_ACCESSIBLE` (`nudgeRefresh`) / `SIGN_IN_RETIRED` (`Retired`), `dropDeselected`, and `Projects.owner` single- and multi-profile lookup.

Why TLA+ / TLC: every guard spans multiple goroutines and external disk writers (concurrent HTTP exports, the 1 s `sweep` ticker, per-project `sender.loop` goroutines, the background policy refresher, and out-of-process CLI sign-in/deselect writes). Failures depend on exact interleavings across locks, buffered-1 channels, and disk reads that unit tests only sample on chosen schedules.

Sync commit: `c4832d89fdb67a8bb1509382e79fa69b8a7fc808` (2026-12-04), plus the Finding F1 fix (`profileRoute.mayHold` in `internal/relay/daemon/projectprofiles.go`) for `RelayOutboxSender.tla`. Its covered files did not otherwise change through `e9cf8c14`.

## Properties checked

### `RelayFencing.tla`

Safety invariants are checked at **lane activation** (`lane.go:182-254`), **outbox admission** (`route.go:158`, `hold.go:253, 377`), and **pre-send fence admission** (`send.go:45`, `projectsender.go:251`, right before `HTTP.Do` at `send.go:51`).

| Property | Plain meaning | Harm if broken |
|---|---|---|
| `NoCrossAccountSend` | Telemetry captured under account A (or generation G) is never sent with account B's token or to account B's enrollment, never bound under a later ABA generation, and never activates an unpaired two-file sign-in. | Cross-account data leak or misattribution after an account switch or ABA round-trip. |
| `NoPreLaneLeak` | Telemetry timestamped before the active sign-in's `since` cutoff (`relay-lane.json`) is never admitted to the outbox. | Telemetry generated under an earlier account or before sign-in leaks into the new account's project. |
| `BoundedHold` | `r.heldN <= MaxHeld` always holds and equals the exact total of items in `r.held` and `r.pinnedHold` across `holdInto`, `evictOldestLocked`, `sweep`, and `sweepPinned`. | Unbounded relay memory growth or accounting drift while sessions wait for claims or policy. |
| `NoStaleHoldRelease` | Held or pinned parts from a superseded `(account, generation)` lane are never released into the outbox after a switch (including ABA `A(1) -> B(2) -> A(3)`). | Pre-switch held telemetry binds and leaves under a later sign-in. |

### `RelayOutboxSender.tla`

Safety invariants are checked at **pre-send fence admission** (`send.go:45`, `projectsender.go:250-276`) and `SignIn.Retired` (`relay_signin.go:192-206`). Liveness properties are checked under `LiveSpec`.

| Property | Plain meaning | Harm if broken |
|---|---|---|
| `NoCrossAccountSend` | No batch passes `postBatch` `fence()` with a mismatched token or after an account switch, and an in-flight `SIGN_IN_RETIRED` for account A never retires account B's sign-in. | Cross-account send or cross-account sign-in retirement after a switch. |
| `NoSendAfterDeselectOrOrgLoss` | Once a project is deselected or `OrgAccessLost` commits before `postBatch` `fence()`, zero further batches pass the fence. | Telemetry sent to a deselected project or an organization the user lost access to. |
| `NoContentLeakOnPolicyNarrowing` | If policy narrows (e.g., `IncludePrompts: true -> false`, via `Generation` bump or `StateID` replace) between `filterQueued` (`forward.go:200`) and `postBatch` `fence()` (`send.go:45`), the fence aborts the send so wider-filtered data never leaves. | Prompt or tool content leaks after an admin narrows project content policy. |
| `KeepsQueueWhileOwnerUnknown` | While another profile may still hold account A's enrollment (its config or routing state is missing or unreadable), a project missing from A's active profile keeps its queued entries. | Queued telemetry is thrown away for a project another profile still sends to. |
| `DeselectedOrRefusedEventuallyDiscarded` (liveness) | Once a project is deselected or `OrgAccessLost` commits while its account is active, all queued outbox entries are eventually discarded. | Queued telemetry for a deselected/revoked project lingers indefinitely in the outbox (Finding F1 in multi-profile configs, fixed). |
| `NoStrandedEntries` (liveness) | `sender.loop` (`nextBatch` `scanAfter` cursor + `ScanCap` pagination + buffered-1 `stateChange` / `wake` channels + `s.blocked`) never permanently strands an eligible queued entry after its project or entry unblocks or a new entry is enqueued. | Queued telemetry silently stalls in the outbox after transient blocks or policy refreshes. |

## Code map

### `RelayFencing.tla`

| Model action / state | Go code (`c4832d89`) |
|---|---|
| `EffectiveDiskLane` | `internal/cli/relay_signin.go:60-111` (`signInSource.Lane`, `readLaneAsOne`, `readAccount`), `internal/cli/pairing.go:11-16` (`pairedLane`) |
| `SwitchAccountAtomic` / `SwitchTwoFileStep1` / `SwitchTwoFileStep2` | `internal/account/auth/store.go:108-117` (`Generation++` on lane change), `internal/cli/pairing.go:18-29` (`pairProfile` updates `config.json` separately from `credentials.json`) |
| `ObserveResult` | `internal/relay/lane.go:182-254` (`observeOnce`, `activate`, `applyLocked`, `persistedLane`) |
| `StartExport` | `internal/relay/relay.go:230`, `internal/relay/lane.go:54-62` (`arrivalLane` initial `r.lanes.snapshot()`) |
| `ArrivalObserve` | `internal/relay/lane.go:63-93` (`arrivalLane` retry loop, line 73 `retried && (o.changes != startChanges \|\| startLane != "" && (startLane != o.account \|\| startGen != o.gen))`) |
| `DecodeAndCutoff` | `internal/relay/relay.go:239-273` (`observeLane`, `staleLane`, `decode(cutoff)`), `internal/relay/cutoff.go:22-54` (`dropBeforeLane`) |
| `RouteJudge` / `RouteBind` | `internal/relay/route.go:116-173` (`route` under `deliverMu`, `staleLane`, `judge`/`decideProjects`, `bindable` -> `confirmLane`, `deliver`/`holdInto`), `internal/relay/projects.go:151-248` (`decideProjects`, `projectReady`) |
| `HoldInsert` | `internal/relay/hold.go:55-122` (`holdInto`, `evictOldestLocked` priority: unnamed `held`, then named `held`, then `pinnedHold`) |
| `SweepHeldStart` / `SweepHeldBind` | `internal/relay/hold.go:124-257` (`sweep`: `observeLane`, `staleLane`, `judge`, `bindable`, `holdInto` to `pinnedHold`, `deliver`) |
| `SweepPinnedStart` / `SweepPinnedBind` | `internal/relay/hold.go:275-380` (`sweepPinned`: `staleLane`, `laneActive`, `Recheck`, `projectReady`, `bindable`, `deliver`) |
| `SenderFetchToken` | `internal/relay/send.go:29-40` (`SignIn.Token(ctx, account)`), `internal/cli/relay_signin.go:129-162` |
| `SenderFenceAndPost` | `internal/relay/send.go:44-51`, `internal/relay/projectsender.go:250-253`, `internal/relay/lane.go:335-343` (`laneActive`, `mayLeaveAccount`) |

### `RelayOutboxSender.tla`

| Model action / state | Go code (`c4832d89`) |
|---|---|
| `OwnerWaits` / `OwnerRecheck` / `EntryVerdict` | `internal/relay/daemon/projectprofiles.go` (`Projects.owner`, `profileRoute.mayHold`), `internal/relay/daemon/projects.go:124-197` (`Recheck`, `ProjectWaits`, `Entry`, `Selected`), `internal/routing/recheck.go:18-44` (`Router.Recheck`), `internal/routing/state.go:73-85` (`StateAt`) |
| `NextBatch` / `NextBatchSetKeyless` / `ScanLoop` | `internal/relay/forward.go:155-176` (top-of-loop `<-s.stateChange` drain + `resetScan`), `internal/relay/projectsender.go:100-238` (`checkEntry`, `checkProjectWaits`, `nextAfter`, `nextBatch`, `scanAfter`/`scanFound`/`scanWait`, `setKeyless`) |
| `ResolvePolicy` | `internal/relay/forward.go:177-185`, `internal/relay/projectsender.go:239-245` (`resolveBatchPolicy`), `internal/relay/projects.go:227-248` (`projectReady`), `internal/relay/daemon/projects.go:199-259` (`Resolve`) |
| `FilterQueued` | `internal/relay/forward.go:200-209`, `internal/relay/send_policy.go:28-65` (`filterQueued`) |
| `FetchToken` | `internal/relay/send.go:29-40`, `internal/cli/relay_signin.go:129-162` (`SignIn.Token`, `RetiredAt` check at line 141) |
| `PreSendFence` | `internal/relay/send.go:44-48`, `internal/relay/projectsender.go:246-277` (`postBatch` pre-send `fence()` checking `laneActive`, `mayLeaveAccount`, `checkProjectWaits`, `checkEntry`, `rc.Generation() != s.gen \|\| rc.StateID() != s.stateID`) |
| `HTTP200Sent` / `HTTP403OrgNotAccessible` / `HTTP401Refused` / `HTTPSignInRetired` | `internal/relay/send.go:51-95` (`HTTP.Do`, 2xx, `ReasonSignInRetired` -> `SignIn.Retired`, 401 -> `SignIn.Refused`, 403 `ORG_NOT_ACCESSIBLE` -> `nudgeRefresh`), `internal/relay/forward.go:211-259`, `internal/cli/relay_signin.go:183-206` |
| `WakeByStateChange` / `WakeByPoke` / `WakeByTimer` | `internal/relay/forward.go:123-153` (`resetScan`, `sleep`: `wake = nil` when `backoff > 0`, `<-s.stateChange` wakes even during `backoff > 0`) |
| `CommitPolicyNarrow` / `CommitStateReplaceNarrow` / `CommitUnblockProject` / `CommitUnblockEntry` / `CommitOrgAccessLost` / `CommitDeselect` | `internal/routing/store.go:100-208` (`Update` monotonic `Generation`, `Replace` fresh `StateID`), `internal/routing/state.go:122-187,243-251` (`ApplyRefresh`, `ApplyOrgAccessLost`, `Deselect`), `internal/relay/daemon/projectrefresh.go:199-248` |
| `DeliverOnStateChange` | `internal/relay/daemon/projectrefresh.go:22-27` (`projects.Invalidate()`, `r.OnStateChange`), `internal/relay/projects.go:264-276` (`OnStateChange`: `invalidateProjectPolicy`, `setKeyless(false)`, `s.stateChange <- struct{}{}`, `s.poke()`) |
| `NudgeDismissWhenGone` | `internal/relay/daemon/projectrefresh.go:96-99`, `internal/relay/send.go:91` (`defer delete(r.nudging, enrollment)`) |
| `SweepDropDeselected` | `internal/relay/hold.go:143`, `internal/relay/projectsender.go:279-287` (`dropDeselected`) |
| `EnqueueNewEntry` | `internal/relay/projectsender.go:34-58` (`enqueueProject`: `s.push`, `s.keyless = s.keyless && blocked`, `if !blocked { s.poke() }`) |

## Findings on `c4832d89`

### Finding F1 (fixed): Deselecting a project in a multi-profile config never discarded its queued outbox entries (`sender-finding-multiprofile-deselect`)

- **Broken property:** `DeselectedOrRefusedEventuallyDiscarded` (Property 2 liveness; safety `NoSendAfterDeselectOrOrgLoss` still holds — zero further batches are sent).
- **Root cause in Go:** When enrollment `e-work` is deselected from active profile `"work"` (account Alice) while `config.json` also lists another profile `"home"` belonging to account Bob (or lacking a valid routing state file), `Projects.owner("e-work", alice, true)` (`internal/relay/daemon/projectprofiles.go:113-155`):
  1. Checks `"work"`: loads valid routing state for Alice (`pr.ok = true, pr.st.Account == alice`), sees `"e-work"` is absent, and continues scanning.
  2. Loads all profiles from `config.json` (`projectprofiles.go:146-148`) and checks `"home"`: sees `pr.st.Account == bob != alice` (or `!pr.ok`), which sets `waits = true` (`projectprofiles.go:126-132`).
  3. Returns `profileRoute{}, found = false, waits = true`.
  4. `Projects.Recheck` (`internal/relay/daemon/projects.go:124-130`) computes `ok: found || !waits` = `false`, so `ProjectWaits()` (`projects.go:154-157`) returns `Wait(WhyNoState), true` instead of letting `Entry()` return `Discard(WhyDeselected)`.
  5. `Projects.Selected` (`projects.go:194-197`) returns `found || waits` = `true`, so `dropDeselected()` (`projectsender.go:279-287`) never drops the deselected project's queue either.
- **User-visible harm:** Queued telemetry for a deselected project stays on disk for up to 7 days (until the outbox janitor expires it), while `sender.loop` wakes every `keylessRetry` (1 minute) only to see `Wait(WhyNoState)` and go back to sleep. Pinned holds for that project also wait out the 15-minute `policyHold` and report `policy_timeout` loss instead of `project_deselected`.
- **Shortest TLC counterexample on `c4832d89` (now `sender-finding-multiprofile-deselect+otherAccountWaits`):**
  1. Project `"e-work"` is active for Account A with 1 queued entry (`OtherProfile = "otherAccount"` with break `otherAccountWaits`).
  2. User deselects `"e-work"` (`CommitDeselect`), relay notifies sender (`DeliverOnStateChange`).
  3. `NextBatch` calls `OwnerRecheck` -> sees `projectWaits = TRUE` (`WhyNoState`) -> `NextBatchSetKeyless` marks sender blocked and sleeps `keylessRetry`.
  4. `WakeByPoke` / `WakeByTimer` wakes sender -> loops `NextBatch -> NextBatchSetKeyless -> sleeping` forever while `SweepDropDeselected` stays disabled (`Selected == true`).
- **Real-code replay proof (`c4832d89`):** Replayed with a temporary focused Go test `TestReproMultiProfileDeselectStrandsQueuedEntries` in `internal/relay/daemon` running `TERMA_ENV=dev go test -v ./internal/relay/daemon -run TestReproMultiProfileDeselectStrandsQueuedEntries` (real `NewProjects` with `Active` + `Profile` callbacks, real `relay.New`, real `routing.Update` calling `s.Deselect("e-work")`, `projects.Invalidate()`, and `r.OnStateChange("e-work")`), then removed to keep the worktree green:
  ```text
  === RUN   TestReproMultiProfileDeselectStrandsQueuedEntries
      repro_finding_tmp_test.go:157: single-profile: Selected=false ProjectWaits=false("") queuedAfter=0 deselectedDrops=1
      repro_finding_tmp_test.go:160: multi-profile:  Selected=true ProjectWaits=true("no_routing_state") queuedAfter=1 deselectedDrops=0
      repro_finding_tmp_test.go:166: CONFIRMED BUG: multi-profile deselect leaves Selected=true ProjectWaits=true("no_routing_state") queuedAfter=1 deselectedDrops=0
  --- FAIL: TestReproMultiProfileDeselectStrandsQueuedEntries (2.54s)
  ```
- **Fix:** `Projects.owner` now asks `profileRoute.mayHold(account)` before it lets a profile set `waits`. A profile whose routing state is verified for another account, or whose config is bound to another account (or signed out) with no readable routing state for this account, can never own this account's enrollment, so it is skipped. `owner` still waits when no profile at all is verified for the account, for example when `terma setup` moves the only profile from Alice to Bob between the relay's lane check and `Recheck`, so a discard needs a verified profile that no longer holds the enrollment. A profile still makes `owner` wait when its config does not load, its routing state is unreadable, or its config or routing state names this account but the two do not verify together. The model mirrors this as `OwnerWaits`; `OtherProfile = "otherAccount"` now passes, and break `otherAccountWaits` restores the old rule and fails `DeselectedOrRefusedEventuallyDiscarded` again.
- **Go regression tests:** `internal/relay/daemon/projects_deselect_test.go`: `TestProjectsDeselectWithOtherProfilesDiscardsOrWaits` (11 sibling shapes, discard or wait), `TestProjectsOwnerFindsSelectedProjectBesideOtherProfiles`, and `TestRelayDiscardsDeselectedQueueBesideAnotherAccountsProfile` (real `relay.New`, a queued entry after a 503, deselection, `OnStateChange`, `dropped.project_deselected.logs = 1`, empty outbox). On `e9cf8c14` the three other-account and signed-out cases and the relay test fail.
- **Fail-closed twin:** `sender-safety-multiprofile-unknown` (`OtherProfile = "sameAccountUnknown"`) keeps the queue after deselection (`KeepsQueueWhileOwnerUnknown`; break `unknownOwnerDiscards` makes it fail) and still passes every safety invariant. `DeselectedOrRefusedEventuallyDiscarded` is not claimed for it: the queue waits until that profile's state is readable again or the outbox janitor expires it.
- **Sibling must-pass twin:** `sender-liveness-deselect-orgloss` (`OtherProfile = "none"`) proves that single-profile deselection and `OrgAccessLost` (including 403 `ORG_NOT_ACCESSIBLE` -> `nudgeRefresh` -> `OnStateChange`) both block sends and discard every queued entry cleanly.

## Expected verdicts

`expect.tsv` lists every config and its expected verdict; `breaks.tsv` lists the 16 per-rule vacuity checks. All 24 checks finish in ~21 s on a `large` Boat sandbox (excluding sandbox boot and OpenJDK install).

| Config | Expect | States | Time | Purpose |
|---|---|---:|---:|---|
| `fencing-chart` | `pass` | 207 | 1s | Chart-sized (`<=500` states) `RelayFencing` config for `statechart` visualization across switch, pre-lane cutoff, hold/sweep, and pre-send fence. |
| `fencing-safety-aba` | `pass` | 432,110 | 4s | 2 concurrent exports across full `A -> signed_out -> B -> A` ABA switches, two-file non-atomic switches, unreadable glitches + `arrivalLane` retries, `decode(cutoff)`, and outbox `Token` + `fence`. |
| `fencing-safety-hold-pin` | `pass` | 485,358 | 4s | 2 concurrent exports with unclaimed hold, `pinnedHold`, `evictOldestLocked` (`MaxHeld = 1`), `sweep`/`sweepPinned`, and `bindable` across switches/ABA and glitches. |
| `sender-safety-fences` | `pass` | 11,532 | 0s | Project outbox sender safety across policy narrowing (`Generation` bump + `StateID` replace), deselection, `OrgAccessLost`, 401 `Refused` / 403 `ORG_NOT_ACCESSIBLE` / `SIGN_IN_RETIRED` (`Retired`), and account switches. |
| `sender-liveness-no-stranded` | `pass` (`NoStrandedEntries`) | 2,298 | 1s | Pure event-driven liveness (`AllowTimerWake = FALSE`): project unblock, per-entry `Wait -> SendNow` with `scanAfter` cursor and `ScanCap < MaxEntries` pagination, policy narrowing abort/retry, concurrent `enqueueProject`, and buffered-1 `stateChange`/`wake` races. |
| `sender-liveness-deselect-orgloss` | `pass` (`DeselectedOrRefusedEventuallyDiscarded`) | 169 | 1s | Sibling must-pass twin of F1 (`OtherProfile = "none"`, chart-sized): single-profile deselection and 403 `ORG_NOT_ACCESSIBLE` nudge -> `OrgAccessLost` -> immediate `stateChange` wakeup out of `refusedBackoff` and full queue discard. |
| `sender-finding-multiprofile-deselect` | `pass` (`DeselectedOrRefusedEventuallyDiscarded`) | 107 | 1s | Finding F1, fixed (`OtherProfile = "otherAccount"`, chart-sized): with another account's profile in `config.json`, deselection discards every queued entry. |
| `sender-safety-multiprofile-unknown` | `pass` | 9,756 | 1s | Fail-closed twin (`OtherProfile = "sameAccountUnknown"`): a profile that may still hold A's enrollment keeps the deselected queue (`KeepsQueueWhileOwnerUnknown`) with every safety invariant across policy narrowing, `OrgAccessLost`, account switches and 401/403/retired replies. |

Vacuity breaks in `breaks.tsv` prove each guarded invariant and temporal property fails when its mirrored guard is removed:
- `RelayFencing.tla`: `noCutoffDrop` (`fail:NoPreLaneLeak`, 4,179 states), `noRetryGenCheck` (`fail:NoCrossAccountSend`, 1,802 states), `noTwoFilePairing` (`fail:NoCrossAccountSend`, 242 states), `noSendTokenFence` (`fail:NoCrossAccountSend`, 41,076 states), `noBindableConfirm` (`fail:NoStaleHoldRelease`, 12,795 states), `noHoldEviction` (`fail:BoundedHold`, 34,844 states).
- `RelayOutboxSender.tla`: `noGenCheckInFence` (`fail:NoContentLeakOnPolicyNarrowing`, 518 states), `noStateIDCheckInFence` (`fail:NoContentLeakOnPolicyNarrowing`, 443 states), `noFenceDeselectCheck` (`fail:NoSendAfterDeselectOrOrgLoss`, 399 states), `noFenceLaneCheck` (`fail:NoCrossAccountSend`, 581 states), `noRetiredSessionMatch` (`fail:NoCrossAccountSend`, 1,100 states), `noScanAfterReset` (`fail:NoStrandedEntries`, 2,074 states), `noStateChangeWake` (`fail:DeselectedOrRefusedEventuallyDiscarded`, 128 states), `noPokeOnEnqueue` (`fail:NoStrandedEntries`, 2,281 states), `otherAccountWaits` (`fail:DeselectedOrRefusedEventuallyDiscarded`, 97 states), `unknownOwnerDiscards` (`fail:KeepsQueueWhileOwnerUnknown`, 148 states).

## Run it

From the repo root (once wired into `tests/formal/run.sh`), or directly inside a `--type large` Boat sandbox:

```sh
tests/formal/run.sh relay-fencing              # all configs and vacuity breaks
tests/formal/run.sh relay-fencing configs      # expect.tsv only
tests/formal/run.sh relay-fencing breaks       # breaks.tsv only
tests/formal/run.sh relay-fencing one sender-finding-multiprofile-deselect
```

## Bounds and assumptions

- **`RelayFencing.tla`:** 2 concurrent HTTP export workers with `SYMMETRY Perms` (`fencing-safety-aba`, `fencing-safety-hold-pin`), up to 3 account switches (`A -> signed_out -> B -> A` ABA), `MaxHeld = 1` record capacity (scaled from `maxHeld = 50000` so eviction triggers with 2 workers), `HoldTTL = 1`, `MaxGlitches = 1`, `MaxRetries = 1`, discrete monotonic logical clock advancing on committed switches (`lane.go:227` assumes monotonic wall clock; clock step-backs are covered separately by `cutoff_test.go:500`).
- **`RelayOutboxSender.tla`:** 1–3 ordered entries (`MaxEntries = 3`, `ScanCap = 2`, `MaxBatch = 1` in `sender-liveness-no-stranded` to exercise `ScanCap` multi-pass pagination; `MaxEntries = 2, MaxBatch = 2` in `sender-safety-fences` and `sender-liveness-deselect-orgloss`), 1–2 background policy/account mutations, 1 bounded transient HTTP 401/403/retired failure.
- **Pre-send admission boundary (`send.go:45 -> 51`):** `postBatch` `fence()` runs right before `HTTP.Do` (`send.go:51`). A switch, deselection, or policy narrowing committing *after* `fence()` returns overlaps the already-admitted HTTP request on the wire and is outside what a client-side pre-POST fence can prevent.
- **Left out:** a profile switching accounts while the sender runs, and the full `profileRoute.mayHold` table (`OtherProfile` is a fixed constant and account A's active profile stays verified; `internal/relay/daemon/projects_deselect_test.go` covers both, including `owner` waiting when no profile is verified for the account, or when a profile's state records the enrollment as one this account may return to), legacy non-project routes (`s.project == nil`), `maxHeldBytes` protobuf byte-size cap (modeled via record count `maxHeld`), `expandHeldPieces` multi-session splitting, `tokenSeedTime` upgrade bootstrapping when `relay-lane.json` is absent on first launch, `config.json` harness-list changes (`profileHarnesses` does not bump `routing.State.Generation`), multi-signal interleaving in `scanAfter` (modeled as a single sorted key stream), `single = true` 400-refused batch splitting, and graceful shutdown draining (`r.stopping` / `dropHeldAtExit`).

## Real bug or modeling error?

1. Read the counterexample trace (via `statechart` with `fencing-view.mjs` or `sender-view.mjs`, or `bash tests/formal/relay-fencing/run.sh one <config>` inside a Boat sandbox) and match each action against the code map above.
2. If a step cannot occur in the Go code, fix the `.tla` model rather than weakening an invariant.
3. If every step matches the Go code, replay it with a focused `TERMA_ENV=dev go test` before calling it confirmed, keep the failing config with a sibling must-pass twin, and report it.
4. A `MISMATCH` where a break or finding config passes means the model lost reach to check that guard (or a bug was fixed — verify and promote if fixed).

## Keeping it in step

When covered Go code changes, update the matching actions and code map, add a vacuity break for any new guard, rerun `relay-fencing/run.sh` in a `--type large` Boat sandbox, inspect changed charts with `statechart`, and advance the sync commit above only once every config and break reports `OK`. The `maintain-formal-verification-skill` skill describes the routine.
