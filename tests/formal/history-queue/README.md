# Verify historical session queue and holdings checks (TLA+)

Two TLA+ models covering the concurrency gaps left out of `tests/formal/history-upload/README.md` (`internal/history/`):

1. `HistorySessionQueue.tla` models `sessionQueue.pool`, `finished[p]` parent-before-child ordering (including chains deeper than the worker count and cyclic parent metadata), `settled[]` and `remaining` accounting on early route stops and `maxConsecutiveRejections`, `routeLedger` batched `Done` saves (`doneSaveBatch = 16`) with immediate `markInProgress` writes, and `RouteState` disjointness across abrupt crashes and restarts.
2. `HistoryHoldings.tla` models `APIHoldingsChecker.Check`, `forEachFilter`, `checkFilter`, and `getPage` sharing one `pauseGate` (`wait`/`hold`/`passed` without epoch) across multi-page filter chunks, overlapping HTTP 429/503 `Retry-After` holds, throttle budget exhaustion, `context.WithCancelCause` first-error preservation, and `HeldSet` integrity.

Why TLA+ / TLC: both areas coordinate concurrent workers through channels, mutexes, timers, and `context.WithCancelCause`. Their bugs only appear on specific interleavings of parent waits, early stops, abrupt crashes, and overlapping 429 holds.

Sync commit: `c4832d89fdb67a8bb1509382e79fa69b8a7fc808`.

## Properties checked

### `HistorySessionQueue.tla`

| Property | Plain meaning | Harm if broken |
|---|---|---|
| `ParentBeforeChild` | No child session starts `uploadOneSession` before its parent finishes and closes `finished[p]` when the parent is in the queue. | Child session reads `l.parentPresent` as false and drops its parent link even though the parent is uploading in the same batch. |
| `AccurateSettledCount` | On normal exit or early route stop (policy change, throttle budget, `RouteError`, `OrgAccessLost`, or `maxConsecutiveRejections`), every session is counted once across sent, skipped, failed, and `remaining`. | `Summary` and `ProjectIssue.Skipped` double-count a session or silently drop unfinished sessions. |
| `RouteStateDisjoint` | A session is never in more than one of `Done`, `InProgress`, and `Failed` in memory or on disk. | Restart misclassifies a retried or completed session when `preloadStates` and `prepareRouteWork` inspect the maps. |
| `CrashResumeSafe` | Every session that sends data was already saved via `markInProgress`; a crash before `doneSaveBatch` flushes leaves every in-memory `Done` session either `Done` or `InProgress` (resumable via `preloadStates`) on disk; clean exit flushes all buffered `Done` entries. | A SIGKILL before batch flush loses track of a partially or fully sent session, routing it through holdings instead of resuming it. |
| `NoWorkerLeaks` | When `pool` returns to `dispatch`, every worker goroutine has exited. | Leaked upload workers keep writing to shared ledger state after `dispatch` returns. |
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

