# Verify relay daemon locking, handoff, routing gate, and graceful shutdown (TLA+)

One TLA+ model (`DaemonHandoff.tla`) covering the relay daemon's singleton locking, supersede / `--follow` handoff, `WithRoutingRelayGate` / `EnsureRoutingRelay`, service supervision (`Supervise` / launchd / systemd), self-update quiesce (`Updater.Run`, `selfupdate.auto`, `Quiesce`, `QuiesceDroppingPolicyWaits`), and graceful shutdown (`ln.Close` -> `<-served` -> `accepted.await` -> `srv.Shutdown`/`srv.Close` -> `open.Wait` -> `cancel` -> `<-engine` with sleeping/keyless/backoff/posting outbox senders -> `workers.Wait`).

Why TLA+ / TLC: daemon handoff and shutdown coordinate independent OS processes, file locks (`daemon.lock`, `follower.lock`, `service-wait.lock`, `update/run.lock`), signal/file messages (`SIGTERM`, `daemon.json`, `replace`, `stop`), and concurrent goroutines (HTTP connections, held parts, outbox senders, self-updater). Failures occur only on narrow cross-process and goroutine interleavings that unit tests rarely schedule.

Sync commit: `82ba0182` (`main`, which includes the Finding F1, F2 and F4 fixes) plus the Finding F3 fix (a relay that updated itself hands over to a `--follow` relay, which waits out a concurrent `WithRoutingRelayGate`) and the lost-record fix (`routing.lock`, and a relay that writes a lost `daemon.json` back).

## Properties checked

| Property | Plain meaning | Harm if broken |
|---|---|---|
| `NoSplitBrain` | Never two active relays holding listeners/outbox simultaneously. | Port conflicts, duplicate/corrupted outbox reads, and double delivery. |
| `RoutingGateExclusive` | While `WithRoutingRelayGate` runs `PurgeOldOutbox` and `fn()`, no pre-routing or routing relay is active or can start, and the gate holds `daemon.lock`. | A live relay writes or drains outbox files concurrently with routing-state migration or `PurgeOldOutbox`. |
| `NoOrphanedHandoff` (liveness) | Whenever a live relay stops due to `stopReplaced` or `stopUpdated`/`stopUpdatedByAnother` while setup is still present, either the service supervisor or a `--follow` / `afterRelay` replacement starts cleanly — telemetry is never left permanently dead. | Silent loss of all local OTLP telemetry after an upgrade or hook supersede until another command happens to respawn the relay. |
| `NoWrongPIDSignaled` | `Stop`, `stopAndLock`, `EnsureRoutingRelay`, `StopFile`, and `ReplaceFile` PID matching never signal a stale crashed PID or a freshly restarted newer/routing relay. | Killing an unrelated process (if a crashed PID was recycled) or killing the brand-new routing-capable relay that just replaced an older one. |
| `ClaimsMatchRelay` | Hooks write claims for a routing-capable relay and withhold them from a pre-routing one, whether or not `daemon.json` is readable. | A routing relay holds every record because no claim names its project, or a pre-routing relay sends claimed records to the wrong project. |
| `NoNonPolicyHoldDroppedByUpdate` | Self-update `Quiesce` / `QuiesceDroppingPolicyWaits` never exits while non-policy held parts remain (`heldRegular > 0`) or HTTP exports are in flight. | Self-update drops unclaimed trace/session spans that still had time to be claimed. |
| `NoPostEngineExport` | `open.Wait()` finishes closing every accepted HTTP connection before `cancel()` stops `r.Run(engineCtx)`. | In-flight HTTP export calls `r.hold()` or `r.sender()` (`r.wg.Add(1)`) concurrently with `dropHeldAtExit()` / `r.wg.Wait()`. |
| `SelfUpdateNoClobber` | `selfupdate.auto` / `Apply` never overwrites a binary already replaced on disk by another install (`c.Replaced(exe)`). | Relay self-update downgrades or clobbers a concurrent `terma update` or package-manager upgrade. |
| `SleepingSenderExitsBeforeGrace` | Idle, keyless, and backoff-sleeping outbox senders wake immediately on `close(r.stopping)` without waiting out the 5 s `Grace` timer. | Every relay restart stalls for the full `Grace` window whenever any route is idle, keyless, or retrying. |
| `GracefulShutdownTerminates` (liveness) + deadlock check | Under `LiveSpec`, shutdown with active `fresh`/`inflight`/`idle_keepalive` HTTP connections, held parts (regular + policy-wait), sleeping/keyless/backoff/posting outbox senders, and `Updater.Run` always terminates cleanly with zero deadlock. | Hung relay daemon holding `daemon.lock` and blocking restarts or service stop. |

## Code map

