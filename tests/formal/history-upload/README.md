# Verify historical session upload transport and parallel discovery (TLA+)

Four TLA+ models cover historical upload in `internal/history/`.

1. `HistoryUploadTransport.tla` — 4 concurrent upload workers sharing one `RoutePacer` and `pauseGate` (with monotonic `epoch` counter bumped on both held and over-budget 429s), running `BeforeAttempt` (policy/routing recheck) and credential lookup before reserving byte-pacing slots, looping top-of-loop gate waits on overlapping HTTP 429 `Retry-After` extensions, and propagating project route stops (policy change or throttle wait budget exhaustion) via `sessionQueue.pool`.
2. `HistoryDiscoveryScan.tla` models the ordered merge window of twice the worker count, companion retention, and draining after completion or cancellation.
3. `HistoryRequestGuards.tla` checks which IDs or content can be sent after a change in setup, selection or checkout, and how retries account for time offline.
4. `HistoryWorktree.tla` checks whether an upgrade, rescan or cache prune can send a missing worktree to Personal or a different repository.

TLC explores interleavings of mutexes, timers, channel handoffs, policy changes, and cancellations that unit tests only sample on chosen schedules.

Sync commit for the request and cache checks is `14428f40a7e7429da388188e811633d6a77090be`.

The original transport and discovery maps retain the earlier baseline `bebf2e5e2c040678989da465e508d54acf7c62d2` and references to `e986edf8`. Entries marked **[plan-3]** cover the scan cache, offline and wake handling, and final request check from sections B, H and I of `plan-3-cli.md`.

### [plan-3] additions

- `HistoryUploadTransport.tla`: transient network and 5xx errors inside `t.credential()` (`CredentialNetErr`), network failures on the POST, and 302/511 or 2xx `text/html` captive portals (`PostNetErr`) go through `sendAttempt.waitOffline`: the worker holds `p.gate` for an offline backoff, bumping its epoch, with zero strikes, then continues to the top so `BeforeAttempt` re-runs (`OfflineSleepWake`). After credential acquisition and the pacing wait, `RoutePacer.Send` re-checks the gate and unconditionally re-runs `req.BeforeAttempt` right before `postOnce` (`FinalCheck`, with its I/O latency in `FinalSettle`). One laptop wake jumps the wall clock past every pending deadline so every `min(wall, mono)` wait clears at once (`WallClockWake`).
- `HistoryDiscoveryScan.tla`: a file whose `scan_cache` row is still valid (`CacheFiles`) finishes as `cache_hit` without reading the transcript, strictly after the pre-scan skip checks.

### [plan-3] finding: a slow final `BeforeAttempt` breaks pace spacing

With the final `BeforeAttempt` placed after the pacing wait exactly as the plan text says, TLC finds a `NoPacingBurst` violation in every transport base config (`Break = "noReReserveAfterSlowRecheck"` reproduces it): worker A reserves slot `[0,1)`, its final `BeforeAttempt` I/O takes a tick, worker B reserves `[1,2)` and runs a fast final check, and both POST at tick 1. This is the same failure as the historical pre-#257 `transport-bug-reserve-before-preflight` bug: slow I/O between the pace slot and the POST. The modeled fix keeps the plan's design and adds one rule: when the final `BeforeAttempt` returns after the start of the worker's reserved slot (`now > slot.end - pace`), `RoutePacer.Send` releases the slot and reserves a new one (then pace-sleeps and re-runs the final check) instead of posting late into a peer's slot. With it, every base config passes. The Go `RoutePacer.Send` must implement the same rule.

## Properties checked

### `HistoryUploadTransport.tla`

Safety invariants are checked at **post admission** (`transport.go:260`, the final `p.gate.snapshot()` check before `t.postOnce` / `client.Do` at line 423), plus top-of-loop preflight entry (`transport.go:229-235`). Go releases `p.gate.mu` at line 260 before starting the HTTP request, so a peer's 429 hold arriving after admission overlaps the already-admitted request on the wire, just like an already in-flight POST.