| Model action / state | Go code (`c4832d89`) |
|---|---|
| `WorkerTakeJob` | `internal/history/session_queue.go:260-268,298-304`, `internal/history/parents.go:74-104` (pre-filled FIFO closed `jobs` channel, `orderParentsFirst` ensures `p < i` on acyclic forests, `session_queue.go:299` guards wait with `ok && p < i`) |
| `WorkerExit` | `internal/history/session_queue.go:298,315` (`for i := range jobs` exits on closed channel) |
| `WorkerWaitParent` | `internal/history/session_queue.go:299-304` (`select { case <-finished[p]: case <-workCtx.Done(): }`) |
| `WorkerStartUpload` | `internal/history/session_queue.go:305-306`, `internal/history/session_upload.go:24-38,142` (`if workCtx.Err() == nil` enters `uploadOneSession` and `l.parentPresent`) |
| `WorkerDropCanceled` | `internal/history/session_queue.go:305,308-313` (`else { dropped = true }` and `close(finished[i])`) |
| `WorkerCancelPreSend` | `internal/history/session_upload.go:38-40,43-45,179-181,208-211,223-225` |
| `WorkerPreSendSkip` | `internal/history/session_upload.go:46-54,65-68,212-217,222-231`, `internal/history/session_queue.go:59-64,120-133` (`l.skip` and `l.emptied`) |
| `WorkerPreSendStop` | `internal/history/session_upload.go:60-62,182-188` (`recheckRouteProject` / `beforeAttempt` policy stop returning unsettled `routeStop`) |
| `WorkerPreSendFatal` | `internal/history/session_upload.go:57-59,117-119,176-178,189-197` (`AccountChangedError`, `SignInLostError`, `SignInRetiredError`, `stateSaveErr`) |
| `WorkerMarkInProgress` | `internal/history/session_upload.go:111-121`, `internal/history/session_queue.go:78-83`, `internal/history/state.go:169-189` (`st.MarkInProgress` deletes `Failed` and saves immediately before `pacer.Send`) |
| `WorkerCancelUpload` | `internal/history/session_upload.go:179-181,234-236` (`context.Canceled` during `pacer.Send` or post-send `statSession`) |
| `WorkerDone` | `internal/history/session_upload.go:245`, `internal/history/session_queue.go:135-153`, `internal/history/state.go:191-205` (`st.MarkDone` deletes `InProgress`/`Failed`, increments `l.unsaved`, saves at `doneSaveBatch`, resets `l.b.rejected = 0`) |
| `WorkerPostSendSkip` | `internal/history/session_upload.go:237-244`, `internal/history/session_queue.go:59-64` (post-send `SkipActive` leaves `InProgress` on disk for resume) |
| `WorkerPermFail` | `internal/history/session_upload.go:205-207`, `internal/history/session_queue.go:103-118`, `internal/history/state.go:248-261` (`st.MarkFailed` deletes `InProgress`, saves immediately, resets `l.unsaved = 0`, returns `routeStop{settled: true}` at `maxConsecutiveRejections`) |
| `WorkerPostSendStop` | `internal/history/session_upload.go:187,198-204,219` (policy change, `OrgAccessLostError`, `RouteError`, or throttle-budget `TransientError` returning unsettled `routeStop`) |
| `WorkerPostSendFatal` | `internal/history/session_upload.go:189-197` |
| `WorkerRecord` | `internal/history/session_queue.go:276-295,307,313` (`record(i, s, err)` with `abandoned` filter and unconditional `close(finished[i])`) |
| `PoolFinish` | `internal/history/session_queue.go:238-253,317-321` (`wg.Wait()`, `dropped` fallback to `ctx.Err()`, `remaining := q.extraRemaining + count(!settled)`, `q.l.stopRoute`) |
| `RunFlush` | `internal/history/session_queue.go:50-57,214-220` (`q.l.flush()` saves any buffered `Done` entries) |
| `ExternalCancel` | Caller `ctx` cancellation (`internal/history/session_queue_test.go:194-216`) |
| `ProcessCrash` | Abrupt SIGKILL before flush; recovery via `preloadStates` (`internal/history/state.go:278-304`) and `prepareRouteWork` (`internal/history/plan.go:46-74`) |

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

No invariant or liveness violations were found on `c4832d89` within either model's scope. All 6 core configs pass and all 22 per-rule vacuity breaks fail on their target checks.

Two code notes verified during modeling:

1. **Why `holdings.go` holds `NoHoldingsRequestWhileGated` without `pauseGate.epoch`.** Unlike `transport.go` (which runs slow `BeforeAttempt`, `t.credential`, and `RoutePacer` sleeps between its top-of-loop gate check and `postOnce`), `holdings.go:207-211` calls `gate.wait` directly before `client.Get`. `gate.wait` loops on `g.get()` until `time.Until(until) <= 0 || !until.After(waited)`, `gate.hold` keeps the maximum `until`, and `gate.passed(resumeAt)` clears `until` only on exact match (`g.until.Equal(until)`). Overlapping short and long 429 holds therefore hold all peer workers until the longest `Retry-After` expires.
2. **Boundary outside `holdings.go`.** `client.Get` (`internal/account/api/client.go:209-250`) can run an OAuth token refresh (`refreshIfNeeded`, line 213) or a 401 refresh retry (`refreshIfCurrent`, lines 223-236) after `gate.wait` returned. Those internal retries do not re-check `holdings.go`'s `pauseGate`. Likewise, an over-budget 429 (`!fits` at `holdings.go:217-218`) returns straight to `forEachFilter:150` (`cancel(err)`) without calling `gate.hold`, matching `transport.go:307-310`.

## Expected verdicts

`expect.tsv` lists every config and its expected verdict; `breaks.tsv` lists the per-rule vacuity checks.