| Model action / state | Go code (`82ba0182` + F3 fix) |
|---|---|
| `lockHolder`, `followLockHolder`, `serviceWaitHolder` | `internal/relay/daemon/layout.go:17,23-24,52-58`, `internal/flock/flock_unix.go:70-85` (`LockFile`, `FollowLockFile`, `ServiceWaitFile`, `Running`) |
| `runFile`, `replaceFile`, `stopFile` | `internal/relay/daemon/layout.go:21-22,27`, `internal/relay/daemon/run.go:121-125,251-276,345-354` |
| `RelayInitCheck` | `internal/relay/daemon/run.go:63-86`, `internal/relay/daemon/follow.go:31-39`, `internal/relay/daemon/lock.go:23-37` (service token pre-check, `FollowLockFile` acquire, `ServiceWaitFile` mark, `TryLock(LockFile)`) |
| `RelayWaitAcquireLock` | `internal/relay/daemon/lock.go:32-44`, `internal/relay/daemon/follow.go:41-50` (poll `LockFile`, release `FollowLockFile` / `ServiceWaitFile`) |
| `RelayFollowTimeout` / `RelayWaitSigterm` | `internal/relay/daemon/follow.go:38,51-66`, `internal/relay/daemon/lock.go:12-14` (`replacedMaxWait + followSlack` wait; at the deadline the follower releases `FollowLockFile`, rereads `FollowAskedFile` and takes the lock back on a change; `ctx.Done()`) |
| `RelayClearStaleRunFile` | `internal/relay/daemon/run.go:91-115` (`os.Remove(RunFile)`, `Token`, `listen`, `relay.New`) |
| `RelayWriteRunFile` | `internal/relay/daemon/run.go:121-125` (`WriteFileAtomicNoSync(RunFile, RunInfo{..., Routing: true})`) |
| `RunFileLost` / `RelayRestoreRunFile` | `daemon.json` emptied, removed or never written; `internal/relay/daemon/run.go:347` (`watch` writes the record back each tick) |
| `RoutingLockHeld` / `PreRoutingGone` | `internal/relay/daemon/run.go:95-108,346` (`RoutingLockFile`; the model has no failed acquisition, and Go retries one each `watch` tick, so claims can still be withheld when `daemon.json` is lost while the lock path is unusable), `internal/relay/daemon/lifecycle.go:241-249`, `internal/cli/hook.go:170-173` |
| `RelayWatchSetupGone` / `Sigterm` / `StopFile` / `ReplaceFile` | `internal/relay/daemon/run.go:289-320,345-354` (`watch`, `requested`) |
| `RelayWatchReceiveUpdate` / `UpdateQuiesce` / `ReplaceExit` / `ServeFailed` | `internal/relay/daemon/run.go:301-334`, `internal/relay/run.go:135-170` (`Quiesce`, `QuiesceDroppingPolicyWaits`, `Holding`) |
| `RelayFastUnlinkRunFile` / `RelayUnlockAndExit` | `internal/relay/daemon/run.go:60-62,90,125` (`Result.Restart()`, LIFO defers `os.Remove(RunFile)` then `unlock()`) |
| `RelayAfterUpdateSpawn` | `internal/cli/relay_run.go:108-127` (`afterRelay`: `update --refresh` then `spawnRelay` when `!res.Service`), `internal/relay/daemon/lifecycle.go:331-341` (`RespawnFrom`: `RunningRelay`, `serviceWaiting`, `askToFollow`, `follow`) |
| `RelayAfterSupersede` | `internal/relay/daemon/lifecycle.go:333-335, 122-143` (`RespawnFrom` -> `supersedeRelay` with the record it read, when a relay is already running) |
| `HookStart` / `HookTryLock` / `HookSupersedeRead` / `HookSupersedeAct` | `internal/relay/daemon/lifecycle.go:95-143, 260-275` (`SpawnFrom`, `supersede`, `askToFollow` in `follow.go:17-19`, `serviceWaiting`, `follow`) |
| `SupervisorStartChild` / `SupervisorObserveExit` | `internal/relay/daemon/supervise.go:19-71`, `internal/cli/relay_supervise.go:53-70`, `internal/relay/service/launchd.go:36`, `internal/relay/service/systemd.go:18` |
| `StopStart` / `StopPidRead` / `StopPidSettle` / `StopSendSignal` / `StopWaitFinish` | `internal/relay/daemon/lifecycle.go:25-91` (`Stop`, `relayPID`, `settle`, `recordedPID`) |
| `GateStart` / `GateEnsure*` | `internal/relay/daemon/lifecycle.go:149-176, 241-260` (`EnsureRoutingRelay`, `PreRoutingGone`, `awaitPreRoutingGone`) |
| `GateTryLock` / `GateStopAndLock*` / `GateFinishAndUnlock` / `GateRestartRelay` | `internal/relay/daemon/lifecycle.go:178-239` (`WithRoutingRelayGate`, `runUnderRelayGate` with `os.Remove(RunFile)` at line 216, `stopAndLock`) |
| `ShutCloseListener` / `ShutAwaitFresh` | `internal/relay/daemon/run.go:166-170`, `internal/relay/daemon/accept.go:18-71` (`ln.Close`, `<-served`, `accepted.await`) |
| `ShutHttpTimeout` / `ShutOpenDone` / `Http*` | `internal/relay/daemon/run.go:129-143,171-177`, `internal/relay/relay.go:202-229` (`srv.Shutdown`, `srv.Close`, `open.Wait`, `r.refusing`, `cancel()`) |
| `EngineShutdownStart` / `EngineGraceTimeout` / `EngineFinish` | `internal/relay/run.go:27-41` (`r.sweep`, `r.dropHeldAtExit`, `close(r.stopping)`, `r.wg.Wait`, `Grace` -> `r.cancelSend`) |
| `SenderWakeOnStop` / `SenderCheckExit` / `SenderStartPost` / `SenderPostFinish` / `SenderCancelOnSendCtx` | `internal/relay/forward.go:106-261`, `internal/relay/projectsender.go:158-277` (`sender.loop`, `sleep`, `<-stop`, `<-ctx.Done()`) |
| `ShutEngineDone` / `ShutWorkersDone` | `internal/relay/daemon/run.go:178-179` (`<-engine`, `workers.Wait`) |
| `UpdaterAcquireLock` / `UpdaterFinishApply` / `UpdaterSendPass` / `UpdaterExitOnCancel` / `ExtInstallReplaceBinary` | `internal/relay/daemon/update.go:28-69`, `internal/cli/relay_run.go:136-154`, `internal/selfupdate/auto.go:12-18,50-143`, `internal/selfupdate/attempt.go:22-79`, `internal/selfupdate/selfupdate.go:223-229` |

