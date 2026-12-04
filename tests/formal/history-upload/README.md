# Verify historical session upload transport and parallel discovery (TLA+)

Two TLA+ models covering the concurrent historical upload pipeline introduced in PR #254 and PR #257 (`internal/history/`):

1. `HistoryUploadTransport.tla` — 4 concurrent upload workers sharing one `RoutePacer` and `pauseGate`, running `BeforeAttempt` (policy/routing recheck) and credential lookup before reserving byte-pacing slots, coordinating HTTP 429 `Retry-After` waits, and propagating project route stops (policy change or throttle wait budget exhaustion) via `sessionQueue.pool`.
2. `HistoryDiscoveryScan.tla` — the bounded parallel discovery worker pool feeding the ordered merge window (`discoverWindow = 2 * discoverWorkers`, 16 slots in Go), dropping companion lists on pre-scan skips and fast-fail cancels, counting in-flight canceled reads against the window, and draining on normal completion, early `stop()`, and external `ctx` cancellation.

Why TLA+ / TLC: both areas are multi-goroutine state machines whose failure modes depend on exact interleavings of mutexes, timers, channel handoffs, policy changes, and cancellations that unit tests only sample on chosen schedules.

Sync commit: `f04dfb4b868270d64a31bb693fd87d1a00f7b35b` (PR #257, 2026-12-04).

## Properties checked

### `HistoryUploadTransport.tla`

Safety invariants are checked at **post admission** (`transport.go:257`, the final `p.gate.get().After(t.now())` read before `t.postOnce` / `client.Do` at line 415). Go releases `p.gate.mu` at line 257 before starting the HTTP request, so a peer's 429 hold arriving after admission overlaps the already-admitted request on the wire, just like an already in-flight POST.

| Property | Plain meaning | Harm if broken |
|---|---|---|
| `NoPostWhileGateActive` | No worker is admitted past `transport.go:257` while a server 429 `Retry-After` gate is active. | Thundering-herd retries against a rate-limited ingest gateway. |
| `RecheckAfterMidPreflight429` | No worker is admitted past `transport.go:257` without a fresh `BeforeAttempt` after any 429 that landed while it was mid-preflight or waiting on its pace slot (even with multiple workers mid-preflight at once). | The post-429 recheck guard misses a 429 that occurred after `BeforeAttempt` ran. |
| `NoPostAfterPolicyChangeDuring429` | If a project's policy changes during an active 429 `Retry-After`, zero further POSTs are admitted past `transport.go:257` for that project. | A worker that skipped re-running `BeforeAttempt` after a 429 still admits a POST after policy changed during backoff. |
| `NoPacingBurst` | Slow preflight delays cannot collapse paced admissions into a simultaneous burst (`< Pace` apart). | Burst uploads trip the gateway per-user rate limit. |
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

| Model action / state | Go code (`f04dfb4b`) |
|---|---|
| `EnterTop` / `GateSleepWake` | `internal/history/transport.go:224-232` (`RoutePacer.Send` top-of-loop `ctx.Err()` and `p.gate.get().Sub(t.now())` sleep) |
| `RunBeforeAttempt` | `internal/history/transport.go:233-237`, `internal/history/session_upload.go:74-105`, `internal/history/recheck.go:146-208` |
| `CredentialDone` | `internal/history/transport.go:239-245` (`t.credential`) |
| `ReserveSlot` | `internal/history/transport.go:246-250`, `internal/history/pacer.go:23-39` (`RoutePacer.reserve`) |
| `ReleaseGatedSlot` | `internal/history/transport.go:247-250`, `internal/history/pacer.go:47-53` (`RoutePacer.release` tail-only refund) |
| `PaceSleepWake` | `internal/history/transport.go:251-256` (`t.sleep` on pace wait) |
| `AdmitOrRetryPost` | `internal/history/transport.go:257-272` (`p.gate.get().After(t.now())` admission decision before `t.postOnce` / `client.Do` at line 415) |
| `PostResp200` | `internal/history/transport.go:288-292` (`actionInspectSuccess`) |
| `PostResp429` | `internal/history/transport.go:303-312`, `internal/history/retry_wait.go:104-116`, `internal/history/pacer.go:66-72` (`throttle.next`, `p.gate.hold`; budget exhaustion returns `TransientError` -> `stopping_budget`) |
| `ThrottleSleepWake` | `internal/history/transport.go:310-313`, `internal/history/pacer.go:74-80` (`Keepalive.sleep`, `p.gate.passed`) |
| `PropagateRouteStop` | `internal/history/session_upload.go:178-184,215`, `internal/history/session_queue.go:275-294` (`record` sets `stop` and calls `cancelCause(errWorkerStopped)` on policy change or throttle budget exhaustion) |
| `CancelActiveWorker` | `internal/history/transport.go:225,229,252,275,310` (`ctx.Done()` exits; releases slot on pace sleep cancel) |

### `HistoryDiscoveryScan.tla`

| Model action / state | Go code (`f04dfb4b`) |
|---|---|
| `FeederAcquireSlot` | `internal/history/discover_scan.go:86-95` (`s.slots <- struct{}{}` then `jobs <- i`) |
| `FeederTakeCancel` / `FeederBackfillStep` | `internal/history/discover_scan.go:89-93` (`<-workCtx.Done()` fills remaining `s.results[i]` with `workCtx.Err()`) |
| `FeederFinish` | `internal/history/discover_scan.go:85-96` (`defer close(jobs)`) |
| `WorkerTakeJob` | `internal/history/discover_scan.go:100-105` (`for i := range jobs`, `workCtx.Err()` fast-fail with `continue`) |
| `WorkerFinishScan` | `internal/history/discover_scan.go:105,112-151` (`scanHistoryFile`, skipping before assigning `res.companions`; in-flight cancel after line 136 emits `canceled_read` with companions retained) |
| `WorkerExit` | `internal/history/discover_scan.go:100-107` (exit when `jobs` closes) |
| `ConsumerGetResult` / `ConsumerReleaseSlot` | `internal/history/discover_scan.go:40-50` (`fileScans.get`: `<-s.results[i]`, then non-blocking `<-s.slots`), `internal/history/uploader.go:333-359` |
| `ConsumerStartEarlyStop` / `ConsumerFinishStop` | `internal/history/discover_scan.go:52-57` (`fileScans.stop`: `cancel()` then `wg.Wait()`), `internal/history/uploader.go:332,334-336,349-351` |

## Known findings on `f04dfb4b` (kept failing on purpose)

### F1: Post-429 recheck boundary when preflight or pace sleep outlasts `Retry-After`

`pauseGate` (`internal/history/pacer.go:55-80`) stores only a deadline `until time.Time` with no monotonic epoch counter. Once `t.now() >= until` or `pauseGate.passed(resumeAt)` clears `until` to zero, the gate retains no record that a 429 occurred since a worker ran `BeforeAttempt`.

**What this breaks and what it does not:**

- It breaks the unconditional post-429 recheck guarantee (`RecheckAfterMidPreflight429` and `NoPostAfterPolicyChangeDuring429`) whenever a 429 `Retry-After` is shorter than a peer's remaining credential lookup or queued pace wait.
- It does **not** widen the exposure beyond the ordinary check-then-act delay that already exists when **no 429 occurs**: if project policy changes while a worker is inside `t.credential` or sleeping on its pace slot (at most ~1.31 s for worker 4 with 3.5 MiB chunks at 8 MiB/s) with no 429, that worker already posts with its earlier `BeforeAttempt` result. Long 429 backoffs (the main case PR #257's guard protects, where minutes pass during backoff) still trigger a recheck on `f04dfb4b` (`transport-safety-3w-long-gate`).
- A sibling must-pass twin (`GateEpochFix = TRUE` in `transport-twin-epoch-4w` and `transport-liveness-complete`) models a monotonic `epoch` on `pauseGate` plus a `for` loop at `transport.go:228`. That closes strictly the post-429 recheck invariant (and the overlapping-429 `if`-vs-`for` gap at `transport.go:228`); it would not eliminate ordinary check-then-act delay when no 429 happens.

Two concrete counterexample paths on `f04dfb4b`:

- **F1a — slow preflight/credential spans a 429 (`transport-finding-slow-preflight-429`, fails `RecheckAfterMidPreflight429`):**
  1. Worker 2 passes `BeforeAttempt` (policy `v1`) and blocks inside `t.credential` (e.g., slow token refresh).
  2. Worker 1 hits HTTP 429 (`Retry-After`), calls `p.gate.hold(resumeAt)`, and sleeps.
  3. The 429 window expires (`now >= resumeAt` and/or `p.gate.passed` clears `until`).
  4. Worker 2 finishes `t.credential`, calls `p.reserve` (`until.After(now)` is `false`, so `reserved.gated == false`), sees `p.gate.get().After(t.now()) == false`, and admits `postOnce` without re-running `BeforeAttempt`.
- **F1b — queued pace sleep spans a short 429 (`transport-finding-pace-spans-429`, fails `RecheckAfterMidPreflight429`; `transport-finding-policy-during-429`, fails `NoPostAfterPolicyChangeDuring429`):**
  1. With `UploadWorkers = 4` and production `MaxRequestBytes` (3.5 MiB) at `TargetBytesPerSec` (8 MiB/s), workers 1–4 reserve pace slots at `0 ms`, `437.5 ms`, `875 ms`, and `1312.5 ms`.
  2. Worker 1 receives HTTP 429 with `Retry-After: 1` (`1000 ms`) while workers 2–4 sleep on their pace slots.
  3. Project policy changes to `v2` during that 1 s `Retry-After` window.
  4. Workers 2 and 3 wake before `1000 ms`, see `p.gate.get().After(t.now()) == true`, release, and re-check `BeforeAttempt`.
  5. Worker 4 wakes at `1312.5 ms` after the 1 s gate has expired (`p.gate.get().After(t.now()) == false`). If it reaches `postOnce` before another worker's `BeforeAttempt`/`ReloadState` propagates `workCtx` cancellation in `sessionQueue.pool`, it admits a POST with stale policy `v1` without re-running `BeforeAttempt`.

**Manual Go replay recipe (verified via throwaway `go test` on `f04dfb4b`, not committed to keep Go code untouched):**

```go
// F1a: run p.Send with a SignIn.Token that blocks 350ms; once inside Token,
// call p.gate.hold(now+150ms), flip policyChanged=true, sleep 160ms, call
// p.gate.passed(resumeAt). Observe BeforeAttempt called once and 1 POST sent.
//
// F1b: run 4 goroutines calling p.Send with MaxRequestBytes (3.5 MiB) at
// TargetBytesPerSec (8 MiB/s) and Rand=0; server returns HTTP 429 Retry-After: 1
// on request 1, then flip policyChanged=true at +100ms. Workers 0..2 check twice
// and stop; worker 3 wakes at ~1312ms, checks once, and POSTs HTTP 200.
// The same sequence reproduces through Upload() with 8 sessions, 4 workers,
// 50ms first-POST RTT, pace=380ms, and a 150ms ReloadState delay (sent=1, skipped=7).
```

## Expected verdicts

`expect.tsv` lists every config and its expected verdict; `breaks.tsv` lists the per-rule vacuity checks.

| Config | Expect | Purpose |
|---|---|---|
| `transport-safety-4w-gate-ok` | `pass` | 4 workers on `f04dfb4b`: `NoPostWhileGateActive`, `NoPacingBurst`, and deadlock-freedom hold under slow preflight, 429s, policy change, and cancel. |
| `transport-safety-3w-long-gate` | `pass` | 3 workers on `f04dfb4b` with `RetryAfter = 3` (> max pace wait 2), `Max429 = 2 > ThrottleBudget = 1` (exercising overlapping 429s and budget exhaustion cancelling peers), and fast preflight: all 4 safety invariants pass. |
| `transport-finding-pace-spans-429` | `fail:RecheckAfterMidPreflight429` | Finding F1b on `f04dfb4b`: 4-worker pace sleep outlasts a short 429 gate and admits POST without re-running `BeforeAttempt`. |
| `transport-finding-policy-during-429` | `fail:NoPostAfterPolicyChangeDuring429` | Finding F1b on `f04dfb4b`: policy change during a short 429 still allows a pace-sleeping peer to admit POST before cancellation lands. |
| `transport-finding-slow-preflight-429` | `fail:RecheckAfterMidPreflight429` | Finding F1a on `f04dfb4b`: slow `credential`/preflight spans an entire 429 gate (`RetryAfter = 2 > max pace 1`) and admits POST without re-running `BeforeAttempt`. |
| `transport-twin-epoch-4w` | `pass` | Must-pass safety twin (`GateEpochFix = TRUE`, 4 workers): all 4 safety invariants and deadlock-freedom pass under slow preflight, 429s, policy changes, and cancel. |
| `transport-liveness-today` | `pass` (`AllWorkersTerminate`) | `LiveSpec` on `f04dfb4b` (3 workers, no symmetry): no deadlock or livelock under 429, slow preflight, policy change, and cancel. |
| `transport-liveness-complete-today` | `pass` (`AllUploadsComplete`) | `LiveSpec` on `f04dfb4b` (3 workers, no policy change or cancel): every eligible upload eventually succeeds under transient 429s and slow preflight. |
| `transport-liveness-complete` | `pass` (`AllUploadsComplete`) | `LiveSpec` on twin (`GateEpochFix = TRUE`, 3 workers, `Max429 = 2 <= ThrottleBudget = 2`): exercises overlapping 429s in the top-of-loop gate re-wait and proves all safety invariants plus `AllUploadsComplete`. |
| `transport-bug-reserve-before-preflight` | `fail:NoPacingBurst` | Historical bug regression (PR #257 pre-fix `53eecd0d`): reserving slot before preflight collapses paced admissions into a simultaneous burst. |
| `transport-bug-first-worker-only-recheck` | `fail:RecheckAfterMidPreflight429` | Historical bug regression (PR #257 intermediate `30f52b80`): `gated := until > start` lets only the first mid-preflight worker re-check after a 429. |
| `discovery-safety` | `pass` | 3 workers, `Window = 6` (`2 * |Workers|`), 8 files with skipped families, early `stop()`, and cancel: bounded window (including `canceled_read`), 0 companions on pre-scan skips and fast-fail cancels, write-once, no leaks, no deadlock. |
| `discovery-cancel-drain` | `pass` (`EventuallyTerminates`) | `LiveSpec` (2 workers): draining every remaining `get(i)` after `ctx` cancel terminates cleanly without deadlock. |
| `discovery-liveness` | `pass` (`EventuallyTerminates`) | `LiveSpec` (2 workers): normal completion, early `stop()`, and cancel all terminate with zero goroutine leaks. |

Vacuity breaks in `breaks.tsv` verify each remaining guard can fail on its own mirrored break: `noReservedGated` (intermediate `e1613fde`), `noPostGateCheck`, `noGateHold`, `passedClearsAll`, `unboundedWindow` (pre-#257 `53eecd0d`), `keepSkippedCompanions` (pre-#257 `53eecd0d`), `releaseSlotBeforeRecv`, `workerReturnsOnCancel`, and `noCancelBackfill`.

## Run it

From the repo root:

```sh
tests/formal/run.sh history-upload              # all configs and vacuity breaks
tests/formal/run.sh history-upload configs      # expect.tsv only
tests/formal/run.sh history-upload breaks       # breaks.tsv only
tests/formal/run.sh history-upload one transport-finding-policy-during-429
```

## Bounds and assumptions

- **Upload transport:** 4 workers in safety configs (`transport-safety-4w-gate-ok`, `transport-twin-epoch-4w`, `transport-finding-pace-spans-429`, `transport-finding-policy-during-429`) and 3 workers in `LiveSpec` configs without symmetry (`transport-liveness-today`, `transport-liveness-complete-today`, `transport-liveness-complete`); 1 chunk per worker, uniform `Pace = 1` tick, `RetryAfter` 2–3 ticks, 1–2 server 429s, `ThrottleBudget` 1–2, at most 2 slow-preflight ticks. Time uses urgent-step discrete ticks: `Tick` advances time while workers sleep or sit in slow preflight I/O (`credential`), but does not insert arbitrary OS preemption pauses between a zero-I/O post-sleep check and admission (so `NoPacingBurst` checks pacer slot spacing rather than OS scheduling jitter).
- **Admission-time boundary (`transport.go:257 -> 415`):** `p.gate.mu` is released at `transport.go:257` before `t.postOnce` calls `client.Do` at line 415. The model checks safety invariants at that admission decision; a peer 429 hold arriving between line 257 and line 415 overlaps the already-admitted request on the wire and is not preventable without holding the gate mutex across HTTP I/O.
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
