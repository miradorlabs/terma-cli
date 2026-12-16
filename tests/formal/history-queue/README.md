# Verify historical session queue and holdings checks (TLA+)

Six TLA+ models cover session scheduling, holdings, preemption and background jobs. The [upload checks](../history-upload/README.md) cover request admission, Codex ancestor eligibility and retries. The queue and holdings models start with the admitted sessions and IDs.

1. `HistorySessionQueue.tla` models `sessionQueue.pool`, `finished[p]` parent-before-child ordering (including chains deeper than the worker count and cyclic parent metadata), `settled[]` and `remaining` accounting on early route stops and `maxConsecutiveRejections`, `routeLedger` batched `Done` saves (`doneSaveBatch = 16`) with immediate `markInProgress` writes, `RouteState` disjointness across abrupt crashes and restarts, and per-session strike counting across consecutive runs (`SessionRecord.Attempts`, `routeBucket.struck`, `maxInProgressFailures`), so one session whose sends always return 5xx cannot block its project forever (QA #74 P1-1).
2. `HistoryHoldings.tla` models `APIHoldingsChecker.Check`, `forEachFilter`, `checkFilter`, and `getPage` sharing one `pauseGate` (`wait`/`hold`/`passed` without epoch) across multi-page filter chunks, overlapping HTTP 429/503 `Retry-After` holds, throttle budget exhaustion, `context.WithCancelCause` first-error preservation, and `HeldSet` integrity.
3. `HistoryPreempt.tla` [plan-3] models foreground-preempts-background coordination for full-history upload: the `upload.intent` and `upload.lock` flocks, `backfill.json` (generation, desired state, account), a foreground `terma history upload`, the supervised background worker with its `IntentBusy` probes, 100 ms yield watcher and 300 ms fast-yield watchdog, `Store.FenceAndClose` plus lock release while an OAuth rotation (`api.RotationActive`) settles, user `pause`/`resume`, account switches, and the relay supervisor that respawns the worker.
4. `HistoryBackfill.tla` checks discovery in the original home, deadlines across pause and restart, sibling progress, and isolation of replacement jobs.
5. `HistoryOutage.tla` checks how a job remembers offline retries separately for lookups and uploads across worker restarts.

6. `HistoryReview.tla` covers the optional personal upload journal, project close and retry guards described below.

TLC explores interleavings of parent waits, early stops, abrupt crashes, overlapping 429 holds and lock handoffs.

Sync commit for the backfill, preemption and outage checks is `cf1e0898e12b411712569f1be15cb07e6ffe5f4f`.

The original queue and holdings maps retain the earlier baseline `bebf2e5e2c040678989da465e508d54acf7c62d2`. Entries marked **[plan-3]** cover sections A, C, G and J of `plan-3-cli.md`. They check per-session commits, chunk checkpoints, the six-hour strike cooldown, batch holdings and fallback, offline waits and foreground preemption.

### [plan-3] additions to the existing models

- `HistorySessionQueue.tla`: `DoneSaveBatch = 1` (each `Done` is its own SQLite commit) with `CrashResumeSafe` strengthened so every in-memory `Done` is already `Done` on disk; sessions of `NumChunks` chunks sent through the cumulative SHA-256 chain checkpointer (`WorkerSendChunk` replays chunks below `acked_chunks` locally and sends the rest, `WorkerCommitCheckpoint` stores `(index + 1, chain hash)` after the 200); a crash between the server's 200 and that commit; transcripts rewritten or truncated between runs (`MutateSession`), which the chain-hash and EOF checks turn into a restart at chunk 0; crash recovery into the next run; and, for supervised background runs, a wall clock, `last_strike_at_ns`, a server outage, and the rule that a strike counts at most once per `Cooldown` (6 hours).
- `HistoryHoldings.tla`: each chunk is first sent as one batch `POST /v1/ai/sessions/holdings`; only a data-host `404` (`LegacyServer`) switches the checker to the paginated legacy `GET`, run sequentially inside the same worker, and later chunks go straight to the `GET`; network and captive-portal errors hold the shared `pauseGate` for an offline backoff without spending throttle budget.

## Properties checked

### `HistorySessionQueue.tla`

| Property | Plain meaning | Harm if broken |
|---|---|---|
| `ParentBeforeChild` | No child session starts `uploadOneSession` before its parent finishes and closes `finished[p]` when the parent is in the queue. | Child session reads `l.parentPresent` as false and drops its parent link even though the parent is uploading in the same batch. |
| `AccurateSettledCount` | On normal exit or early route stop (policy change, throttle budget, `RouteError`, `OrgAccessLost`, or `maxConsecutiveRejections`), every session is counted once across sent, skipped, failed, and `remaining`. | `Summary` and `ProjectIssue.Skipped` double-count a session or silently drop unfinished sessions. |
| `RouteStateDisjoint` | A session is never in more than one of `Done`, `InProgress`, and `Failed` in memory or on disk. | Restart misclassifies a retried or completed session when `preloadStates` and `prepareRouteWork` inspect the maps. |
| `CrashResumeSafe` | Every session that sends data was already saved via `markInProgress`; [plan-3] every in-memory `Done` session is already `Done` on disk (per-session SQLite commit, zero finished sessions lost on SIGKILL or power loss); clean exit leaves disk equal to memory. | A SIGKILL loses track of a partially or fully sent session, routing it through holdings instead of resuming it. |
| `NoWorkerLeaks` | When `pool` returns to `dispatch`, every worker goroutine has exited. | Leaked upload workers keep writing to shared ledger state after `dispatch` returns. |
| `AttemptsBounded` | A strike count lives only on an `InProgress` record, in memory and on disk, and stays below `maxInProgressFailures`: the strike that reaches the limit moves the session to `Failed`. | A stale count on a `Done` or `Failed` record, or a session parked in `InProgress` at the limit, sends it straight back to `Failed` or keeps it wedged. |
| `NoFalseStrike` | Only an all-5xx/408 send failure on an unchanged transcript (`TransientError.strike`) adds a strike or moves a session to `Failed`. Neutral stops, peer-worker stops, cancels and skips never change the count; `--retry-failed` resumes at `maxInProgressFailures - 1`. | Offline laptops, captive portals, rate limits or a Ctrl-C quarantine healthy sessions. |
| `PoisonQuarantined` | The strike that reaches the limit, and a confirmed reader or encode error after the first chunk, both move the session to `Failed` in memory and on disk. | The poison session stays `InProgress`, is resumed first on every run, and stops its project again. |
| `StrikesSinceDoneAtMostOne` | Within one run, at most one strike or quarantine happens between successful uploads (`routeBucket.struck`, cleared by `done`), across all workers and across `w.resume` and `w.upload`. | A short outage with 4 concurrent workers quarantines several healthy sessions at once. |
| `HealthySessionsUnblock` (liveness, across runs) | Under `LiveSpec` over 3 consecutive runs, a session whose every send returns qualifying 5xx is set aside and every other session in the project uploads. | QA #74 P1-1: every later run resumes the poison session first, stops the project, and never reaches the healthy sessions. |
| `QueueTerminates` (liveness) + deadlock check | Under `LiveSpec`, parent-child chains of depth >= workers and cyclic parent metadata never deadlock `finished[p]`, and every worker exits cleanly on normal run, route stop, fatal error, or external cancel. | Hung `terma history upload` process waiting on `<-finished[p]`. |
| `CheckpointPrefixSound` [plan-3] | A resumed session replays locally only chunks the server already accepted for its current transcript bytes: the cumulative chain hash at index `acked - 1` and the EOF check catch a rewritten or truncated transcript and restart at chunk 0. | Chunks a server never received are skipped and the session is marked `Done` with a hole in it. |
| `ResumeReplaysAtMostOneChunk` [plan-3] | A resume that passes both checks starts at most one chunk behind what the server holds: only a crash between the 200 and the checkpoint commit replays a chunk. | Large sessions re-send most of their chunks after every interruption. |
| `DoneImpliesComplete` [plan-3] | Every chunk of a `Done` session's current transcript is on the server. | A session is recorded as uploaded while chunks are missing. |
| `NoStaleCheckpoint` [plan-3] | `acked_chunks` is non-zero only on an `InProgress` row: `MarkDone`, `MarkFailed` and an emptied session clear it. | A later `--retry-failed` or re-upload skips chunks on the strength of an old checkpoint. |
| `NoQuarantineInShortOutage` [plan-3] | In supervised background runs, a session counts at most one strike per cooldown (6 hours), so a server outage shorter than the cooldown never quarantines a healthy session that began with no strikes, however often the supervisor retries. | A 3-minute deploy blip with 10 s supervisor retries sets healthy sessions aside as `Failed`. |
| `EventualQuarantineOfPoisonSession` [plan-3] (liveness, across supervised runs) | A session that draws 5xx on every send is still quarantined after `MaxSessionFailures` strikes in spaced cooldown windows (at least 12 hours), and the rest of its project then uploads (`HealthySessionsUnblock`). | The cooldown keeps a poison session first in line forever and its project never finishes. |

### `HistoryHoldings.tla`

Safety is checked at `getPage` request admission (`holdings.go:207 -> 211`, right after `gate.wait` returns `nil`). Go releases `gate.mu` inside `gate.get()` before `client.Get` runs, so a peer's 429 hold arriving after admission overlaps the already-admitted GET on the wire.

| Property | Plain meaning | Harm if broken |
|---|---|---|
| `NoHoldingsRequestWhileGated` | No worker exits `gate.wait` (`holdings.go:207`) to call `client.Get` while an active held 429/503 `Retry-After` gate is in effect, even under overlapping short and long 429 holds. | Concurrent holdings workers hammer a rate-limited API endpoint during `Retry-After`. |
| `HeldSetIntegrity` | On `nil` error, every filter chunk and every page finished and wrote to `held`; on any error or cancel, `Check` discards partial results and returns an empty `HeldSet`. | Partial holdings results cause already-uploaded sessions to be re-uploaded or valid errors to be hidden. |
| `ErrorCausePreserved` | Without an external cancel, a chunk error or throttle budget error is returned by `context.Cause(workCtx)` instead of `nil` or `context.Canceled`. | `filterHeldCandidates` misreads a real API failure as a user interruption or success. |
| `NoWorkerLeaks` | When `forEachFilter` returns to `Check`, every worker goroutine has exited (`wg.Wait()`). | Workers keep mutating `held` after `Check` returns. |
| `HoldingsCancelDrainsCleanly` (liveness) + deadlock check | Under `LiveSpec`, `forEachFilter` terminates cleanly on completion, first error (`cancel(err)`), budget exhaustion, or external `ctx` cancel with zero deadlocks or livelocks. | Hung `terma history upload` during planning. |
| `NoFallbackOnNon404` [plan-3] | The checker falls back to the legacy `GET` only after a data-host `404` on the batch `POST`; never on `400`, `401`, `403`, `405`, `429`, `5xx`, a network error, or an auth-host `404`. | A transient or permission error silently switches every later chunk to the slow legacy path, or masks a real failure. |

`NoHoldingsRequestWhileGated` [plan-3] also covers offline holds: no worker sends while a peer's offline backoff holds the gate.

### `HistoryPreempt.tla` [plan-3]

Only an in-flight OAuth rotation consumes ticks. Its bound includes the 50 s exchange budget and two 60 s credential writes. The foreground lock wait is shorter than a rotation. The 100 ms watcher poll, 300 ms watchdog and intent probe complete before a tick can pass.

| Property | Plain meaning | Harm if broken |
|---|---|---|
| `MutualExclusion` | One foreground uploader at a time; the worker writes `history.db` only while it holds `upload.lock`, and never alongside a running foreground. | Two uploaders write the same ledger and send the same sessions twice. |
| `NoForegroundExit4FromBackground` | A foreground upload never exits 4 (`upload_running`) because of the background worker, even while the worker is mid OAuth rotation; only another foreground can make it give up. | terma Desktop's own background job makes its foreground uploads fail. |
| `NoPostAfterYieldFence` | Once the yield watcher cancels the worker's `uploadCtx`, it sends nothing more, including after an OAuth rotation settles. | The worker keeps uploading after it handed the lock to a foreground. |
| `RotationSettlesBeforeExit` | A superseded worker can finish a bounded credential renewal after releasing the lock. | A short supervisor drain kills the worker before it can persist the replacement credentials. |
| `NoLostPauseOrResume` | A worker run that started under an older `backfill.json` generation never overwrites a newer `pause` or `resume` when it completes (conditioned write). | `terma history pause` is silently undone. |
| `NoCrossAccountOrProjectLeak` | The worker never sends under an account or server-key project other than the one terma is signed in to now. | History is uploaded to the wrong account after a sign-in switch. |
| `NoBackgroundStartUnderIntent` | The worker never starts uploading while a foreground holds `upload.intent`: it re-checks `IntentBusy` after taking `upload.lock`. | The worker starts a run it must abandon at once, delaying the foreground. |
| `ForegroundEventuallyRuns` (liveness) | A foreground that asks for the lock gets it. | A foreground upload hangs behind the background worker. |
| `BackgroundEventuallyResumesAfterForeground` (liveness) | Once every foreground is done, a still-wanted background job runs again. | Background backfill stops for good after one foreground upload. |

### `HistoryBackfill.tla`

| Property | What must hold |
|---|---|
| `SameHome` | The worker verifies the original home before discovery. |
| `DelaySurvives`, `NoExtraBackoff` | A restart or resume honors a pending throttle. A scheduled deferral avoids the crash penalty. |
| `RetryRemainsScheduled`, `YieldToSibling` | Pending retries keep the relay awake. A ready sibling gets a turn even on a short throttle. |
| `StayForShortWait` | A short throttle keeps the worker if a sibling is delayed, locked, in crash backoff, paused for authentication or signed out. |
| `AtMostOneRejection`, `DoNotInheritFailures` | One retry request covers failures predating enqueue. A replacement job starts with fresh counters. |

### `HistoryOutage.tla`

| Property | What must hold |
|---|---|
| `NoFastRestart`, `BackoffSurvives` | A new worker skips fast retries during a sustained outage and keeps the increasing delay. |
| `EndpointIsolation` | A real response clears only the corresponding outage. A replacement job starts with neither outage. |
| `DelayCapped` | Even after jitter the offline delay stays at or below five minutes. |

## Code map

### `HistoryBackfill.tla`

| Action | Code in `internal/` |
|---|---|
| `Init`, `Start` | `cli/history_control.go:122–148` captures the caller's home. `cli/history_upload_supervised.go:59–74,146–163` checks the deadline on entry and the home before reading history. |
| `Reject` | `history/backfillmeta/job.go:111–137` records the enqueue time. `history/upload_options.go:71`, `history/state_preload.go:31–46`, `history/plan.go:51` and `history/recheck.go:340` apply the same failure cutoff. |
| `SiblingChange` | `relay/daemon/backfill.go:171–217,367–417` publishes sign-in and retry deadlines through `history/backfillmeta/job.go:184–205`. A nudge can trigger a fresh sign-in check. |
| `SiblingReady` | `cli/history_retry.go:39–51` skips future deadlines and rechecks a profile after expiry. `history/backfillmeta/locks.go:95` and `cli/relay_backfill.go:26` check foreground locks, profile and sign-in for the worker and relay. |
| `Throttle`, `Tick`, `Restart` | `cli/history_retry.go:53–87` saves the wait. `cli/history_upload_supervised.go:329–374` yields when a new worker is needed. `relay/daemon/backfill.go:161–219,367–397` honors the deadline and clears crash backoff. |
| `Pause`, `Resume`, `Replace` | `history/backfillmeta/job.go:111–137,151–183` preserves a wait across pause and resume. `history/backfillmeta/carry.go:14–29` and `history/progress_writer.go:30–51` scope counters to the original job. |
| `IdleExit`, `Finish` | `relay/daemon/backfill.go:120–124,171–220` keeps a scheduled job awake. `cli/history_upload_supervised.go:329–374` records completion and uses `MarkIdleIf` for the current generation. |

### `HistoryOutage.tla`

| Action | Code in `internal/` |
|---|---|
| `Spawn` | `history/backfillmeta/job.go:68–89` reads the saved wait. `cli/history.go:351–355` and `cli/history_retry.go:17–25` restore the separate counters. |
| `Offline` | `history/retry_wait.go:125–160` picks the next delay. `history/holdings_retry.go:98–127` and `history/transport_config.go:179–206` defer sustained retries. `history/backfillmeta/job.go:189–230` stores the count and deadline under a generation check. |
| `Response` | `history/holdings_retry.go:88–106` and `history/transport_config.go:169–177` call `Recovered` in `cli/history_retry.go:27–37`. |
| `Replace` | `cli/history_control.go:122–148` queues a fresh job. `history/backfillmeta/job.go:175–183` clears counters on completion. |

The following details have Go regression tests outside the scheduling model.

- In `history/waves.go:165–190,220–248`, the worker estimates unplanned batches from the ledger. It counts resumable sessions and omits completed sessions and failures outside the retry cutoff. After routing each batch, it updates the count per project before lookup. A newly eligible project can increase that estimate. `history/progress_writer.go:64–90` avoids subtracting the same sessions twice.
- In `history/backfillmeta/job.go:68–89,139–149`, the worker reads either wait format. It saves the network wait separately so older relays can see the deadline without rewriting unfamiliar fields. The worker yields on a network wait and reserves the deferred exit for active files. `relay/daemon/backfill_stats.go:32–87` checks the current job and deadline before displaying the running worker.

### `HistorySessionQueue.tla`

| Model action / state | Go code at the original baseline in `internal/history/` |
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

[plan-3] additions to `HistorySessionQueue.tla` (all in `internal/history/`):

| Model action / state | Go code (plan-3 design) |
|---|---|
| `WorkerMarkInProgress` (resume) | `session_upload.go` + `checkpoint.go`: `chunkCheckpointer` starts from the `in_progress` row's `(acked_chunks, acked_chain_hash)` (`store.go` `UpsertInProgress` preserves them; a `failed` row's are cleared); a chain-hash mismatch at index `acked - 1` or `verifyEOF` returns `errCheckpointMismatch` and the single retry restarts at chunk 0 |
| `WorkerSendChunk` | `checkpoint.go` `chunkCheckpointer`: `index < resumeAcked` advances the chain without `pacer.Send`; otherwise `pacer.Send` |
| `WorkerCommitCheckpoint` | `store.go` `UpdateCheckpoint` (`synchronous=NORMAL`) after the 200 |
| `WorkerDone` | `store.go` `MarkDone` (`synchronous=FULL`, clears the checkpoint); `DoneSaveBatch = 1` |
| `WorkerPermFail` / quarantine in `WorkerTransientFail` | `store.go` `MarkFailed` (clears the checkpoint) |
| `WorkerTransientFail` (cooldown) | `session_queue.go` `recordSendFailure`: with `opts.Supervised`, count a strike only if `now - last_strike_at_ns >= 6h` (`store.go` `RecordStrike`); otherwise stop the route without a strike |
| `MutateSession` | A transcript rewritten (different bytes) or truncated (same prefix) between runs |
| `NextRun` after `ProcessCrash` | `OpenStoreForUpload` reopening `history.db` after SIGKILL or power loss; supervised runs advance the clock by the supervisor's `10s -> 30s -> 60s -> 5m` backoff |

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
| `GetPage200` (batch) [plan-3] | `internal/history/holdings_batch.go`: `POST /v1/ai/sessions/holdings` `{"session_ids":[...]}` answers the whole chunk (`{"holdings":[...],"project_id":...}`) |
| `PostResp404` [plan-3] | `internal/history/holdings_batch.go`: `!apiErr.FromAuthHost && apiErr.StatusCode == 404` stores `fallbackLegacyGET` for `client.BaseURL()` and re-runs the chunk through the legacy `GET` (75 IDs per request) sequentially in the same worker |
| `GetPageChunkErr` [plan-3] | `400`, `401`, `403`, `405`, `500` and an auth-host `404` fail the chunk without falling back |
| `GetPageNetErr` [plan-3] | `internal/history/holdings_retry.go:64–152` holds the gate for offline errors. HTTP 408, 502 and 504 use separate short retries. `internal/history/holdings_filter.go:153–181` installs `api.WithBeforeDataAttempt` for every data-host request, including fallback and replay. |