## Confirmed findings on `main` (`c4832d89`)

Four real concurrency bugs were found by TLC on unmodified `main` (`c4832d89`) and confirmed by focused replays against the real Go code in `internal/relay/daemon`. All four are fixed and no finding is open: each config now passes and a vacuity break puts the bug back.

### Finding F1 (`handoff-finding-ensure-wrong-pid`, fixed) — `EnsureRoutingRelay` killed a freshly restarted routing-capable relay

- **Where:** `internal/relay/daemon/lifecycle.go:157-165` (`EnsureRoutingRelay`) and `lifecycle.go:55-91` (`relayPID`, `settledRelay`, `recordedRelay`).
- **What happened:** After `Supersede` asks a pre-routing relay (`Routing: false`) to step aside, `awaitPreRoutingGone(dir, GateStopWait)` can time out just as the pre-routing relay exits and the new routing-capable relay (`Routing: true`) takes `daemon.lock` and writes `daemon.json`. `EnsureRoutingRelay` then called `relayPID(dir)` without looking at `Routing`, got the new routing relay's PID, and sent it `SIGTERM`. When called standalone (e.g. `cli/refresh.go:25`) on a hook/`--follow` relay, `SIGTERM` produces `stopAsked` (`Restart() == false`), killing the new relay permanently.
- **Fix:** `settledRelay(dir)` (`lifecycle.go:63-77`) returns the settled `RunInfo` instead of just its PID: the record read after the 25 ms `settle()` must name the same PID as the first read while `daemon.lock` is still held. `EnsureRoutingRelay` (`lifecycle.go:160`) signals only when that record says `Routing: false`. PID and `Routing` come from the same `daemon.json` read, so a check-then-read gap cannot pair a pre-routing verdict with a routing relay's PID. A routing relay that takes over after the second read has a different PID, so `SIGTERM` goes to the exited pre-routing PID and the `StopFile` fallback names that PID, which the new relay ignores (`requested`, `run.go:358-367`). `relayPID` keeps its old behavior for `Stop` and `stopAndLock`. The model checks `runFile.routing` on the settled read in `GateEnsurePidSettle`, so `handoff-finding-ensure-wrong-pid` now passes `NoWrongPIDSignaled`, and the `ensureSignalsAnyRelay` break in `breaks.tsv` restores the old read and fails it. The must-pass twin `handoff-twin-ensure-recheck` was removed: with the fix as the default it only differed from the finding config by the unrelated F2/F3 fix flags.
- **Go regression tests:** `TestEnsureRoutingRelaySparesTheRoutingRelayThatTookOver` in `internal/relay/daemon/lifecycle_routing_unix_test.go` serves `daemon.json` through a FIFO so the routing relay's record replaces the pre-routing one exactly between the timed-out wait and the PID read; it fails on `e9cf8c14` (the routing relay gets `SIGTERM`) and passes with the fix. `TestEnsureRoutingRelayStillStopsAPreRoutingRelayThatOutlivesTheWait` in `lifecycle_routing_test.go` checks that a pre-routing relay still gets `SIGTERM` after the wait.
- **Real-code replay on `c4832d89` (confirmed in 0.064 s):**
  Running `EnsureRoutingRelay(stateDir, "2.0.0")` with `GateStopWait = 0`, a pre-routing `RunInfo{PID: 999999, Version: "0.9.0", Routing: false}` while holding `daemon.lock`, and a concurrent goroutine swapping `daemon.json` to `RunInfo{PID: victim.Process.Pid, Version: "2.0.0", Routing: true}` 60 µs after `follow()` runs:
  ```text
  === RUN   TestFormalReproF1_EnsureRoutingRelayKillsFreshRoutingRelay
      formal_findings_repro_test.go:61: REPRO F1 CONFIRMED on attempt 13 (delay=60µs): EnsureRoutingRelay returned <nil> and KILLED fresh routing relay pid=2319978 with SIGTERM
  --- PASS: TestFormalReproF1_EnsureRoutingRelayKillsFreshRoutingRelay (0.06s)
  ```