| Property | Plain meaning | Harm if broken |
|---|---|---|
| `NoPostWhileGateActive` | No worker is admitted past `transport.go:260` while a server 429 `Retry-After` gate is active. | Thundering-herd retries against a rate-limited ingest gateway. |
| `RecheckAfterMidPreflight429` | No worker is admitted past `transport.go:260` without a fresh `BeforeAttempt` after any 429 (including over-budget 429s) that landed while it was mid-preflight or waiting on its pace slot, even if a short `Retry-After` expired before the worker woke up. | The post-429 recheck guard misses a 429 that occurred after `BeforeAttempt` ran. |
| `NoPostAfterPolicyChangeDuring429` | If a project's policy changes during an active 429 `Retry-After`, zero further POSTs are admitted past `transport.go:260` for that project. | A worker that skipped re-running `BeforeAttempt` after a 429 still admits a POST after policy changed during backoff. |
| `NoPacingBurst` | Slow preflight delays cannot collapse paced admissions into a simultaneous burst (`< Pace` apart). | Burst uploads trip the gateway per-user rate limit. |
| `NoBeforeAttemptEnteredWhileGated` | Top-of-loop gate sleep loops via `continue` (`transport.go:234`), so waking from an extended overlapping 429 gate never falls straight into `BeforeAttempt` while the gate is still active. | Redundant `BeforeAttempt` and `t.credential` work during an active 429 backoff. |
| `NoPostAfterPolicyChangeDuringOfflineWait` [plan-3] | If a project's policy changes while any worker is held in an offline wait (network error, wake without network, captive portal, or a transient credential failure), zero further POSTs are admitted for that project. | Laptop wakes on a new network after `terma setup` deselected the project, and queued workers upload it anyway. |
| `NoPostAfterPolicyChangeAfterCredentialOrPace` [plan-3] | A policy change that lands while a worker acquires its credential (a slow but successful OAuth refresh included) or waits on its pace slot, even with zero pacing debt, never lets that worker POST. | A consent change during a 50 s OAuth refresh or a long pace wait slips through. |
| `AllWorkersTerminate` (liveness) + deadlock check | Under `LiveSpec`, every worker eventually completes or exits cleanly on policy change, cancel, or throttle budget exhaustion. | Hung `terma history upload` process. |
| `AllUploadsComplete` (liveness) | Without policy change or cancel, with 429s within budget and [plan-3] the network recovering after at most `MaxNetErr` offline holds, every eligible upload eventually succeeds. | Lost sessions or livelock under transient 429s or Wi-Fi drops. |

### `HistoryDiscoveryScan.tla`

