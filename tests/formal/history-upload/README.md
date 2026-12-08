# Verify historical session upload transport and parallel discovery (TLA+)

Two TLA+ models covering the concurrent historical upload pipeline introduced in PR #254 and PR #257 and hardened in PR #260 (`internal/history/`):

1. `HistoryUploadTransport.tla` — 4 concurrent upload workers sharing one `RoutePacer` and `pauseGate` (with monotonic `epoch` counter bumped on both held and over-budget 429s), running `BeforeAttempt` (policy/routing recheck) and credential lookup before reserving byte-pacing slots, looping top-of-loop gate waits on overlapping HTTP 429 `Retry-After` extensions, and propagating project route stops (policy change or throttle wait budget exhaustion) via `sessionQueue.pool`.
2. `HistoryDiscoveryScan.tla` — the bounded parallel discovery worker pool feeding the ordered merge window (`discoverWindow = 2 * discoverWorkers`, 16 slots in Go), dropping companion lists on pre-scan skips and fast-fail cancels, counting in-flight canceled reads against the window, and draining on normal completion, early `stop()`, and external `ctx` cancellation.

Why TLA+ / TLC: both areas are multi-goroutine state machines whose failure modes depend on exact interleavings of mutexes, timers, channel handoffs, policy changes, and cancellations that unit tests only sample on chosen schedules.

Sync commit: `72cddbb6c9f9b3aa9e1f71d3acfca3490f58814c` (transport line references; `HistoryDiscoveryScan.tla` code is unchanged since `e986edf8`).

## Properties checked

### `HistoryUploadTransport.tla`

Safety invariants are checked at **post admission** (`transport.go:260`, the final `p.gate.snapshot()` check before `t.postOnce` / `client.Do` at line 418), plus top-of-loop preflight entry (`transport.go:229-235`). Go releases `p.gate.mu` at line 259 before starting the HTTP request, so a peer's 429 hold arriving after admission overlaps the already-admitted request on the wire, just like an already in-flight POST.

| Property | Plain meaning | Harm if broken |
|---|---|---|
| `NoPostWhileGateActive` | No worker is admitted past `transport.go:260` while a server 429 `Retry-After` gate is active. | Thundering-herd retries against a rate-limited ingest gateway. |
| `RecheckAfterMidPreflight429` | No worker is admitted past `transport.go:260` without a fresh `BeforeAttempt` after any 429 (including over-budget 429s) that landed while it was mid-preflight or waiting on its pace slot, even if a short `Retry-After` expired before the worker woke up. | The post-429 recheck guard misses a 429 that occurred after `BeforeAttempt` ran. |
| `NoPostAfterPolicyChangeDuring429` | If a project's policy changes during an active 429 `Retry-After`, zero further POSTs are admitted past `transport.go:260` for that project. | A worker that skipped re-running `BeforeAttempt` after a 429 still admits a POST after policy changed during backoff. |
| `NoPacingBurst` | Slow preflight delays cannot collapse paced admissions into a simultaneous burst (`< Pace` apart). | Burst uploads trip the gateway per-user rate limit. |
| `NoBeforeAttemptEnteredWhileGated` | Top-of-loop gate sleep loops via `continue` (`transport.go:234`), so waking from an extended overlapping 429 gate never falls straight into `BeforeAttempt` while the gate is still active. | Redundant `BeforeAttempt` and `t.credential` work during an active 429 backoff. |
| `AllWorkersTerminate` (liveness) + deadlock check | Under `LiveSpec`, every worker eventually completes or exits cleanly on policy change, cancel, or throttle budget exhaustion. | Hung `terma history upload` process. |
| `AllUploadsComplete` (liveness) | Without policy change or cancel and with 429s within budget, every eligible upload eventually succeeds. | Lost sessions or livelock under transient 429s. |

### `HistoryDiscoveryScan.tla`