| Config | Expect | Purpose |
|---|---|---|
| `queue-safety-chain` | `pass` | 4 workers (`UploadWorkers`) on a depth-4 parent-child chain (`1 -> 2 -> 3 -> 4`) with resumed `InProgress` and retried `Failed` sessions, `DoneSaveBatch = 2`, `MaxConsecReject = 2`, skips, route stops, fatal errors, cancel, and mid-run SIGKILL crash. |
| `queue-safety-parallel` | `pass` | 3 workers on two parallel parent-child pairs (`1 -> 2`, `3 -> 4`) with `DoneSaveBatch = 3`, concurrent sibling uploads, `PermanentError` / `Done` / `routeStop` races, cancel, and crash. |
| `queue-liveness` | `pass` (`QueueTerminates`) | `LiveSpec` (2 workers, no symmetry) on a depth-4 chain (`depth >= |Workers|`): proves deadlock-freedom and termination under normal run, skips, `maxConsecutiveRejections`, route stop, fatal error, and external cancel. |
| `queue-cycle-nodeadlock` | `pass` (`QueueTerminates`) | `LiveSpec` (2 workers, no symmetry) on cyclic parent metadata (`1 <-> 2` after `orderParentsFirst`): proves `session_queue.go:299`'s `p < i` guard prevents deadlock. |
| `holdings-safety-3w` | `pass` | 3 workers across 4 filter chunks (2 pages each) sharing one `pauseGate`, with overlapping short (2-tick) and long (4-tick) 429/503 holds, over-budget 429 exhaustion (`Max429 = 2 > ThrottleBudget = 1`), chunk errors, and external cancel. |
| `holdings-liveness` | `pass` (`HoldingsCancelDrainsCleanly`) | `LiveSpec` (2 workers, no symmetry) across 3 filter chunks (2 pages each): proves termination, deadlock-freedom, `HeldSetIntegrity`, and `ErrorCausePreserved`. |

Vacuity breaks in `breaks.tsv` prove each guarded rule fails when its mechanism is removed:

- `HistorySessionQueue`: `noParentWait` and `misorderedQueue` (`ParentBeforeChild`), `permStopUnsettled`, `markStopSettled`, and `noDroppedCheck` (`AccurateSettledCount`), `noSaveOnInProgress` and `noFinalFlush` (`CrashResumeSafe`), `noDeleteFailedOnInProg` and `noDeleteInProgOnDone` (`RouteStateDisjoint`), `noWaitGroupWait` (`NoWorkerLeaks`), `noCloseFinished` and `waitEvenIfParentAfter` (`QueueTerminates`).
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

- **Session queue:** 4 workers in `queue-safety-chain` (matching `UploadWorkers = 4`), 3 workers in `queue-safety-parallel`, 2 workers in `queue-liveness` and `queue-cycle-nodeadlock` (without symmetry for `LiveSpec`); 3 to 4 sessions per queue, `DoneSaveBatch` scaled from 16 to 2 or 3, `MaxConsecReject` scaled from 5 to 2. `SaveState` is modeled as atomic (`config.WriteFileAtomic` at `state.go:166`).
- **Session queue left out:** the serial fast path (`Workers <= 1 || len(queue) < concurrentQueueMin` at `session_queue.go:225-236`), `StreamOffsets` immediate-save branch (`len(offsets) > 0` at `session_queue.go:140`, which saves strictly more often than batched `Done`), `runRouteLegacy` (`PlanFirst = false` at `plan.go:194-213`, which runs `w.resume` before `filterHeldCandidates` without calling `deferChildrenOfUploads`), and disk I/O errors during `l.done`/`l.flush` saves.
- **Holdings checker:** 3 workers across 4 filter chunks (2 pages each) in `holdings-safety-3w`, 2 workers across 3 filter chunks (2 pages each) in `holdings-liveness` (without symmetry for `LiveSpec`); `RetryAfterShort = 2`, `RetryAfterLong = 3..4`, `Max429 = 2`, `ThrottleBudget = 1`, `MaxTime = 12`. Time uses urgent-step discrete ticks matching real `sleepContext` monotonic timers (`time.NewTimer` + `time.Until`).
- **Holdings left out:** the 1-filter fast path (`len(filters) == 1` at `holdings.go:132-134`), `BuildSessionIDFilterChunks` sizing/escaping, `Keepalive` 30 s tick emission, `api.Client.do` internal OAuth `refreshIfNeeded` and 401 retries after `gate.wait` returns (`internal/account/api/client.go:209-250`), and the `holdings.go:207 -> 211` / `218 -> 150` mutex-free unwind windows.

## Real bug or modeling error?

1. Read the counterexample trace (via `statechart` with `queue-view.mjs` or `holdings-view.mjs`, or `tests/formal/run.sh --local history-queue one <config>` in a Boat sandbox) and match each action against the code map above.
2. If a step cannot occur in the Go code, fix the `.tla` model instead of weakening an invariant.
3. If every step matches the Go code, replay it with a focused `go test` in `internal/history/` (`TERMA_ENV=dev`, no Go comments per `internal/boundary`) before calling it confirmed, keep the failing config with a sibling must-pass twin, and report it.
4. A `MISMATCH` where a break config passes means the model lost reach to test that guard.

## Keeping it in step

When covered Go code changes, update the matching actions and code map, add a vacuity break for any new guard, rerun `tests/formal/run.sh history-queue`, and advance the sync commit above only once every config and break reports `OK`. The `maintain-formal-verification-skill` skill describes the routine.