| Property | Plain meaning | Harm if broken |
|---|---|---|
| `BoundedScanWindow` | At most `Window` (twice the worker count) scanned, skipped, or in-flight canceled-read results sit buffered ahead of the ordered merge. | Unbounded heap growth while discovery outruns the merge loop (PR #257 review P2). |
| `BoundedTotalWork` | Buffered scanned/skipped/canceled-read results plus in-flight worker scans and pending `jobs` handoff never exceed `Window`. | Workers scan past the bounded memory window. |
| `SkippedDropsCompanions` | Pre-scan skips (`discover_scan.go:135–148`), feeder cancel backfill (line 91), and worker fast-fail cancels (line 102) never retain companion lists. Reads canceled inside `src.ReadHistory` after line 150 can keep companions and stay bounded by `BoundedScanWindow`. | Large companion slices retained in memory for active/outside/unreadable families. |
| `WriteOncePerResult` | Every buffered-1 `s.results[i]` channel is written at most once. | Worker or feeder goroutine blocks forever on a second channel send. |
| `OrderedMergeComplete` | Under normal completion, every file is scanned and consumed in index order. | Dropped or reordered discovery results. |
| `NoGoroutineLeaks` | When `stop()` returns, the feeder and every worker goroutine have exited. | Leaked goroutines after early return or cancellation. |
| `EventuallyTerminates` (liveness) + deadlock check | Under normal completion, early `stop()`, and `ctx` cancel (both stopping immediately and draining every remaining `get(i)`), discovery always finishes cleanly with zero deadlock. | Hung `stop()` or `get(i)` on Ctrl-C or error. |
| `SkippedNeverScanned` [plan-3] | Active files, unreadable families and files outside the window with no resume or parent check are skipped before reading cached segments or transcripts. | A stale cache hit uploads an active session or one outside `--since`. |

### `HistoryRequestGuards.tla`

| Property | What must hold |
|---|---|
| `NoStaleRequest` | Each data-host attempt checks the current setup, enrollment and required checkout, including the legacy lookup, sign-in replay and prepared-body retry. |
| `ParentInRoute` | Each Codex parent ID must have a route to the child’s enrollment. A lookup stops at the first ineligible ancestor. Eligible parents keep their links. |
| `SetupLossPauses`, `ReplanIfSelected` | Setup loss pauses supervised work. A surviving selection gets a fresh plan after a consent change. A removed enrollment stops. |
| `OfflineBounded` | A finite offline budget caps the total sleep during one outage, including fast retries and jitter. |
| `NoWaitPastBudget` | Lookup and upload retries count elapsed request time. A slow failure can finish after the budget expires. It cannot schedule another wait. |
| `IndependentRetries`, `ReconnectResetsWait` | Only server errors consume the server retry count. A server response ends the previous offline period. |

### `HistoryWorktree.tla`

| Property | What must hold |
|---|---|
| `NoPersonalFallback` | Once the ledger has observed repository evidence for a path, losing the cache row cannot make it an unclaimed Personal path. |
| `OnlyVerifiedOrigin` | Recovery requires evidence from the current parser plus a matching live binding and repository. |
| `SameOwner` | A later witness for a different repository cannot override an earlier owner, even after the original row disappears. |
| `FreshRecovery` | A verified current witness for A permits recovery if the path has no history of conflicting owners. |
| `NoCrossOwnerUpload` | The destination repository must match the owner of the session being uploaded, even after cache expiry. |
| `ConflictPersists` | Once different owners have been observed, every successful load leaves an ambiguous claim and skips recovery. |

## Code map

### `HistoryRequestGuards.tla`

| Action | Code in `internal/` |
|---|---|
| `Change`, `Allowed` | `cli/history_account.go:139` reloads setup and routing. `history/discover_plan.go:185–203` retains required checkouts. `history/route.go:106` validates the current location against the plan. |
| `ParentIDs` | `history/discover_scan.go:114–121,139–151` allows a routing check for a parent outside the upload window. `history/discover_plan.go:124–139,185–189` and `history/parents.go:9–40,61–82` restrict ancestor lookups by enrollment. `history/session_attempt.go:88–98`, `agents/codex/history_context.go:146–169` and `agents/codex/history_records.go:87–90` apply the same check to the parent ID and spawn metadata in the child’s records. |
| `Attempt` for lookups | `history/holdings_batch.go:137–167` attaches the guard per batch or legacy filter. `account/api/client.go:310–325` runs it again on replay. `history/holdings_filter.go:133–181` checks the plans for those IDs. |
| `Attempt` for content | `history/transport.go:201–257` calls the check in `history/session_upload.go:72–99` before credentials and again after pacing. |
| `Stop` | `history/recheck.go:146–210`, `history/holdings_retry.go:177`, `history/route_stop.go:19`, and `cli/history_supervised_outcome.go:41–111` distinguish setup loss, a removed project and a changed plan. |
| `Proceed`, `Offline`, `Server` | `history/transport.go:260–349` classifies responses, resets the outage and charges server retries. `history/transport_config.go:169–206` and `history/holdings_retry.go:64–161` use `history/retry_wait.go:115–160` for bounded offline waits. Both paths record the start of a failed attempt and hold the shared gate before deferring. |

### `HistoryWorktree.tla`

| Action | Code in `internal/history/` |
|---|---|
| `Load` | `uploader.go:212` loads the ledger before scanning. `worktree.go:29–110` collects observations by path and selects witnesses only from current, exact-root rows. `route.go:81–99,128–149` and `worktree.go:200–221` verify the session binding and parent origin. |
| `SaveClaim` within `Load` | `worktree.go:154–198` combines linked, recorded and obsolete origins with the durable owner. Any disagreement blocks recovery. `worktree.go:113–137` inserts a new claim or changes an existing one to `ambiguous` before rows can expire. |
| `Gather` | `discover_plan.go:63–77,134–136` and `waves.go:227–230` plan recovered sessions after every other batch. `t3state/worktree.go:46–80` requires all linked native owners to agree and either a direct link or evidence on the same T3 thread. Deleted or unreadable native bindings veto recovery. `grok/history.go:137–150` and `discover_plan.go:36–60` check summary evidence before opening the event file. `codex/history_context.go:46–48` and `discover_scan.go:195–223` record session origins even when the parse is not cached or ends in an error. |
| `UncachedConflict` | `discover_scan.go:193–211` retains worktree origins when the parser disables caching. `discover_plan.go:148–156,236–250` invalidates conflicting witnesses and saves the claims before upload. `worktree.go:124–137` records the conflict without adding a witness. |
| `Refresh` | `scan_cache.go:75–81,265–295` disables writes if reading or saving the evidence failed. `scan_cache_store.go:17–32,95–123` rejects obsolete parses and writes or prunes scan rows. |

### `HistoryUploadTransport.tla`

| Model action / state | Original code (`e986edf8`) |
|---|---|
| `EnterTop` / `GateSleepWake` | `internal/history/transport.go:225-235`, `internal/history/pacer.go:67-71` (`p.gate.snapshot()`, sleep while `wait > 0`, then `continue` to re-check before `BeforeAttempt`) |
| `RunBeforeAttempt` | `internal/history/transport.go:236-240`, `internal/history/session_upload.go:74-105`, `internal/history/recheck.go:146-208` |
| `CredentialDone` | `internal/history/transport.go:242-248` (`t.credential`) |
| `ReserveSlot` | `internal/history/transport.go:249-253`, `internal/history/pacer.go:23-39` (`RoutePacer.reserve` returns `slot` with `gated` and `epoch`) |
| `ReleaseGatedSlot` | `internal/history/transport.go:250-253`, `internal/history/pacer.go:48-54` (`RoutePacer.release` fast-path tail refund when `reserved.gated \|\| reserved.epoch != gateEpoch`) |
| `PaceSleepWake` | `internal/history/transport.go:254-259` (`t.sleep` on pace wait) |
| `AdmitOrRetryPost` | `internal/history/transport.go:260-275` (`p.gate.snapshot()` checks `until.After(t.now()) \|\| epoch != gateEpoch` before `t.postOnce` / `client.Do` at line 423) |
| `PostResp200` | `internal/history/transport.go:292-296` (`actionInspectSuccess`) |
| `PostResp429` | `internal/history/transport.go:308-319`, `internal/history/retry_wait.go:104-116`, `internal/history/pacer.go:73-86` (`throttle.next`, `p.gate.hold` increments `epoch` and extends `until`; budget exhaustion calls `p.gate.bump()` before returning `TransientError` -> `stopping_budget`) |
| `ThrottleSleepWake` | `internal/history/transport.go:317-320`, `internal/history/pacer.go:88-94` (`Keepalive.sleep`, `p.gate.passed` clears `until` while preserving `epoch`) |
| `PropagateRouteStop` | `internal/history/session_upload.go:188-194,224`, `internal/history/session_queue.go:310-329` (`record` sets `stop` and calls `cancelCause(errWorkerStopped)` on policy change or throttle budget exhaustion) |
| `CancelActiveWorker` | `internal/history/transport.go:226,231,255,278,317` (`ctx.Done()` exits; releases slot on pace sleep cancel) |
| `CredentialNetErr` [plan-3] | `internal/history/transport_post.go` `t.credential()`: retries only genuine network or 5xx errors from `SignIn.Token`, holding `p.gate` (epoch bump) with `RetryPhaseSignIn` keepalives, then `continue` to the top of `RoutePacer.Send` |
| `PostNetErr` [plan-3] | `internal/history/transport.go:259–284` detects network errors and captive portals. `internal/history/transport_config.go:179` handles the offline wait without a strike. |
| `OfflineSleepWake` [plan-3] | `internal/history/sleep_detect.go` `sleepWallAware`, `internal/history/pacer.go` `pauseGate.passed`; the loop continues to the top so `BeforeAttempt` re-runs |
| `FinalCheck` / `FinalSettle` [plan-3] | `internal/history/transport.go` `RoutePacer.Send`: `p.gate` snapshot check and the unconditional `req.BeforeAttempt(ctx)` after credential acquisition and the pace wait, right before `postOnce`; re-reserve the slot when that check returned after the slot's start (TLC finding above) |
| `WallClockWake` [plan-3] | `internal/history/sleep_detect.go` (`min(wall, mono)` deadlines, `sleepJumpThreshold = 30s`, `onWake` closes idle connections and forces a keepalive beat) |

### `HistoryDiscoveryScan.tla`

| Model action / state | Original code (`e986edf8`) |
|---|---|
| `FeederAcquireSlot` | `internal/history/discover_scan.go:86-95` (`s.slots <- struct{}{}` then `jobs <- i`) |
| `FeederTakeCancel` / `FeederBackfillStep` | `internal/history/discover_scan.go:89-93` (`<-workCtx.Done()` fills remaining `s.results[i]` with `workCtx.Err()`) |
| `FeederFinish` | `internal/history/discover_scan.go:85-96` (`defer close(jobs)`) |
| `WorkerTakeJob` | `internal/history/discover_scan.go:100-105` (`for i := range jobs`, `workCtx.Err()` fast-fail with `continue`) |
| `WorkerFinishScan` | `internal/history/discover_scan.go:105,112-151` (`scanHistoryFile`, skipping before assigning `res.companions`; in-flight cancel after line 136 emits `canceled_read` with companions retained); [plan-3] `internal/history/scan_cache.go` lookup after the pre-scan skips (`cache_hit`) |
| `WorkerExit` | `internal/history/discover_scan.go:100-107` (exit when `jobs` closes) |
| `ConsumerGetResult` / `ConsumerReleaseSlot` | `internal/history/discover_scan.go:40-50` (`fileScans.get`: `<-s.results[i]`, then non-blocking `<-s.slots`), `internal/history/uploader.go:333-359` |
| `ConsumerStartEarlyStop` / `ConsumerFinishStop` | `internal/history/discover_scan.go:52-57` (`fileScans.stop`: `cancel()` then `wg.Wait()`), `internal/history/uploader.go:332,334-336,349-351` |

Within `internal/history/`, `waves.go:233–243`, `scan_cache.go:93` and `scan_cache_store.go:44` prefetch up to 250 metadata rows per source in a wave. Larger families use individual reads. `discover_scan.go:123–192` applies the active, cutoff and family checks before using any row. `discover_scan.go:193–211` stages a successful scan only if the parser allows caching. Codex opts out at `internal/agents/codex/history_cwd.go:76–86` when the result depends on the live identity of two directories or checkout roots. `scan_cache.go:22` invalidates older parses. A parent outside the date window may still need a scan to verify a Codex child's route. This counts as a scan or cache hit in the model. The parent remains outside the upload window. `internal/agents/codex/history_cwd.go:117–142` compares the starting checkout with a surviving destination. A removed starting directory requires checking its nearest existing ancestor. A missing destination never inherits a repository from its ancestor. `TestCodexHistoricalOriginFollowsCheckout` checks this filesystem rule outside TLC. The model treats a prefetched row as available metadata. Its cache hit is the later decision to use the row after fingerprint validation. The discovery model excludes SQL execution. The worktree model covers the effect of parser version changes on missing paths.

## Historical bug regressions (fixed in PR #257 and PR #260)

All default `Break = "none"` transport and discovery configs now pass every safety and liveness property. Named expected-fail regression configs pin the historical concurrency bugs this suite caught or replays:

- **F1a & F1b (`f04dfb4b`, fixed in PR #260 via `pauseGate.epoch` + `p.gate.bump()` + `continue` at `transport.go:229-235`):**
  Before PR #260, `pauseGate` stored only `until time.Time` with no epoch counter, and `transport.go:229` used `if` instead of looping back to `top`. A worker stuck in slow `t.credential` (F1a, `transport-bug-no-gate-epoch-preflight`) or in a 4-worker queued pace wait exceeding a short `Retry-After: 1` (F1b, `transport-bug-no-gate-epoch-pace`) could wake after `gate.passed` cleared `until` and admit a POST without re-running `BeforeAttempt`, even if project policy changed during the 429. An over-budget 429 returning before `hold` left peers mid-preflight without an epoch bump (`noOverBudgetEpochBump` break). Removing `continue` at `transport.go:234` (`transport-bug-no-gate-wait-loop`) leaves the pre-sleep `gateEpoch` in place (so the epoch check still blocks a stale POST), but lets an overlapping 429 extension fall straight into redundant `BeforeAttempt`/`t.credential` work while the gate is still active (`NoBeforeAttemptEnteredWhileGated`). Covered by Go regression tests in `internal/history/pacer_test.go` (`TestSlowCredentialSpanningShort429RechecksBeforeAttempt`, `TestPaceSleepSpanningShort429RechecksPolicyAcrossFourWorkers`, `TestUploadRechecksPolicyWhenPaceSleepOutlasts429`, `TestOverBudget429BumpsEpochForPeerInCredential`, `TestOverlapping429ExtendsGateWaitBeforeBeforeAttempt`).
- **Pre-#257 pacing burst (`53eecd0d`, `transport-bug-reserve-before-preflight`):** reserving the pace slot before `BeforeAttempt`/`credential` collapsed paced admissions into a simultaneous burst.
- **Intermediate #257 multi-worker recheck (`30f52b80`, `transport-bug-first-worker-only-recheck`):** setting `gated := until > start` let only the first mid-preflight worker re-check `BeforeAttempt` after a 429.

Note: `pauseGate.epoch` closes strictly the post-429 recheck invariant (and `continue` closes the overlapping-429 preflight-entry guard); it does not alter the ordinary check-then-act window when no 429 occurs (~1.31 s max pace wait for worker 4 with 3.5 MiB chunks at 8 MiB/s). With `transport.go:260` checking `epoch != gateEpoch`, `transport.go:250` (`if reserved.gated || reserved.epoch != gateEpoch`) acts as an early slot-release fast path avoiding wasted pace sleeps behind a 429 gate.

## Expected verdicts

`expect.tsv` lists every config and its expected verdict; `breaks.tsv` lists the per-rule vacuity checks.

| Config | Expect | Purpose |
|---|---|---|
| `transport-safety-4w` | `pass` | 4 workers on fixed code: all 5 safety invariants (`NoPostWhileGateActive`, `RecheckAfterMidPreflight429`, `NoPostAfterPolicyChangeDuring429`, `NoPacingBurst`, `NoBeforeAttemptEnteredWhileGated`) and deadlock-freedom hold under slow preflight, 429s, policy changes, and cancel. |
| `transport-safety-3w-overlapping-429` | `pass` | 3 workers on fixed code with `Max429 = 2 > ThrottleBudget = 1` and slow preflight: exercises overlapping 429 gate extensions, top-of-loop gate re-wait, and over-budget 429 epoch bumps + route stop cancelling peers; all 5 safety invariants pass. |
| `transport-liveness-termination` | `pass` (`AllWorkersTerminate`) | `LiveSpec` on fixed code (3 workers, no symmetry): all 5 safety invariants plus termination with no deadlock or livelock under 429, slow preflight, policy change, and cancel. |
| `transport-liveness-complete` | `pass` (`AllUploadsComplete`) | `LiveSpec` on fixed code (3 workers, `Max429 = 2 <= ThrottleBudget = 2`, no policy change or cancel): exercises overlapping 429s in top-of-loop gate re-wait and proves all 5 safety invariants plus `AllUploadsComplete`. |
| `transport-bug-reserve-before-preflight` | `fail:NoPacingBurst` | Historical bug regression (PR #257 pre-fix `53eecd0d`): reserving slot before preflight collapses paced admissions into a simultaneous burst. |
| `transport-bug-first-worker-only-recheck` | `fail:RecheckAfterMidPreflight429` | Historical bug regression (PR #257 intermediate `30f52b80`): `gated := until > start` without gate epoch lets only the first mid-preflight worker re-check after a 429. |
| `transport-bug-no-gate-epoch-pace` | `fail:NoPostAfterPolicyChangeDuring429` | Historical bug regression (pre-fix `f04dfb4b` Finding F1b): without `pauseGate.epoch`, a 4-worker pace sleep outlasts a short 429 gate and admits POST with stale policy `v1`. |
| `transport-bug-no-gate-epoch-preflight` | `fail:RecheckAfterMidPreflight429` | Historical bug regression (pre-fix `f04dfb4b` Finding F1a): without `pauseGate.epoch`, slow `credential`/preflight spans a short 429 gate and admits POST without re-running `BeforeAttempt`. |
| `transport-bug-no-gate-wait-loop` | `fail:NoBeforeAttemptEnteredWhileGated` | Preflight-entry regression (`transport.go:234` `continue` removed): waking from `gateSleep` after an overlapping 429 extended the gate falls straight into `BeforeAttempt` while the gate is still active. |
| `transport-safety-3w-offline` [plan-3] | `pass` | 3 workers with 2 offline holds (credential and POST network errors), one laptop wake, a 429, slow preflight in both `BeforeAttempt`s, a policy change and cancel: all 7 safety invariants hold. |
| `transport-liveness-offline` [plan-3] | `pass` (`AllUploadsComplete`) | `LiveSpec` (2 workers) with bounded network recovery (2 offline holds), a 429, a wake and slow preflight: every worker terminates and every upload completes, all 7 safety invariants hold. |
| `discovery-safety` | `pass` | 3 workers, `Window = 6` (`2 * |Workers|`), 8 files with skipped families, early `stop()`, and cancel: bounded window (including `canceled_read`), 0 companions on pre-scan skips and fast-fail cancels, write-once, no leaks, no deadlock; [plan-3] 3 files with valid `scan_cache` rows, one of them also skipped. |
| `discovery-cancel-drain` | `pass` (`EventuallyTerminates`) | `LiveSpec` (2 workers): draining every remaining `get(i)` after `ctx` cancel terminates cleanly without deadlock. |
| `discovery-liveness` | `pass` (`EventuallyTerminates`) | `LiveSpec` (2 workers): normal completion, early `stop()`, and cancel all terminate with zero goroutine leaks. |
| `requests-safety` | `pass` | Both lookup and send paths exercise the offline budget. The `lookupExcludedParent`, `emitExcludedParent`, `dropParent` and `trustHeldParent` breaks violate `ParentInRoute`. Reusing a parent decision after its checkout changes (`staleParent`) violates `NoStaleRequest`. The `ignoreLookupTime` and `ignoreSendTime` breaks violate `NoWaitPastBudget`. |
| `worktree-safety` | `pass` | Dropping a claim or writing on failure permits Personal fallback. Trusting old or unchecked evidence permits a wrong recovery. The `forgetOwner` break admits a different owner. Keeping the first durable owner (`keepFirstClaim`) or favoring a linked row over conflicting recorded evidence (`preferLinked`) lets A receive B’s session after pruning. Replacing ambiguity with a fresh owner (`clearAmbiguity`) violates `ConflictPersists`. Ignoring an uncached conflict (`dropUncached`) violates `NoCrossOwnerUpload`. Recovering while a linked session is unobserved (`trustPartial`) or before later batches report their conflicts (`sendEarly`) also violates `NoCrossOwnerUpload`. The same invariant catches trusting another thread (`trustSibling`), ignoring a deleted binding (`ignoreDeleted`) or losing a Grok summary conflict (`ignoreGrok`). Blocking all recovery fails `FreshRecovery`. |

Vacuity breaks in `breaks.tsv` verify each active guard fails when removed from its passing base config: `noGateEpoch`, `noOverBudgetEpochBump`, `noGateWaitLoop`, `noPostGateCheck`, `noGateHold`, `passedClearsAll`, `unboundedWindow` (pre-#257 `53eecd0d`), `keepSkippedCompanions` (pre-#257 `53eecd0d`), `releaseSlotBeforeRecv`, `workerReturnsOnCancel`, and `noCancelBackfill`; [plan-3] `noCredentialRetryGateEpoch` and `skipRecheckAfterOfflineWake` (`NoPostAfterPolicyChangeDuringOfflineWait`), `skipRecheckAfterCredentialOrPace` (`NoPostAfterPolicyChangeAfterCredentialOrPace`), `noReReserveAfterSlowRecheck` (`NoPacingBurst`, the finding above), and `cacheHitBeforeSkipCheck` (`SkippedNeverScanned`).

The `noGateEpoch` break moved from `transport-safety-4w` to `transport-safety-3w-overlapping-429`. With the plan-3 final `BeforeAttempt` and the re-reserve rule, a worker's last `BeforeAttempt` runs in the same tick as its POST, so the gate epoch is load-bearing for `RecheckAfterMidPreflight429` only when an over-budget 429 (which holds no gate) lands in that tick. `transport-safety-4w` (`Max429 = 1 <= ThrottleBudget`) cannot produce one, so the break passes there; `transport-safety-3w-overlapping-429` (`Max429 = 2 > ThrottleBudget = 1`) can, and the break fails there as required.

The historical `transport-bug-*` configs set `FinalRecheck = FALSE`: they pin the pre-plan-3 shape of `RoutePacer.Send` (no final `BeforeAttempt` after the pace wait) so each still reproduces the bug it was written for. Every other transport config sets `FinalRecheck = TRUE`.

## Run it

From the repo root:

```sh
tests/formal/run.sh history-upload              # all configs and vacuity breaks
tests/formal/run.sh history-upload configs      # expect.tsv only
tests/formal/run.sh history-upload breaks       # breaks.tsv only
tests/formal/run.sh history-upload one transport-bug-no-gate-epoch-pace
```

## Bounds and assumptions

The request model uses one project and one optional change between attempts. For one Codex child, it considers every combination of parent and grandparent eligibility. Missing or excluded sessions have no route. The model tracks the family IDs included on behalf of this child, independent of how requests are batched. It allows a batch lookup, legacy fallback or sign-in replay, then an upload and retries. It explores up to five offline or server errors across lookups and sends. The model scales the server retry limit to two per call. The Go defaults are three short retries for a lookup and five for a send. Offline budgets are 0, 1, 3 or 6 ticks. Failed attempts take 0 to 2 ticks and waits after jitter take 1, 2 or 4 ticks before clipping. Checks apply when a request is admitted. Existing requests may complete. The model abstracts clock time, the filesystem, concurrent peer scheduling and parser output. The transport and discovery models below cover their own concurrency bounds. `TestCodexRepeatedMetadataCannotRerouteHistory` checks preview, cached discovery, session IDs and transcript content using the real parser and router.

The worktree model follows one missing path in one account and profile. The path otherwise qualifies for Personal. The first owner is A by symmetry. The cache can be empty, obsolete, current for A, current for B, conflicting across linked owners, or mixed with linked A and unlinked B. A claim is absent, bound to A, or permanently ambiguous. The model records observed conflicts independently from the saved claim. An uncached scan can observe B after a successful load of A and leave the reusable rows unchanged. After a conflict either owner's session can be selected, even when a prune leaves only A or a later scan restores A. A failed ledger read or write prevents refresh. Verification abstracts the filesystem and T3 binding.

`TestWorktreeOwnerConflictSurvivesCacheExpiry` checks the durable claim after one or both rows expire. `TestDeletedWorktreeRejectsConflictEvenAfterLinkedOriginReturns` exercises the upload path. `TestCodexUncachedConflictVetoesDeletedWorktree` checks that the conflict survives without a reusable scan. `TestCodexParentRequiresSameEnrollment` inspects lookup IDs and uploaded attributes across projects and date windows. Go tests cover the parser and filesystem dependencies outside TLC, including `TestCodexHistoricalOriginFollowsCheckout`, `TestCodexRechecksRestoredAliasBeforeHoldings`, `TestCodexDelayedExecutionFromResumedRollout` and `TestCodexOptionalSpawnFieldsCannotHideParent`.

- **Upload transport:** 4 workers in `transport-safety-4w` and `transport-bug-no-gate-epoch-pace`, 3 workers in `transport-safety-3w-overlapping-429`, `transport-liveness-termination`, and `transport-liveness-complete` (without symmetry for `LiveSpec`); 1 chunk per worker, uniform `Pace = 1` tick, `RetryAfter` 2–3 ticks, 1–2 server 429s, `ThrottleBudget` 1–2, at most 2 slow-preflight ticks. Time uses urgent-step discrete ticks: `Tick` advances time while workers sleep or sit in slow preflight I/O (`credential`), but does not insert arbitrary OS preemption pauses between a zero-I/O post-sleep check and admission (so `NoPacingBurst` checks pacer slot spacing rather than OS scheduling jitter).
- **Admission-time boundary (`transport.go:260 -> 423`):** `p.gate.mu` is released at `transport.go:260` before `t.postOnce` calls `client.Do` at line 423. The model checks safety invariants at that admission decision; a peer 429 hold arriving between line 260 and line 423 overlaps the already-admitted request on the wire and is not preventable without holding the gate mutex across HTTP I/O.
- **[plan-3] offline and wake:** at most 2 offline holds of 2 to 3 ticks and one wall-clock wake per run. `sleepWallAware`'s 15 s slices and 5 s wake de-duplication, the foreground `--offline-wait` cutoff (covered separately in `HistoryRequestGuards.tla`), the decoded-rate and wire-rate token buckets inside `pacedReader` (one `Pace` slot per chunk stands for both), and the 20 s body-stream floor are not modeled.
- **Transport left out:** HTTP 401 refresh (`actionRefreshAuth`), 404 legacy path fallback (`actionFallbackLegacy`), gzip compression, `Keepalive` 30 s tick emission, `pacer.go:24` reading `p.t.now()` before `p.mu.Lock()`, `holdings.go`'s separate `pauseGate.wait` loop, and parent-before-child ordering in `sessionQueue.pool`.
- Go defaults to one discovery worker in the background and two to four in the foreground. The model uses 3 workers / `Window = 6` (`discovery-safety`, 8 files) and 2 workers / `Window = 4` (`discovery-cancel-drain`, `discovery-liveness`, 6 files), preserving the exact `discoverWindow = 2 * discoverWorkers` geometry and `NumFiles > Window` backpressure.
- **Discovery left out:** the serial `< discoverWorkers` fast path (`discover_scan.go:70-75`), non-cancel `src.ReadHistory` errors (modeled identically to `canceled_read` in terms of retaining `res.companions` inside the bounded window), and multiple sources' `defer scanned.stop()` lifetime inside `discoverAndPlan` (`uploader.go:332`).

## Real bug or modeling error?

1. Read the counterexample trace (via `statechart` with `transport-view.mjs` or `discovery-view.mjs`, or `tests/formal/run.sh --local history-upload one <config>` in a Boat sandbox) and match each action against the code map above.
2. If a step cannot occur in the Go code, fix the `.tla` model rather than weakening an invariant.
3. If every step matches the Go code, replay it with a focused `go test` in `internal/history/` before treating it as confirmed, keep the failing config with a sibling must-pass twin, and report it.
4. A `MISMATCH` where a break or bug config passes means the model lost reach to check that guard.

## Keeping it in step

When covered Go code changes, update the matching actions and code map, add a vacuity break for any new guard, rerun `tests/formal/run.sh history-upload`, and advance the sync commit above only once every config and break reports `OK`. The `maintain-formal-verification-skill` skill describes the routine.

The disabled sender uses the same lookup and data request guards. The final check in `session_upload.go` also calls `currentInput` in `review_evidence.go`. The [partition model](../history-queue/README.md#disabled-history-sender) covers the additional pending request and finish acknowledgements. It assumes the fixture controller serializes input changes with admission.

For disabled sender discovery, `discover_scan.go` bypasses empty cached segment lists and treats parser loss without segments as incomplete. `TestUploadV2ClaudeInventory` and `TestUploadV2PriorEmptyCache` cover this decision. Each holdings guard builds a fresh input check in `review_enabled.go`. Database snapshots share a read transaction within that guard only. `TestUploadV2FreshDatabaseGuard` and `TestUploadV2EqualStatRetry` check changes between attempts. The model abstracts parsing and snapshot construction as part of admission.