### Finding F2 (`handoff-finding-stale-follow-orphan`, fixed) — Stale `--follow` holding `FollowLockFile` blocked a newer supersede and orphaned a hook relay

- **Where:** `internal/relay/daemon/lifecycle.go:122-143, 268-275` (`supersede`, `follow`), `internal/relay/daemon/run.go:78-102, 331, 345-347`, `internal/relay/daemon/lock.go:12-49`.
- **What happens:** A `--follow` process `F0` holds `follow.lock` for up to `replacedMaxWait + followSlack` (2 m 30 s) even after a different relay `A1` takes `daemon.lock` (for example because another `Spawn` beat `F0` during the 25 ms `followPoll` gap, or because two concurrent `follow()` calls both saw `follow.lock` free before either child acquired it at `run.go:80`). When a newer hook later supersedes `A1`, `supersede` writes `ReplaceFile = A1.PID` and calls `follow()`, which sees `follow.lock` busy and returns without spawning a new follower. While `A1` waits out `replacedMaxWait` holding spans, `F0`'s earlier deadline expires and `F0` exits. `A1` then exits with `stopReplaced` (`Service == false`, so `afterRelay` does not respawn it) and telemetry is left permanently dead. (Even when `A1` is not holding spans, `F0` takes over running the older binary version instead of the superseding version.)
- **Fix:** `supersede` (`lifecycle.go:140`) calls `askToFollow` (`follow.go:17-19`) before `follow()` tries the follower lock. It writes a fresh random value to `follow-asked` (`FollowAskedFile`). The `--follow` wait moved from `lock()` into `followTurn` (`follow.go:31-67`). When its `replacedMaxWait + followSlack` wait runs out, the follower releases the lock, reads `follow-asked` again and compares it with the value it read when it took the lock (`follow.go:56-66`). On a change it takes the lock back and waits another `replacedMaxWait + followSlack`, so its wait ends at least that long after any ask. A hook writes `follow-asked` before it tries the lock, and the follower releases the lock before its re-read, so a hook that finds the lock busy is always seen by the follower holding it, and a hook that finds it free starts its own follower. An unreadable `follow-asked` counts as a change, so a transient read error extends the wait (by at most two more rounds) instead of ending it. The follower lock file is now `follower.lock` instead of `follow.lock`: a `--follow` process from a `terma` without this fix never reads `follow-asked`, so a fixed hook must not treat its lock as a waiting successor. During an upgrade a fixed hook therefore starts its own follower beside an older one, and whichever takes `daemon.lock` first runs. The follower keeps its own binary: an older fixed follower still takes over first, and the next hook supersedes it as before. The model puts the fix in `HookSupersedeAct` and `GateEnsureSupersede`: a supersede that finds a follower holding the follower lock while the relay it read still holds `daemon.lock` retargets that follower to it, so `RelayFollowTimeout` cannot fire until that relay is gone. The model does this atomically; the Go re-read after release gives the same result, because no ask can land unseen. `RelayInitCheck` also retargets a follower to the relay that holds `daemon.lock` when it takes the follower lock: its wait starts then, in the old code and the new, so it covers a relay already asked to step aside. The earlier model left this out and kept the target named at spawn, which let a follower spawned by a slow hook time out early. The model has no followers from older `terma` releases. `handoff-finding-stale-follow-orphan` now passes `NoOrphanedHandoff`, and the `staleFollowerBlocks` break in `breaks.tsv` drops the supersede retarget and fails it. The must-pass twin `handoff-twin-follow-handoff` matched the fixed config exactly and was removed; its `noFollowOnSupersede` break now runs on `handoff-finding-stale-follow-orphan`. The old twin also checked an `AlreadyRunning` exit for a follower whose target was gone at start and copied the superseding version onto the follower; the Go fix does neither, so the model no longer does.
- **Go regression tests:** in `internal/relay/daemon/follow_stale_test.go`, `TestAFollowerWaitingSinceAnEarlierSupersedeTakesOverFromTheRelayANewerTermaReplaces` starts a `1.2.0` follower beside a `1.2.0` relay that holds spans, lets most of the follower's wait pass, then supersedes the relay from `1.3.0`. On `ad3cf835` the follower times out before the relay steps aside and no relay runs; with the fix it takes over. `TestAFollowerKeepsWaitingWhenAskedAgainAsItGivesUp` writes `follow-asked` at the follower's deadline, while it still holds the follower lock, as a hook that finds the lock busy would, and checks that the follower takes the lock back and takes over. Both shorten `replacedMaxWait` and `followSlack` and run in under 9 s.
- **Real-code replay (confirmed in 36.00 s using real `followSlack = 30s` and `replacedMaxWait = 3s`):**
  Starting hook relay `A1` (v1.2.0) holding 5 sessionless spans (`postSessionlessSpans`), starting real `--follow` runner `F0` (v1.2.0) holding `follow.lock`, waiting 31 s, then calling `Spawn(stateDir, "1.3.0")`:
  ```text
  === RUN   TestFormalReproF2_StaleFollowBlocksNewerSupersedeAndOrphansHandoff
      formal_findings_repro_test.go:130: REPRO F2 CONFIRMED: A1 exited Replaced=true Service=false, stale F0 timed out (AlreadyRunning=false), newer supersede spawned 0 followers, Running(dir)=false
  --- PASS: TestFormalReproF2_StaleFollowBlocksNewerSupersedeAndOrphansHandoff (36.00s)
  ```

