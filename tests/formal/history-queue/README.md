# Verify historical session queue and holdings checks (TLA+)

Two TLA+ models covering the concurrency gaps left out of `tests/formal/history-upload/README.md` (`internal/history/`):

1. `HistorySessionQueue.tla` models `sessionQueue.pool`, `finished[p]` parent-before-child ordering (including chains deeper than the worker count and cyclic parent metadata), `settled[]` and `remaining` accounting on early route stops and `maxConsecutiveRejections`, `routeLedger` batched `Done` saves (`doneSaveBatch = 16`) with immediate `markInProgress` writes, `RouteState` disjointness across abrupt crashes and restarts, and per-session strike counting across consecutive runs (`SessionRecord.Attempts`, `routeBucket.struck`, `maxInProgressFailures`), so one session whose sends always return 5xx cannot block its project forever (QA #74 P1-1).
2. `HistoryHoldings.tla` models `APIHoldingsChecker.Check`, `forEachFilter`, `checkFilter`, and `getPage` sharing one `pauseGate` (`wait`/`hold`/`passed` without epoch) across multi-page filter chunks, overlapping HTTP 429/503 `Retry-After` holds, throttle budget exhaustion, `context.WithCancelCause` first-error preservation, and `HeldSet` integrity.

Why TLA+ / TLC: both areas coordinate concurrent workers through channels, mutexes, timers, and `context.WithCancelCause`. Their bugs only appear on specific interleavings of parent waits, early stops, abrupt crashes, and overlapping 429 holds.

Sync commit: `bebf2e5e2c040678989da465e508d54acf7c62d2`.

## Properties checked

### `HistorySessionQueue.tla`

| Property | Plain meaning | Harm if broken |
|---|---|---|
| `ParentBeforeChild` | No child session starts `uploadOneSession` before its parent finishes and closes `finished[p]` when the parent is in the queue. | Child session reads `l.parentPresent` as false and drops its parent link even though the parent is uploading in the same batch. |
| `AccurateSettledCount` | On normal exit or early route stop (policy change, throttle budget, `RouteError`, `OrgAccessLost`, or `maxConsecutiveRejections`), every session is counted once across sent, skipped, failed, and `remaining`. | `Summary` and `ProjectIssue.Skipped` double-count a session or silently drop unfinished sessions. |
| `RouteStateDisjoint` | A session is never in more than one of `Done`, `InProgress`, and `Failed` in memory or on disk. | Restart misclassifies a retried or completed session when `preloadStates` and `prepareRouteWork` inspect the maps. |
| `CrashResumeSafe` | Every session that sends data was already saved via `markInProgress`; a crash before `doneSaveBatch` flushes leaves every in-memory `Done` session either `Done` or `InProgress` (resumable via `preloadStates`) on disk; clean exit flushes all buffered `Done` entries. | A SIGKILL before batch flush loses track of a partially or fully sent session, routing it through holdings instead of resuming it. |
| `NoWorkerLeaks` | When `pool` returns to `dispatch`, every worker goroutine has exited. | Leaked upload workers keep writing to shared ledger state after `dispatch` returns. |
| `AttemptsBounded` | A strike count lives only on an `InProgress` record, in memory and on disk, and stays below `maxInProgressFailures`: the strike that reaches the limit moves the session to `Failed`. | A stale count on a `Done` or `Failed` record, or a session parked in `InProgress` at the limit, sends it straight back to `Failed` or keeps it wedged. |
| `NoFalseStrike` | Only an all-5xx/408 send failure on an unchanged transcript (`TransientError.strike`) adds a strike or moves a session to `Failed`. Neutral stops, peer-worker stops, cancels and skips never change the count; `--retry-failed` resumes at `maxInProgressFailures - 1`. | Offline laptops, captive portals, rate limits or a Ctrl-C quarantine healthy sessions. |
| `PoisonQuarantined` | The strike that reaches the limit, and a confirmed reader or encode error after the first chunk, both move the session to `Failed` in memory and on disk. | The poison session stays `InProgress`, is resumed first on every run, and stops its project again. |
| `StrikesSinceDoneAtMostOne` | Within one run, at most one strike or quarantine happens between successful uploads (`routeBucket.struck`, cleared by `done`), across all workers and across `w.resume` and `w.upload`. | A short outage with 4 concurrent workers quarantines several healthy sessions at once. |
| `HealthySessionsUnblock` (liveness, across runs) | Under `LiveSpec` over 3 consecutive runs, a session whose every send returns qualifying 5xx is set aside and every other session in the project uploads. | QA #74 P1-1: every later run resumes the poison session first, stops the project, and never reaches the healthy sessions. |
| `QueueTerminates` (liveness) + deadlock check | Under `LiveSpec`, parent-child chains of depth >= workers and cyclic parent metadata never deadlock `finished[p]`, and every worker exits cleanly on normal run, route stop, fatal error, or external cancel. | Hung `terma history upload` process waiting on `<-finished[p]`. |

### `HistoryHoldings.tla`

Safety is checked at `getPage` request admission (`holdings.go:207 -> 211`, right after `gate.wait` returns `nil`). Go releases `gate.mu` inside `gate.get()` before `client.Get` runs, so a peer's 429 hold arriving after admission overlaps the already-admitted GET on the wire.

| Property | Plain meaning | Harm if broken |
|---|---|---|
| `NoHoldingsRequestWhileGated` | No worker exits `gate.wait` (`holdings.go:207`) to call `client.Get` while an active held 429/503 `Retry-After` gate is in effect, even under overlapping short and long 429 holds. | Concurrent holdings workers hammer a rate-limited API endpoint during `Retry-After`. |
| `HeldSetIntegrity` | On `nil` error, every filter chunk and every page finished and wrote to `held`; on any error or cancel, `Check` discards partial results and returns an empty `HeldSet`. | Partial holdings results cause already-uploaded sessions to be re-uploaded or valid errors to be hidden. |
| `ErrorCausePreserved` | Without an external cancel, a chunk error or throttle budget error is returned by `context.Cause(workCtx)` instead of `nil` or `context.Canceled`. | `filterHeldCandidates` misreads a real API failure as a user interruption or success. |
| `NoWorkerLeaks` | When `forEachFilter` returns to `Check`, every worker goroutine has exited (`wg.Wait()`). | Workers keep mutating `held` after `Check` returns. |
| `HoldingsCancelDrainsCleanly` (liveness) + deadlock check | Under `LiveSpec`, `forEachFilter` terminates cleanly on completion, first error (`cancel(err)`), budget exhaustion, or external `ctx` cancel with zero deadlocks or livelocks. | Hung `terma history upload` during planning. |

## Code map

### `HistorySessionQueue.tla`

| Model action / state | Go code (sync commit, all in `internal/history/`) |
|---|---|
| `WorkerTakeJob` | `session_queue.go:294-302,332-338`, `parents.go:83-106` (pre-filled FIFO closed `jobs` channel, `orderParentsFirst` ensures `p < i` on acyclic forests, `session_queue.go:333` guards the wait with `ok && p < i`; `PendingJobs` skips sessions a later run starts with as `Done` or `Failed`) |
| `WorkerExit` | `session_queue.go:332,349` (`for i := range jobs` exits on closed channel) |
| `WorkerWaitParent` | `session_queue.go:333-338` (`select { case <-finished[p]: case <-workCtx.Done(): }`) |
| `WorkerStartUpload` | `session_queue.go:339-340`, `session_upload.go:24-38` (`if workCtx.Err() == nil` enters `uploadOneSession`) |
| `WorkerDropCanceled` | `session_queue.go:339,342-347` (`else { dropped = true }` and `close(finished[i])`) |
| `WorkerCancelPreSend` | `session_upload.go:38-40,43-45,185-187,214-216` |
| `WorkerPreSendSkip` | `session_upload.go:46-54,65-68,226-232,240-248`, `session_queue.go:60-65,153-166` (`l.skip` and `l.emptied`, which also drops the strike count) |
| `WorkerPreSendStop` | `session_upload.go:60-62,188-194` (`recheckRouteProject` / `beforeAttempt` policy stop returning unsettled `routeStop`) |
| `WorkerPreSendFatal` | `session_upload.go:57-59,117-120,178-180,195-203` (`AccountChangedError`, `SignInLostError`, `SignInRetiredError`, `stateSaveErr`) |
| `WorkerMarkInProgress` | `session_upload.go:112-123`, `session_queue.go:79-84`, `state.go:171-197` (`st.MarkInProgress` deletes `Failed`, keeps a resumed record's `Attempts` and cutoff, starts a `--retry-failed` session at `maxInProgressFailures - 1`, and saves before `pacer.Send`) |
| `WorkerCancelUpload` | `session_upload.go:185-187,214-216` (`context.Canceled` from a callback, or any error once `ctx` is done) |
| `WorkerDone` | `session_upload.go:251-254`, `session_queue.go:168-187`, `state.go:199-213` (`st.MarkDone` deletes `InProgress`/`Failed`, increments `l.unsaved`, saves at `doneSaveBatch`, resets `l.b.rejected` and `l.b.struck`) |
| `WorkerPostSendSkip` | `session_upload.go:219-221,234-236,251-253,257-271` (`skipIfTranscriptChanged`: a session that changed or vanished after the first chunk stays `InProgress` without a strike) |
| `WorkerPermFail` | `session_upload.go:211-213,234-237`, `session_queue.go:104-122`, `state.go:256-271` (`isLocal = FALSE`: server `PermanentError`, counts toward `maxConsecutiveRejections`; `isLocal = TRUE`: confirmed reader or encode error after the first chunk, `PermanentError{Status: 0}`, never stops the route) |
| `WorkerPostSendStop` | `session_upload.go:193,204-210,224` (policy change, `OrgAccessLostError`, `RouteError`, or a non-striking `TransientError` or untyped send error returning unsettled `routeStop`) |
| `WorkerTransientFail` | `transport.go:208,277-326` (`TransientError.strike` only when every retry got 408/5xx other than 503/511), `session_upload.go:217-223`, `session_queue.go:124-151` (`recordSendFailure` under `l.mu`: `ctx.Err()`, `l.b.struck` guard, strike saved at once, strike `maxInProgressFailures` moves the session to `Failed`) |
| `WorkerPostSendFatal` | `session_upload.go:195-203` |
| `WorkerRecord` | `session_queue.go:310-329,341,347` (`record(i, s, err)` with `abandoned` filter and unconditional `close(finished[i])`) |
| `PoolFinish` | `session_queue.go:277-287,351-355` (`wg.Wait()`, `dropped` fallback to `ctx.Err()`, `remaining := q.extraRemaining + count(!settled)`, `q.l.stopRoute`) |
| `RunFlush` | `session_queue.go:51-58,248-254` (`q.l.flush()` saves any buffered `Done` entries) |
| `ExternalCancel` | Caller `ctx` cancellation (`session_queue_test.go`) |
| `ProcessCrash` | Abrupt SIGKILL before flush; recovery via `preloadStates` (`state.go:295-321`) and `prepareRouteWork` (`plan.go:46-74`) |
| `NextRun` | The next `terma history upload`: `plan.go:46-74` reloads `state.json` and skips `Done` and `Failed` sessions; the model runs the rest as one queue in index order, while Go runs resumed `InProgress` sessions (`w.resume`) before fresh ones (`w.upload`), so `queue-poison-unblocks` puts the poison session first to match; `uploader.go:115-121,299-304` gives each run a fresh `routeBucket` (`struck` and `rejected` reset) |

### `HistoryHoldings.tla`

| Model action / state | Go code (`c4832d89`) |
|---|---|
| `WorkerTakeFilter` | `internal/history/holdings.go:137-148,161-164` (pre-filled closed `jobs` channel, `if workCtx.Err() != nil { return }`, enter `checkFilter` page 1) |
| `WorkerExit` | `internal/history/holdings.go:145,154` (exit when `jobs` drains) |
| `GateCheck` | `internal/history/holdings.go:207-211`, `internal/history/pacer.go:62-71,96-103` (`gate.wait` checks `until := g.get()`, `d := time.Until(until)`, `d <= 0 \|\| !until.After(waited)`) |
| `GateSleepWake` | `internal/history/pacer.go:104-108` (`sleep(ctx, d)` finishes, sets `waited = until`, loops back to `g.get()`) |
| `GetPage200` | `internal/history/holdings.go:120-123,161-196` (page succeeds, `mu.Lock()` adds to `held`, advances `page` with fresh `throttleTracker` or finishes filter) |
| `GetPage429` | `internal/history/holdings.go:212-222`, `internal/history/pacer.go:73-80`, `internal/history/retry_wait.go:104-116` (`throttle.next`; if `!fits` returns `err`; else `gate.hold(resumeAt)` takes max `until` and sleeps) |
| `GetPageChunkErr` | `internal/history/holdings.go:172-195,213-215` (non-429 HTTP error or envelope/page mismatch) |
| `ThrottleSleepWake` | `internal/history/holdings.go:222-226`, `internal/history/pacer.go:88-94` (`Keepalive.sleep` finishes, `gate.passed(resumeAt)` clears `until` only on exact match, loops to `gate.wait`) |
| `WorkerPropagateErr` | `internal/history/holdings.go:149-152` (`cancel(err)` preserves first cause in `context.WithCancelCause` and returns) |
| `CancelActiveWorker` | `internal/history/holdings.go:207,211,222`, `internal/history/pacer.go:104-105` (in-flight `client.Get`, `gate.wait` sleep, or `Keepalive.sleep` aborts on `workCtx.Done()`) |
| `CallerFinish` | `internal/history/holdings.go:125-128,156-157` (`wg.Wait()`, returns `context.Cause(workCtx)`, discards `held` when `err != nil`) |
| `ExternalCancel` | Caller `ctx` cancellation |

## Verification findings

No invariant or liveness violations were found on the sync commit within either model's scope. All 8 core configs pass and all 32 per-rule vacuity breaks fail on their target checks.

Two code notes verified during modeling:

1. **Why `holdings.go` holds `NoHoldingsRequestWhileGated` without `pauseGate.epoch`.** Unlike `transport.go` (which runs slow `BeforeAttempt`, `t.credential`, and `RoutePacer` sleeps between its top-of-loop gate check and `postOnce`), `holdings.go:207-211` calls `gate.wait` directly before `client.Get`. `gate.wait` loops on `g.get()` until `time.Until(until) <= 0 || !until.After(waited)`, `gate.hold` keeps the maximum `until`, and `gate.passed(resumeAt)` clears `until` only on exact match (`g.until.Equal(until)`). Overlapping short and long 429 holds therefore hold all peer workers until the longest `Retry-After` expires.
2. **Boundary outside `holdings.go`.** `client.Get` (`internal/account/api/client.go:209-250`) can run an OAuth token refresh (`refreshIfNeeded`, line 213) or a 401 refresh retry (`refreshIfCurrent`, lines 223-236) after `gate.wait` returned. Those internal retries do not re-check `holdings.go`'s `pauseGate`. Likewise, an over-budget 429 (`!fits` at `holdings.go:217-218`) returns straight to `forEachFilter:150` (`cancel(err)`) without calling `gate.hold`, matching `transport.go:311-314`.

## Expected verdicts

`expect.tsv` lists every config and its expected verdict; `breaks.tsv` lists the per-rule vacuity checks.

| Config | Expect | Purpose |
|---|---|---|
| `queue-safety-chain` | `pass` | 4 workers (`UploadWorkers`) on a depth-4 parent-child chain (`1 -> 2 -> 3 -> 4`) with resumed `InProgress` and retried `Failed` sessions, `DoneSaveBatch = 2`, `MaxConsecReject = 2`, skips, route stops, fatal errors, cancel, and mid-run SIGKILL crash. |
| `queue-safety-parallel` | `pass` | 3 workers on two parallel parent-child pairs (`1 -> 2`, `3 -> 4`) with `DoneSaveBatch = 3`, concurrent sibling uploads, `PermanentError` / `Done` / `routeStop` races, cancel, and crash. |
| `queue-liveness` | `pass` (`QueueTerminates`) | `LiveSpec` (2 workers, no symmetry) on a depth-4 chain (`depth >= |Workers|`): proves deadlock-freedom and termination under normal run, skips, `maxConsecutiveRejections`, route stop, fatal error, and external cancel. |
| `queue-cycle-nodeadlock` | `pass` (`QueueTerminates`) | `LiveSpec` (2 workers, no symmetry) on cyclic parent metadata (`1 <-> 2` after `orderParentsFirst`): proves `session_queue.go:333`'s `p < i` guard prevents deadlock. |
| `queue-poison-peer-stop` | `pass` | 2 workers on one resume queue of 3 `InProgress` sessions (as `w.resume` runs before `w.upload` in Go), one of them one strike short of the limit, neutral route stops racing all-5xx strikes in one run; external cancel off so `strikeOnWorkerStopped` can only come from a peer worker's stop. |
| `queue-poison-unblocks` | `pass` (`HealthySessionsUnblock`) | `LiveSpec`, 1 worker, 2 sessions, 3 consecutive runs (`MaxSessionFailures = 3`): the poison session is set aside on its third failed run and the healthy session uploads (QA #74 P1-1). |
| `holdings-safety-3w` | `pass` | 3 workers across 4 filter chunks (2 pages each) sharing one `pauseGate`, with overlapping short (2-tick) and long (4-tick) 429/503 holds, over-budget 429 exhaustion (`Max429 = 2 > ThrottleBudget = 1`), chunk errors, and external cancel. |
| `holdings-liveness` | `pass` (`HoldingsCancelDrainsCleanly`) | `LiveSpec` (2 workers, no symmetry) across 3 filter chunks (2 pages each): proves termination, deadlock-freedom, `HeldSetIntegrity`, and `ErrorCausePreserved`. |

Vacuity breaks in `breaks.tsv` prove each guarded rule fails when its mechanism is removed:

- `HistorySessionQueue`: `noParentWait` and `misorderedQueue` (`ParentBeforeChild`), `permStopUnsettled`, `markStopSettled`, and `noDroppedCheck` (`AccurateSettledCount`), `noSaveOnInProgress` and `noFinalFlush` (`CrashResumeSafe`), `noDeleteFailedOnInProg` and `noDeleteInProgOnDone` (`RouteStateDisjoint`), `noWaitGroupWait` (`NoWorkerLeaks`), `noCloseFinished` and `waitEvenIfParentAfter` (`QueueTerminates`), `neverQuarantineOnStrike` (`HealthySessionsUnblock` across 3 runs, reproducing QA #74 P1-1, and `PoisonQuarantined`), `localErrStopsRoute` (`PoisonQuarantined`, which checks that the invariant covers confirmed local errors), `resetAttemptsOnResume`, `strikeOnRouteStop`, `quarantineOnRouteStop` and `strikeOnWorkerStopped` (`NoFalseStrike`), `strikeEveryRacer` and `noStruckGuard` (`StrikesSinceDoneAtMostOne`), and `noSaveOnStrike` (`CrashResumeSafe`).
- `HistoryHoldings`: `noGateHold`, `noGateWaitLoop`, and `passedClearsAll` (`NoHoldingsRequestWhileGated`), `noCancelOnErr` and `returnPartialHeldOnErr` (`HeldSetIntegrity`), `overwriteCause` (`ErrorCausePreserved`), `noWaitGroupWait` (`NoWorkerLeaks`), `noCloseJobs` and `noCancelInFlight` (`Deadlock`), and `ignoreWaitCancelErr` (`HoldingsCancelDrainsCleanly`).

## Run it

From the repo root:

```sh
tests/formal/run.sh history-queue              # all configs and vacuity breaks
tests/formal/run.sh history-queue configs      # expect.tsv only
tests/formal/run.sh history-queue breaks       # breaks.tsv only
tests/formal/run.sh history-queue one queue-safety-chain
```

## Bounds and assumptions

- **Strikes:** `MaxSessionFailures` is scaled from 3 to 2 in the single-run configs (with one resumed session starting one strike short) and kept at 3 in `queue-poison-unblocks`. `MaxRuns = 1` everywhere except `queue-poison-unblocks` (3 runs, 1 worker). TLA+ proves the per-run bound (`StrikesSinceDoneAtMostOne`) and cross-run unblocking (`HealthySessionsUnblock`); the cross-run spacing of quarantines during a long outage (at most one per 3 failed runs) and the transport's strike classification (which retry sequences set `TransientError.strike`) are proven by Go tests in `internal/history/poison_pill*_test.go`.
- **Session queue:** 4 workers in `queue-safety-chain` (matching `UploadWorkers = 4`), 3 workers in `queue-safety-parallel`, 2 workers in `queue-liveness` and `queue-cycle-nodeadlock` (without symmetry for `LiveSpec`); 3 to 4 sessions per queue, `DoneSaveBatch` scaled from 16 to 2 or 3, `MaxConsecReject` scaled from 5 to 2. `SaveState` is modeled as atomic (`config.WriteFileAtomic` at `state.go:168`).
- **Session queue left out:** the serial fast path (`Workers <= 1 || len(queue) < concurrentQueueMin` at `session_queue.go:259-270`), `StreamOffsets` immediate-save branch (`len(offsets) > 0` at `session_queue.go:173`, which saves strictly more often than batched `Done`), `runRouteLegacy` (`PlanFirst = false` at `plan.go:194-213`, which runs `w.resume` before `filterHeldCandidates` without calling `deferChildrenOfUploads`), and disk I/O errors during `l.done`/`l.flush` saves.
- **Holdings checker:** 3 workers across 4 filter chunks (2 pages each) in `holdings-safety-3w`, 2 workers across 3 filter chunks (2 pages each) in `holdings-liveness` (without symmetry for `LiveSpec`); `RetryAfterShort = 2`, `RetryAfterLong = 3..4`, `Max429 = 2`, `ThrottleBudget = 1`, `MaxTime = 12`. Time uses urgent-step discrete ticks matching real `sleepContext` monotonic timers (`time.NewTimer` + `time.Until`).
- **Holdings left out:** the 1-filter fast path (`len(filters) == 1` at `holdings.go:132-134`), `BuildSessionIDFilterChunks` sizing/escaping, `Keepalive` 30 s tick emission, `api.Client.do` internal OAuth `refreshIfNeeded` and 401 retries after `gate.wait` returns (`internal/account/api/client.go:209-250`), and the `holdings.go:207 -> 211` / `218 -> 150` mutex-free unwind windows.

## Real bug or modeling error?

1. Read the counterexample trace (via `statechart` with `queue-view.mjs` or `holdings-view.mjs`, or `tests/formal/run.sh --local history-queue one <config>` in a Boat sandbox) and match each action against the code map above.
2. If a step cannot occur in the Go code, fix the `.tla` model instead of weakening an invariant.
3. If every step matches the Go code, replay it with a focused `go test` in `internal/history/` (`TERMA_ENV=dev`, no Go comments per `internal/boundary`) before calling it confirmed, keep the failing config with a sibling must-pass twin, and report it.
4. A `MISMATCH` where a break config passes means the model lost reach to test that guard.

## Keeping it in step

When covered Go code changes, update the matching actions and code map, add a vacuity break for any new guard, rerun `tests/formal/run.sh history-queue`, and advance the sync commit above only once every config and break reports `OK`. The `maintain-formal-verification-skill` skill describes the routine.