| Property | Plain meaning | Harm if broken |
|---|---|---|
| `BoundedScanWindow` | At most `Window` (16 in Go) scanned, skipped, or in-flight canceled-read results sit buffered ahead of the ordered merge. | Unbounded heap growth while discovery outruns the merge loop (PR #257 review P2). |
| `BoundedTotalWork` | Buffered scanned/skipped/canceled-read results plus in-flight worker scans and pending `jobs` handoff never exceed `Window`. | Workers scan past the bounded memory window. |
| `SkippedDropsCompanions` | Pre-scan skips (`discover_scan.go:124-135`), feeder cancel backfill (line 91), and worker fast-fail cancels (line 102) never retain companion lists. Reads canceled inside `src.ReadHistory` after line 136 keep companions and stay bounded by `BoundedScanWindow`. | Large companion slices retained in memory for active/outside/unreadable families. |
| `WriteOncePerResult` | Every buffered-1 `s.results[i]` channel is written at most once. | Worker or feeder goroutine blocks forever on a second channel send. |
| `OrderedMergeComplete` | Under normal completion, every file is scanned and consumed in index order. | Dropped or reordered discovery results. |
| `NoGoroutineLeaks` | When `stop()` returns, the feeder and every worker goroutine have exited. | Leaked goroutines after early return or cancellation. |
| `EventuallyTerminates` (liveness) + deadlock check | Under normal completion, early `stop()`, and `ctx` cancel (both stopping immediately and draining every remaining `get(i)`), discovery always finishes cleanly with zero deadlock. | Hung `stop()` or `get(i)` on Ctrl-C or error. |

## Code map

### `HistoryUploadTransport.tla`

| Model action / state | Go code (`e986edf8`) |
|---|---|
| `EnterTop` / `GateSleepWake` | `internal/history/transport.go:225-235`, `internal/history/pacer.go:67-71` (`p.gate.snapshot()`, sleep while `wait > 0`, then `continue` to re-check before `BeforeAttempt`) |
| `RunBeforeAttempt` | `internal/history/transport.go:236-240`, `internal/history/session_upload.go:74-105`, `internal/history/recheck.go:146-208` |
| `CredentialDone` | `internal/history/transport.go:242-248` (`t.credential`) |
| `ReserveSlot` | `internal/history/transport.go:249-253`, `internal/history/pacer.go:23-39` (`RoutePacer.reserve` returns `slot` with `gated` and `epoch`) |
| `ReleaseGatedSlot` | `internal/history/transport.go:250-253`, `internal/history/pacer.go:48-54` (`RoutePacer.release` fast-path tail refund when `reserved.gated \|\| reserved.epoch != gateEpoch`) |
| `PaceSleepWake` | `internal/history/transport.go:254-259` (`t.sleep` on pace wait) |
| `AdmitOrRetryPost` | `internal/history/transport.go:260-275` (`p.gate.snapshot()` checks `until.After(t.now()) \|\| epoch != gateEpoch` before `t.postOnce` / `client.Do` at line 418) |
| `PostResp200` | `internal/history/transport.go:292-296` (`actionInspectSuccess`) |
| `PostResp429` | `internal/history/transport.go:308-319`, `internal/history/retry_wait.go:104-116`, `internal/history/pacer.go:73-86` (`throttle.next`, `p.gate.hold` increments `epoch` and extends `until`; budget exhaustion calls `p.gate.bump()` before returning `TransientError` -> `stopping_budget`) |
| `ThrottleSleepWake` | `internal/history/transport.go:317-320`, `internal/history/pacer.go:88-94` (`Keepalive.sleep`, `p.gate.passed` clears `until` while preserving `epoch`) |
| `PropagateRouteStop` | `internal/history/session_upload.go:188-194,224`, `internal/history/session_queue.go:310-329` (`record` sets `stop` and calls `cancelCause(errWorkerStopped)` on policy change or throttle budget exhaustion) |
| `CancelActiveWorker` | `internal/history/transport.go:226,231,255,278,317` (`ctx.Done()` exits; releases slot on pace sleep cancel) |

### `HistoryDiscoveryScan.tla`

| Model action / state | Go code (`e986edf8`) |
|---|---|
| `FeederAcquireSlot` | `internal/history/discover_scan.go:86-95` (`s.slots <- struct{}{}` then `jobs <- i`) |
| `FeederTakeCancel` / `FeederBackfillStep` | `internal/history/discover_scan.go:89-93` (`<-workCtx.Done()` fills remaining `s.results[i]` with `workCtx.Err()`) |
| `FeederFinish` | `internal/history/discover_scan.go:85-96` (`defer close(jobs)`) |
| `WorkerTakeJob` | `internal/history/discover_scan.go:100-105` (`for i := range jobs`, `workCtx.Err()` fast-fail with `continue`) |
| `WorkerFinishScan` | `internal/history/discover_scan.go:105,112-151` (`scanHistoryFile`, skipping before assigning `res.companions`; in-flight cancel after line 136 emits `canceled_read` with companions retained) |
| `WorkerExit` | `internal/history/discover_scan.go:100-107` (exit when `jobs` closes) |
| `ConsumerGetResult` / `ConsumerReleaseSlot` | `internal/history/discover_scan.go:40-50` (`fileScans.get`: `<-s.results[i]`, then non-blocking `<-s.slots`), `internal/history/uploader.go:333-359` |
| `ConsumerStartEarlyStop` / `ConsumerFinishStop` | `internal/history/discover_scan.go:52-57` (`fileScans.stop`: `cancel()` then `wg.Wait()`), `internal/history/uploader.go:332,334-336,349-351` |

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
| `discovery-safety` | `pass` | 3 workers, `Window = 6` (`2 * |Workers|`), 8 files with skipped families, early `stop()`, and cancel: bounded window (including `canceled_read`), 0 companions on pre-scan skips and fast-fail cancels, write-once, no leaks, no deadlock. |
| `discovery-cancel-drain` | `pass` (`EventuallyTerminates`) | `LiveSpec` (2 workers): draining every remaining `get(i)` after `ctx` cancel terminates cleanly without deadlock. |
| `discovery-liveness` | `pass` (`EventuallyTerminates`) | `LiveSpec` (2 workers): normal completion, early `stop()`, and cancel all terminate with zero goroutine leaks. |

Vacuity breaks in `breaks.tsv` verify each active guard fails when removed from its passing base config: `noGateEpoch`, `noOverBudgetEpochBump`, `noGateWaitLoop`, `noPostGateCheck`, `noGateHold`, `passedClearsAll`, `unboundedWindow` (pre-#257 `53eecd0d`), `keepSkippedCompanions` (pre-#257 `53eecd0d`), `releaseSlotBeforeRecv`, `workerReturnsOnCancel`, and `noCancelBackfill`.

## Run it

From the repo root:

```sh
tests/formal/run.sh history-upload              # all configs and vacuity breaks
tests/formal/run.sh history-upload configs      # expect.tsv only
tests/formal/run.sh history-upload breaks       # breaks.tsv only
tests/formal/run.sh history-upload one transport-bug-no-gate-epoch-pace
```

## Bounds and assumptions

- **Upload transport:** 4 workers in `transport-safety-4w` and `transport-bug-no-gate-epoch-pace`, 3 workers in `transport-safety-3w-overlapping-429`, `transport-liveness-termination`, and `transport-liveness-complete` (without symmetry for `LiveSpec`); 1 chunk per worker, uniform `Pace = 1` tick, `RetryAfter` 2–3 ticks, 1–2 server 429s, `ThrottleBudget` 1–2, at most 2 slow-preflight ticks. Time uses urgent-step discrete ticks: `Tick` advances time while workers sleep or sit in slow preflight I/O (`credential`), but does not insert arbitrary OS preemption pauses between a zero-I/O post-sleep check and admission (so `NoPacingBurst` checks pacer slot spacing rather than OS scheduling jitter).
- **Admission-time boundary (`transport.go:260 -> 418`):** `p.gate.mu` is released at `transport.go:260` before `t.postOnce` calls `client.Do` at line 418. The model checks safety invariants at that admission decision; a peer 429 hold arriving between line 259 and line 418 overlaps the already-admitted request on the wire and is not preventable without holding the gate mutex across HTTP I/O.
- **Transport left out:** HTTP 401 refresh (`actionRefreshAuth`), 404 legacy path fallback (`actionFallbackLegacy`), 5xx network retries (`actionRetryNetwork`), gzip compression, `Keepalive` 30 s tick emission, `pacer.go:24` reading `p.t.now()` before `p.mu.Lock()`, `holdings.go`'s separate `pauseGate.wait` loop, and parent-before-child ordering in `sessionQueue.pool`.
- **Parallel discovery:** scales `discoverWorkers = 8, discoverWindow = 16` down to 3 workers / `Window = 6` (`discovery-safety`, 8 files) and 2 workers / `Window = 4` (`discovery-cancel-drain`, `discovery-liveness`, 6 files), preserving the exact `discoverWindow = 2 * discoverWorkers` geometry and `NumFiles > Window` backpressure.
- **Discovery left out:** the serial `< discoverWorkers` fast path (`discover_scan.go:70-75`), non-cancel `src.ReadHistory` errors (modeled identically to `canceled_read` in terms of retaining `res.companions` inside the bounded window), and multiple sources' `defer scanned.stop()` lifetime inside `discoverAndPlan` (`uploader.go:332`).

## Real bug or modeling error?

1. Read the counterexample trace (via `statechart` with `transport-view.mjs` or `discovery-view.mjs`, or `tests/formal/run.sh --local history-upload one <config>` in a Boat sandbox) and match each action against the code map above.
2. If a step cannot occur in the Go code, fix the `.tla` model rather than weakening an invariant.
3. If every step matches the Go code, replay it with a focused `go test` in `internal/history/` before treating it as confirmed, keep the failing config with a sibling must-pass twin, and report it.
4. A `MISMATCH` where a break or bug config passes means the model lost reach to check that guard.

## Keeping it in step

When covered Go code changes, update the matching actions and code map, add a vacuity break for any new guard, rerun `tests/formal/run.sh history-upload`, and advance the sync commit above only once every config and break reports `OK`. The `maintain-formal-verification-skill` skill describes the routine.