### Finding F3 (`handoff-finding-update-gate-orphan`, fixed) — Self-updated hook relay handoff lost to concurrent `WithRoutingRelayGate`

- **Where:** `internal/cli/relay_run.go:108-119` (`afterRelay`), `internal/relay/daemon/lifecycle.go:95-110, 122-143, 178-219` (`SpawnFrom`, `supersede`, `WithRoutingRelayGate`).
- **What happened:** Two interleavings left telemetry permanently dead after a hook-launched (`Service == false`) relay exited on `stopUpdated` / `stopUpdatedByAnother` (removing `daemon.json` and unlocking `daemon.lock` before `afterRelay` runs):
  - **F3a:** While `afterRelay` ran `terma update --refresh`, `WithRoutingRelayGate` checked `stoppedRelay := Running(dir)` (`false`) and acquired `daemon.lock` (writing no `daemon.json`). `afterRelay` then called `SpawnFrom`: `TryLock(LockFile)` returned `IsBusy`, `supersede` saw `RunningRelay(dir) == false` and did not call `follow()`, and `SpawnFrom` returned. `WithRoutingRelayGate` finished `fn()`, unlocked `daemon.lock`, saw `stoppedRelay == false`, and did not call `restartRelay`.
  - **F3b (surfaced by TLC):** Even if `afterRelay`'s `SpawnFrom` acquired and released `daemon.lock` (`lifecycle.go:97-104`) *before* `WithRoutingRelayGate` locked it, `SpawnFrom` launched a non-`--follow` child (`poll = 0`). If `WithRoutingRelayGate` (with `stoppedRelay == false`) grabbed `daemon.lock` before that child reached `daemon.Run`, the child saw `IsBusy` and exited `AlreadyRunning = true`; the gate later unlocked without calling `restartRelay`.