### `HistoryPreempt.tla` [plan-3]

| Model action / state | Go code (plan-3 design) |
|---|---|
| `FStart`, `FIntent`, `FIntentTimeout` | `internal/history/backfillmeta/locks.go` foreground path: bounded 500 ms `flock.Lock` on `upload.intent` |
| `FTryLock`, `FLockAcquire`, `FLockTimeout` | the same: `flock.TryLock(upload.lock)`; when it is busy and `backfill.json` exists, a bounded 10 s `flock.Lock`; on timeout `ErrUploadRunning` (exit 4) |
| `FFinish` | foreground upload returns, releasing `upload.lock` then `upload.intent` (never unlinked) |
| `Spawn` | `internal/relay/daemon/backfill.go`: one supervised child at a time, after `IntentBusy` and `upload.lock` clear, with `--job-gen` and `--expect-account` checked against fresh config |
| `BProbe`, `BProbeRelease` | `internal/cli/history_upload_supervised.go` `validateSupervisedJob`, then `IntentBusy` (`TryLock` + immediate unlock of `upload.intent`) |
| `BTryLock`, `BRecheck` | background `flock.TryLock(upload.lock)` (busy: exit 4, never preempts), then `IntentBusy` again after taking it |
| `BObserveYield` | the yield watcher: 100 ms `IntentBusy` poll and supervised stdin EOF (closed by the relay when `backfill.json`'s generation advances); cancels `uploadCtx` |
| `BUnwind` | graceful unwind, `Store.Close`, release `upload.lock`, exit 76 (`ExitYielded`) within 300 ms |
| `BRotationStart`, `BFenceRelease`, `BRotationDone` | `internal/cli/history_upload_supervised.go:29,287–315` fences the store and releases `upload.lock` while `api.RotationActive()` is true. It waits up to `RefreshBudget + 2 * secret.WriteTimeout` for renewal. |
| `BDrainExpired` | `internal/relay/daemon/backfill.go:35,305–354` closes stdin and allows 175 s for the worker to drain before killing the process group. `TestBackfillDrainAllowsCredentialRotation` checks the bounds against the service stop window. |
| `BPost`, `BAccountLost` | `CheckSignInLost` / `FailOnSignInLost` before each attempt: an account or server-key project change exits 7 (`paused_auth`) |
| `BComplete` | `OnFinish`: `backfill.json` `DesiredState = "idle"` only if `Generation` still equals the run's `--job-gen` |
| `UserPause`, `UserResume` | `internal/cli/history_control.go` `pause` / `resume` / `upload --background`: `Generation++` in `backfill.json` under `backfill.lock`, then `POST /history/nudge` |

## Verification findings

All 16 configurations passed at the sync commit. Each of the 62 deliberate breaks failed on its target check.

The holdings model checks the gate at admission to `doHoldingsCall` in `internal/history/holdings_retry.go:64–137`. Each retry returns to the shared gate. Overlapping holds keep the latest deadline. Finishing the shorter hold cannot clear the longer one.

An admitted call can refresh credentials or replay after a 401. `guardHoldingsBatch` checks consent and checkout evidence on each data request. These internal replays do not reenter the outer pause gate. `HistoryRequestGuards.tla` in the upload area covers the separate consent checks.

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
| `holdings-liveness` | `pass` (`HoldingsCancelDrainsCleanly`) | `LiveSpec` (2 workers, no symmetry) across 3 filter chunks (2 pages each): proves termination, deadlock-freedom, `HeldSetIntegrity`, and `ErrorCausePreserved`. [plan-3] Legacy data host (batch `POST` 404, then `GET`) and one offline hold. |
| `queue-checkpoint-crash` [plan-3] | `pass` | 2 workers, 2 sessions of 2 chunks, 3 runs with SIGKILL crashes (including between a 200 and the checkpoint commit), rewritten and truncated transcripts, strikes, `PermanentError`, route stops and cancel. |
| `queue-background-cooldown` [plan-3] | `pass` | Supervised runs every clock unit through an outage shorter than the cooldown (`OutageEnd = Cooldown = 3`), `MaxSessionFailures = 3`: no healthy session is quarantined. |
| `queue-background-poison-liveness` [plan-3] | `pass` (`EventualQuarantineOfPoisonSession`, `HealthySessionsUnblock`) | `LiveSpec`, 1 worker, 7 supervised runs: the poison session draws strikes at clock 0, 3 and 6, is quarantined, and the healthy session uploads. |
| `holdings-batch-3w` [plan-3] | `pass` | 3 workers on a current data host (batch `POST` answers each chunk, no fallback), overlapping 429/503 holds, 2 offline holds, chunk errors and cancel. |
| `preempt-safety` [plan-3] | `pass` | 2 foregrounds, the background worker (3 spawns) with an OAuth rotation longer than the foreground's lock wait, 2 pause/resume commands and 2 account switches. |
| `preempt-liveness` [plan-3] | `pass` (`ForegroundEventuallyRuns`, `BackgroundEventuallyResumesAfterForeground`) | `LiveSpec`, 1 foreground and the background worker with an OAuth rotation. |
| `backfill-safety` | `pass` | The sibling cases distinguish sign-in, auth hold, crash backoff, locks and deadlines. Counting a held job breaks `StayForShortWait`. Ignoring a recovered job breaks `YieldToSibling`. |
| `outage-safety` | `pass` | The breaks exercise lost counters, cross-endpoint resets, missed recovery, inheritance, capped jitter and a flat delay. |

Vacuity breaks in `breaks.tsv` prove each guarded rule fails when its mechanism is removed:

- `HistorySessionQueue`: `noParentWait` and `misorderedQueue` (`ParentBeforeChild`), `permStopUnsettled`, `markStopSettled`, and `noDroppedCheck` (`AccurateSettledCount`), `noSaveOnInProgress` and [plan-3] `noCommitOnDone` (`CrashResumeSafe`; it replaces `noFinalFlush`, which has nothing left to break once every `Done` is its own commit), [plan-3] `staleCheckpointOnDone` (`NoStaleCheckpoint`), `noChainHashCheck` (`CheckpointPrefixSound`) and `noStrikeCooldownInBackground` (`NoQuarantineInShortOutage`), `noDeleteFailedOnInProg` and `noDeleteInProgOnDone` (`RouteStateDisjoint`), `noWaitGroupWait` (`NoWorkerLeaks`), `noCloseFinished` and `waitEvenIfParentAfter` (`QueueTerminates`), `neverQuarantineOnStrike` (`HealthySessionsUnblock` across 3 runs, reproducing QA #74 P1-1, and `PoisonQuarantined`), `localErrStopsRoute` (`PoisonQuarantined`, which checks that the invariant covers confirmed local errors), `resetAttemptsOnResume`, `strikeOnRouteStop`, `quarantineOnRouteStop` and `strikeOnWorkerStopped` (`NoFalseStrike`), `strikeEveryRacer` and `noStruckGuard` (`StrikesSinceDoneAtMostOne`), and `noSaveOnStrike` (`CrashResumeSafe`).
- `HistoryHoldings`: `noGateHold`, `noGateWaitLoop`, and `passedClearsAll` (`NoHoldingsRequestWhileGated`), `noCancelOnErr` and `returnPartialHeldOnErr` (`HeldSetIntegrity`), `overwriteCause` (`ErrorCausePreserved`), `noWaitGroupWait` (`NoWorkerLeaks`), `noCloseJobs` and `noCancelInFlight` (`Deadlock`), `ignoreWaitCancelErr` (`HoldingsCancelDrainsCleanly`), and [plan-3] `noGateHoldOnNetErr` (`NoHoldingsRequestWhileGated`) and `fallbackOnNon404` (`NoFallbackOnNon404`).
- `HistoryPreempt` [plan-3]: `noPostLockIntentRecheck` (`NoBackgroundStartUnderIntent`), `singleShotIntentTryLock` and `noLockReleaseDuringRotation` (`NoForegroundExit4FromBackground`), `noGenerationGuardOnComplete` (`NoLostPauseOrResume`), `noAccountCheck` (`NoCrossAccountOrProjectLeak`), and `postAfterRotation` (`NoPostAfterYieldFence`).

## Run it

From the repo root:

```sh
tests/formal/run.sh history-queue              # all configs and vacuity breaks
tests/formal/run.sh history-queue configs      # expect.tsv only
tests/formal/run.sh history-queue breaks       # breaks.tsv only
tests/formal/run.sh history-queue one queue-safety-chain
```

## Bounds and assumptions

The backfill model follows one job, one preexisting failure, a throttled request, one sibling state and at most one replacement. The sibling can be absent, ready, waiting for authentication, signed out, locked, in crash backoff or delayed. During a run or short sleep, it can enter a hold or become ready again. Recovery represents expiry followed by a successful readiness check. A one-tick wait represents a throttle of at most five seconds including jitter. A three-tick wait represents a longer throttle. A four-tick crash penalty is a deliberate fault. The model assumes a working job file and stable clock. It checks the choice to yield, without scheduling the sibling's own requests or timing process startup. Go tests cover counter display and the standalone idle timeout.

The outage model follows two endpoints and up to five saved deferrals per endpoint. It starts at the first sustained deferral after fast retries. Delay bases in seconds are 15, 30, 60, 120, 240 and 300, with zero or 25% jitter rounded down to whole seconds and a final cap of 300. It assumes successful job storage and serialized updates. The backfill model checks the deadline before restart. Go tests exercise generation changes, concurrent cancellation, relay status and the legacy job format.

The preemption model uses three rotation ticks and a two-tick foreground wait. The `shortDrain` break permits the supervisor to kill a fenced worker after one tick and violates `RotationSettlesBeforeExit`. The model assumes that the credential store meets its write bounds and that the operating system allows the configured drain.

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

## Personal upload markers

`HistoryReview.tla` covers one representative frozen rank and an independent project with a due notice. The model starts after ranking. A state represents durable storage, so interruption between actions leaves the journal intact. One change to the moving cutoff and one full restart are allowed. `review-safety` checks a three-chunk family and three observations. `review-live` checks two chunks and one observation with strong fairness for releasing the stalled attempt and for the independent project and recurring authorization. An indefinitely signed-out machine has no delivery guarantee.

| Action | Implementation | Guard tested by the negative control |
|---|---|---|
| Prepare | `review_scan.go` and the history parsers | `lostObserver` allows a required record to disappear before sealing. Go tests inject native parser failures. |
| Withdraw, Deliver | `review_inventory.go` and `review_outbox.go` | `regrant` authorizes the former enrollment after withdrawal |
| ReleaseWait | `review_wait.go` and `review_outbox.go` | `stall` holds a peer behind the oldest retry |
| Recover | `review_inventory.go` and `review_freeze.go` | `drift` changes the original cutoff |
| Prepare, Prefix | `review_request.go`, `review_send.go` and `session_attempt.go` | `earlySeal` bypasses a required prefix |
| Rewrite, Restart | `review_dispatch.go` and `review_request.go` | `replayChanged` reuses a possible seal after a rewrite |
| Seal, Lose | `review_request.go` and `review_store.go` | `noWitness` accepts an empty witness chain and `forgetAmbiguity` loses a possible terminal |
| Observe, Converge | `review_pass.go` | `earlySkip` settles an unreadable slot prematurely |
| Fence, Deliver, DeliverPeer | `review_outbox.go`, `internal/cli/history_review.go` and `internal/relay/daemon/backfill_end.go` | `ignoreFence` posts without consent, `mutateEnd` changes the retry and `starvePeer` couples independent projects |

The model represents a retry by the same disposition. Go tests exercise exact bytes, rank digests, SQLite rollback, cross-mode ownership, real transport responses, staging query plans and native file discovery. The model assumes atomic commits and collision-resistant hashes. It makes no claim about downstream storage.