- **Fix:** `afterRelay` now calls `daemon.RespawnFrom` (`lifecycle.go:331-341`) instead of `SpawnFrom`. When a relay with a record already runs, it supersedes it as a hook would, acting on the record it read (`supersedeRelay`: nothing if it runs this release or a newer one, otherwise `ReplaceFile`, `askToFollow` and a `--follow` relay). Otherwise, unless a service of the updated terma waits on `ServiceWaitFile`, it calls `askToFollow` and `follow`, so the new relay is always a `--follow` relay. `RespawnFrom` runs in the exiting relay, whose own binary was replaced on disk, so `serviceRunsThis` (`lifecycle.go:277`) and `supersedeRelay` compare the service definition with the binary `RespawnFrom` starts (`checkServiceOf` in `service.go`), not with the exiting relay's binary. The model's `EnableService` already means a service of the terma doing the handoff, so the model needs no change for this. That relay waits on `daemon.lock` for up to `replacedMaxWait + followSlack` (2 m 30 s) whether the gate held it before `afterRelay` ran (F3a) or took it before the new relay started (F3b), then takes over when the gate lets go. If another follower already holds `follower.lock`, `follow` starts nothing, and the `askToFollow` write extends that follower's wait (the F2 mechanism, `follow.go:56-66`), so it takes over in the updated relay's place (with its own binary; the next hook supersedes it as before). The model makes this the default in `RelayAfterUpdateSpawn` and `RelayAfterSupersede`, so `handoff-finding-update-gate-orphan` now passes `NoOrphanedHandoff`. The `afterRelaySpawnFrom` break in `breaks.tsv` restores the old `SpawnFrom` call and fails it, and `noAfterRelaySpawn` (no replacement at all) now runs on the same config. The must-pass twin `handoff-twin-update-gate-handoff` and the `FixUpdateGateHandoff` constant were removed: the twin's `--follow` spawn is now the default, and the model also covers a relay already running and a waiting service or follower, as the Go code does.
- **Go regression tests:** in `internal/relay/daemon/respawn_test.go`, `TestAnUpdatedRelaysReplacementWaitsOutARoutingGateThatHeldTheLockFirst` (F3a) calls `RespawnFrom` inside `WithRoutingRelayGate`, and `TestAnUpdatedRelaysReplacementWaitsOutARoutingGateThatTookTheLockBeforeItStarted` (F3b) lets the gate take `daemon.lock` between `RespawnFrom` and the start of the relay it launched. Both run that relay in process through the `start` seam and check that it takes over once the gate lets go. With `afterRelay`'s old `SpawnFrom` call on `b0533ad9`, F3a starts no relay and F3b's relay exits `AlreadyRunning`. Two more tests check that `RespawnFrom` leaves a relay of this release or a newer one alone, supersedes an older one, and starts nothing beside a waiting service or follower (asking the follower to keep waiting).
- **Real-code replay (confirmed in 0.00 s):**
  Running a real hook relay with `Updater: installsAtOnce()` until `res.Updated == true`, then running `WithRoutingRelayGate(stateDir, "1.3.0", fn)` whose `fn` invokes `SpawnFrom("/nonexistent/terma", stateDir, r.res.Installed)`:
  ```text
  === RUN   TestFormalReproF3_StopUpdatedHandoffLostToRoutingRelayGate
      formal_findings_repro_test.go:171: REPRO F3 CONFIRMED: hook relay exited Updated=true Installed=1.3.0, afterRelay SpawnFrom hit busy gate lock with no RunFile, gate finished with restarts=0 followCalls=0 Running(dir)=false
  --- PASS: TestFormalReproF3_StopUpdatedHandoffLostToRoutingRelayGate (0.00s)
  ```

### Finding F4 (`handoff-finding-gate-stale-pid`, fixed) — `WithRoutingRelayGate` did not clear stale `daemon.json`, letting `Stop` / `relayPID` signal a dead/recycled PID

- **Where:** `internal/relay/daemon/lifecycle.go:190-217` (`WithRoutingRelayGate`, `runUnderRelayGate`), `lifecycle.go:55-77` (`relayPID`), compared with `internal/relay/daemon/run.go:104`.
- **What happens:** Unlike `daemon.Run` (`run.go:104`, which removes stale `daemon.json` right after acquiring `daemon.lock` so `relayPID`'s 25 ms `settle()` rejects stale records), `WithRoutingRelayGate` acquires `daemon.lock` and holds it across `PurgeOldOutbox` and `fn()` without removing a stale `daemon.json` left by a crashed (`SIGKILL`) relay. Any concurrent `Stop(dir)` (or `stopAndLock` / `EnsureRoutingRelay`) runs `relayPID(dir)`: `Running(dir)` is `true` and `recordedPID(dir)` remains unchanged across the entire 25 ms `settle()`, so `relayPID(dir)` returns the stale crashed PID and `Stop(dir)` sends `SIGTERM` to it (killing an unrelated process if the OS recycled that PID).
- **Fix:** `runUnderRelayGate` (`lifecycle.go:216`) removes `RunFile` as soon as the gate holds `LockFile`, on both the `TryLock` and the `stopAndLock` path. The model clears `runFile` in `GateTryLock` / `GateStopAndLockTry`, so `handoff-finding-gate-stale-pid` now passes `NoWrongPIDSignaled`, and the `gateKeepsStaleRunFile` break in `breaks.tsv` restores the old behavior and fails it. The must-pass twin `handoff-twin-gate-clear-runfile` matched the fixed config exactly and was removed.
- **Go regression test:** `TestWithRoutingRelayGateClearsADeadRelaysRecord` in `internal/relay/daemon/lifecycle_routing_test.go`.
- **Real-code replay on `c4832d89` (confirmed in 0.10 s):**
  Writing a stale `daemon.json` naming a live unrelated child process (`supervisedChild("wait")`), confirming `relayPID(dir) == 0` when unlocked, then entering `WithRoutingRelayGate` and calling `relayPID(dir)` + `Stop(dir)` while the gate holds `daemon.lock`:
  ```text
  === RUN   TestFormalReproF4_WithRoutingRelayGatePreservesStaleRunFileAndSignalsDeadPID
      formal_findings_repro_test.go:214: REPRO F4 CONFIRMED: stale daemon.json survived WithRoutingRelayGate lock acquisition; relayPID(dir) returned 2314627 across 25ms settle() and Stop(dir) KILLED unrelated process pid=2314627
  --- PASS: TestFormalReproF4_WithRoutingRelayGatePreservesStaleRunFileAndSignalsDeadPID (0.10s)
  ```

### Additional model observation (non-orphan): stale `ReplaceFile` overwrite

During modeling of `handoff-twin-follow-handoff`, TLC also showed that because `supersede` (`lifecycle.go:124-138`) reads `RunningRelay(dir)` and later blindly overwrites `ReplaceFile` with `running.PID`, a slow earlier hook that observed Relay 1 can overwrite `ReplaceFile` with `1` right after a newer hook wrote `2` for Relay 2. Relay 2 then reads `1`, deletes `ReplaceFile`, and ignores it, staying on the older version while the newer follower waits out its 2 m 30 s timeout. Telemetry stays alive (so `NoOrphanedHandoff` holds), but the version upgrade is deferred until another hook runs.

## Expected verdicts

`expect.tsv` lists every config and its expected verdict; `breaks.tsv` lists the 21 per-rule vacuity checks.

| Config | Expect | Purpose |
|---|---|---|
| `handoff-safety-core` | `pass` | Multi-process safety (`NoSplitBrain`, `RoutingGateExclusive`, `NoWrongPIDSignaled`, deadlock-freedom) across pre-routing relay, `WithRoutingRelayGate`, `Stop(dir)`, supersede/`--follow`, SIGKILL crash + `settle()`, and setup removal. |
| `handoff-chart-small` | `pass` | Chart-sized (`<= 500` states, 263 distinct states) pre-routing supersede + `WithRoutingRelayGate` config for clean `statechart` visualization. |
| `handoff-liveness-service` | `pass` (`NoOrphanedHandoff`) | `LiveSpec` service-supervised lifecycle: hook-to-waiting-service handoff (`ServiceWaitFile` suppresses `--follow`), `stopReplaced` supervisor restart, and `stopUpdated` supervisor restart. |
| `handoff-shutdown-update` | `pass` (`GracefulShutdownTerminates`) | `LiveSpec` full graceful shutdown + self-update: `fresh`/`inflight`/`idle_keepalive` HTTP conns, regular + policy-wait holds, `Quiesce`/`QuiesceDroppingPolicyWaits`, sleeping/keyless/backoff/posting outbox senders, `Updater.Run`, external binary replacement, `Stop`, `stopServeFailed`, and `stopSetupGone`. |
| `handoff-finding-ensure-wrong-pid` | `pass` | Regression for fixed Finding F1: `awaitPreRoutingGone` times out as a routing relay takes over, and `EnsureRoutingRelay` never signals the routing relay. |
| `handoff-finding-stale-follow-orphan` | `pass` (`NoOrphanedHandoff`) | Regression for fixed Finding F2: a `--follow` process still holds `follower.lock` after another relay took `daemon.lock`, a newer hook supersedes that relay while it holds parts, and the follower extends its wait at its deadline so it takes over. |
| `handoff-finding-update-gate-orphan` | `pass` (`NoOrphanedHandoff`) | Regression for fixed Finding F3: a `stopUpdated` hook relay exits while `WithRoutingRelayGate` (with `stoppedRelay == false`) takes `daemon.lock` before or after `afterRelay` starts its replacement, and the `--follow` replacement takes over once the gate lets go. |
| `handoff-finding-gate-stale-pid` | `pass` | Regression for fixed Finding F4: a crashed relay leaves `daemon.json`, `WithRoutingRelayGate` takes `daemon.lock` and clears it, and a concurrent `Stop`/`relayPID` never signals the crashed PID. |
| `handoff-record-lost-claims` | `pass` | `daemon.json` is lost under a pre-routing relay and under the routing relay that replaces it: hooks withhold claims from the first and write them for the second. |
| `handoff-record-lost-gate` | `pass` | `daemon.json` is lost under a routing relay while `WithRoutingRelayGate` stops it: the relay writes the record back, so `stopAndLock` finds its PID. |

Vacuity breaks in `breaks.tsv` prove each guarded invariant/property fails on its own mirrored break:
- `noRelayLock` -> `fail:NoSplitBrain`
- `gateSkipsLock` -> `fail:RoutingGateExclusive`
- `noSettleCheck`, `noRequestedPidCheck`, `gateKeepsStaleRunFile`, `ensureSignalsAnyRelay` -> `fail:NoWrongPIDSignaled`
- `noRoutingLock`, `lostRecordReadsAsRouting` -> `fail:ClaimsMatchRelay`
- `noRecordRestore` -> `fail:Deadlock`
- `noFollowOnSupersede`, `staleFollowerBlocks`, `noServiceRestartOnReplaced`, `noAfterRelaySpawn`, `afterRelaySpawnFrom` -> `fail:NoOrphanedHandoff`
- `noSrvCloseOnTimeout`, `noGraceCancel`, `updaterBlockingSend` -> `fail:Deadlock`
- `noStopChanWake` -> `fail:SleepingSenderExitsBeforeGrace`
- `cancelBeforeOpenWait` -> `fail:NoPostEngineExport`
- `quiesceDropsRegularHold` -> `fail:NoNonPolicyHoldDroppedByUpdate`
- `noReplacedCheck` -> `fail:SelfUpdateNoClobber`

## Run it

From the repo root (once wired into `tests/formal/run.sh`, or inside a Boat `--type large` sandbox):

```sh
tests/formal/run.sh daemon-handoff              # all configs and vacuity breaks
tests/formal/run.sh daemon-handoff configs      # expect.tsv only
tests/formal/run.sh daemon-handoff breaks       # breaks.tsv only
tests/formal/run.sh daemon-handoff one handoff-finding-ensure-wrong-pid
```

Total runtime across all 10 configs and 21 vacuity breaks is ~1.8 minutes on a `large` Boat sandbox (8 vCPU, 16 GB RAM).

## Bounds and assumptions

- **Processes and PIDs:** `MaxProcs` is 1–5 depending on config, with monotonic deterministic PID allocation (each PID spawns at most once; OS PID reuse after `SIGKILL` is represented by checking whether `relayPID` ever returns a crashed relay's stale PID).
- **Timers abstracted without a global clock:** `lockSettle` (25 ms) is modeled as letting a newly locked relay clear stale `daemon.json` (`run.go:91`) before `settle()` completes (unless `Break = "noSettleCheck"`). The gate's own removal (`lifecycle.go:216`) is modeled as part of taking `daemon.lock`; the real gap is microseconds, and `relayPID` would need both of its reads, 25 ms apart, to land in it. Follower wait timeout (`replacedMaxWait + followSlack` = 2 m 30 s) can fire whenever the follower's target is no longer the lock holder, entered 12 h `updatePauseWait`, or was never asked to step aside (e.g. clobbered `ReplaceFile`). In Go every supersede that finds a follower waiting extends its wait to at least `replacedMaxWait + followSlack` after the ask (`follow.go:56-66`); the model retargets only when the relay the hook read still holds `daemon.lock`, so it allows more follower timeouts than the Go code, never fewer. A follower cannot time out while `WithRoutingRelayGate` holds `daemon.lock`: the model assumes the gate's `PurgeOldOutbox` and `fn()` (writing routing state in `terma setup` or the server-key migration) finish within the follower's 2 m 30 s wait. `RelayAfterUpdateSpawn` compares the running relay's version with `diskBinaryVer`, while `RespawnFrom` compares it with the release the exiting relay installed (`res.Installed`, through `selfupdate.Newer`); the two agree because the F3 config allows no external install between the update and `afterRelay` (`EnableExtUpdate = FALSE`) and every modeled build is a release. `Grace` (5 s) fires after `close(r.stopping)` once sleeping senders have woken on `<-r.stopping` (unless `Break = "noStopChanWake"`).
- **Shutdown detail split:** Multi-process handoff configs collapse shutdown to the LIFO `os.Remove(RunFile)` -> `unlock()` defer sequence to explore full cross-process interleavings cleanly; `handoff-shutdown-update` expands the full 8-step shutdown (`ln.Close` -> `<-served` -> `accepted.await` -> `srv.Shutdown`/`srv.Close` -> `open.Wait` -> `cancel` -> `<-engine` -> `workers.Wait`) with 2 HTTP connections (`fresh`, `inflight`, `idle_keepalive`), 1 bounded incoming export, regular + policy-wait held parts, 3 outbox senders (`idle`, `keyless`, `backoff`/`posting`), `Updater.Run`, and an external binary installer.
- **Left out:** `ErrorFile` (`RetryAfter = 1m`) backoff in `SpawnFrom`, Windows named-pipe/file-locking quirks (`flock_windows.go`), `serviceRunsThis == false` pre-routing service loops, `launchctl`/`systemctl` external exit-code quirks, `PolicyRefresher` HTTP refresh internals, `sweepHookState` filesystem sweeps, `selfupdate` Homebrew tap refresh / `Soaking` / `Attempt.landed` timestamp math, and `StopHeartbeat` (`exitBeatWait = 3s`) after `Run` returns.

## Real bug or modeling error?

1. Read the counterexample trace (via `statechart` with `handoff-view.mjs`, or `bash ./run.sh one <config>` inside a Boat sandbox) and match each action against the code map above.
2. If a step cannot occur in the Go code, fix `DaemonHandoff.tla` rather than weakening an invariant.
3. If every step matches the Go code, replay it with a focused `go test` in `internal/relay/daemon/` before treating it as confirmed, keep the failing config with a sibling must-pass twin, and report it.
4. A `MISMATCH` where a break or finding config passes means the model lost reach to check that guard.

## Keeping it in step

When covered Go code changes, update the matching actions and code map in `DaemonHandoff.tla` and this README, add a vacuity break for any new guard, rerun the full suite in a `large` Boat sandbox, and advance the sync commit above only once every config and break reports `OK`.
