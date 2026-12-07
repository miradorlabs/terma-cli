# Verify relay daemon locking, handoff, routing gate, and graceful shutdown (TLA+)

One TLA+ model (`DaemonHandoff.tla`) covering the relay daemon's singleton locking, supersede / `--follow` handoff, `WithRoutingRelayGate` / `EnsureRoutingRelay`, service supervision (`Supervise` / launchd / systemd), self-update quiesce (`Updater.Run`, `selfupdate.auto`, `Quiesce`, `QuiesceDroppingPolicyWaits`), and graceful shutdown (`ln.Close` -> `<-served` -> `accepted.await` -> `srv.Shutdown`/`srv.Close` -> `open.Wait` -> `cancel` -> `<-engine` with sleeping/keyless/backoff/posting outbox senders -> `workers.Wait`).

Why TLA+ / TLC: daemon handoff and shutdown coordinate independent OS processes, file locks (`daemon.lock`, `follow.lock`, `service-wait.lock`, `update/run.lock`), signal/file messages (`SIGTERM`, `daemon.json`, `replace`, `stop`), and concurrent goroutines (HTTP connections, held parts, outbox senders, self-updater). Failures occur only on narrow cross-process and goroutine interleavings that unit tests rarely schedule.

Sync commit: `8ee9054a53fc6cac3600c91f9182f1578252b69f` plus the Finding F4 fix (`runUnderRelayGate` removes `daemon.json`).

## Properties checked

| Property | Plain meaning | Harm if broken |
|---|---|---|
| `NoSplitBrain` | Never two active relays holding listeners/outbox simultaneously. | Port conflicts, duplicate/corrupted outbox reads, and double delivery. |
| `RoutingGateExclusive` | While `WithRoutingRelayGate` runs `PurgeOldOutbox` and `fn()`, no pre-routing or routing relay is active or can start, and the gate holds `daemon.lock`. | A live relay writes or drains outbox files concurrently with routing-state migration or `PurgeOldOutbox`. |
| `NoOrphanedHandoff` (liveness) | Whenever a live relay stops due to `stopReplaced` or `stopUpdated`/`stopUpdatedByAnother` while setup is still present, either the service supervisor or a `--follow` / `afterRelay` replacement starts cleanly — telemetry is never left permanently dead. | Silent loss of all local OTLP telemetry after an upgrade or hook supersede until another command happens to respawn the relay. |
| `NoWrongPIDSignaled` | `Stop`, `stopAndLock`, `EnsureRoutingRelay`, `StopFile`, and `ReplaceFile` PID matching never signal a stale crashed PID or a freshly restarted newer/routing relay. | Killing an unrelated process (if a crashed PID was recycled) or killing the brand-new routing-capable relay that just replaced an older one. |
| `NoNonPolicyHoldDroppedByUpdate` | Self-update `Quiesce` / `QuiesceDroppingPolicyWaits` never exits while non-policy held parts remain (`heldRegular > 0`) or HTTP exports are in flight. | Self-update drops unclaimed trace/session spans that still had time to be claimed. |
| `NoPostEngineExport` | `open.Wait()` finishes closing every accepted HTTP connection before `cancel()` stops `r.Run(engineCtx)`. | In-flight HTTP export calls `r.hold()` or `r.sender()` (`r.wg.Add(1)`) concurrently with `dropHeldAtExit()` / `r.wg.Wait()`. |
| `SelfUpdateNoClobber` | `selfupdate.auto` / `Apply` never overwrites a binary already replaced on disk by another install (`c.Replaced(exe)`). | Relay self-update downgrades or clobbers a concurrent `terma update` or package-manager upgrade. |
| `SleepingSenderExitsBeforeGrace` | Idle, keyless, and backoff-sleeping outbox senders wake immediately on `close(r.stopping)` without waiting out the 5 s `Grace` timer. | Every relay restart stalls for the full `Grace` window whenever any route is idle, keyless, or retrying. |
| `GracefulShutdownTerminates` (liveness) + deadlock check | Under `LiveSpec`, shutdown with active `fresh`/`inflight`/`idle_keepalive` HTTP connections, held parts (regular + policy-wait), sleeping/keyless/backoff/posting outbox senders, and `Updater.Run` always terminates cleanly with zero deadlock. | Hung relay daemon holding `daemon.lock` and blocking restarts or service stop. |

## Code map

| Model action / state | Go code (`8ee9054a` + F4 fix) |
|---|---|
| `lockHolder`, `followLockHolder`, `serviceWaitHolder` | `internal/relay/daemon/layout.go:17,23-24,52-58`, `internal/flock/flock_unix.go:70-85` (`LockFile`, `FollowLockFile`, `ServiceWaitFile`, `Running`) |
| `runFile`, `replaceFile`, `stopFile` | `internal/relay/daemon/layout.go:21-22,27`, `internal/relay/daemon/run.go:134-138,264-289,358-367` |
| `RelayInitCheck` | `internal/relay/daemon/run.go:64-93`, `internal/relay/daemon/lock.go:23-37` (service token pre-check, `FollowLockFile` acquire, `ServiceWaitFile` mark, `TryLock(LockFile)`) |
| `RelayWaitAcquireLock` | `internal/relay/daemon/lock.go:32-44`, `internal/relay/daemon/run.go:94-95` (poll `LockFile`, release `FollowLockFile` / `ServiceWaitFile`) |
| `RelayFollowTimeout` / `RelayWaitSigterm` | `internal/relay/daemon/run.go:85,99-101`, `internal/relay/daemon/lock.go:12-14,39-40` (`replacedMaxWait + followSlack` timeout and `ctx.Done()`) |
| `RelayClearStaleRunFile` | `internal/relay/daemon/run.go:104-128` (`os.Remove(RunFile)`, `Token`, `listen`, `relay.New`) |
| `RelayWriteRunFile` | `internal/relay/daemon/run.go:134-138` (`WriteFileAtomicNoSync(RunFile, RunInfo{..., Routing: true})`) |
| `RelayWatchSetupGone` / `Sigterm` / `StopFile` / `ReplaceFile` | `internal/relay/daemon/run.go:302-333,358-367` (`watch`, `requested`) |
| `RelayWatchReceiveUpdate` / `UpdateQuiesce` / `ReplaceExit` / `ServeFailed` | `internal/relay/daemon/run.go:314-347`, `internal/relay/run.go:135-170` (`Quiesce`, `QuiesceDroppingPolicyWaits`, `Holding`) |
| `RelayFastUnlinkRunFile` / `RelayUnlockAndExit` | `internal/relay/daemon/run.go:60-62,103,138,210` (`Result.Restart()`, LIFO defers `os.Remove(RunFile)` then `unlock()`) |
| `RelayAfterUpdateSpawn` | `internal/cli/relay_run.go:108-127` (`afterRelay`: `update --refresh` then `spawnRelay` / `SpawnFrom` when `!res.Service`) |
| `HookStart` / `HookTryLock` / `HookSupersedeRead` / `HookSupersedeAct` | `internal/relay/daemon/lifecycle.go:81-123,239-254` (`SpawnFrom`, `supersede`, `serviceWaiting`, `follow`) |
| `SupervisorStartChild` / `SupervisorObserveExit` | `internal/relay/daemon/supervise.go:19-71`, `internal/cli/relay_supervise.go:53-70`, `internal/relay/service/launchd.go:36`, `internal/relay/service/systemd.go:18` |
| `StopStart` / `StopPidRead` / `StopPidSettle` / `StopSendSignal` / `StopWaitFinish` | `internal/relay/daemon/lifecycle.go:25-77` (`Stop`, `relayPID`, `settle`, `recordedPID`) |
| `GateStart` / `GateEnsure*` | `internal/relay/daemon/lifecycle.go:129-155,220-237` (`EnsureRoutingRelay`, `preRoutingGone`, `awaitPreRoutingGone`) |
| `GateTryLock` / `GateStopAndLock*` / `GateFinishAndUnlock` / `GateRestartRelay` | `internal/relay/daemon/lifecycle.go:157-218` (`WithRoutingRelayGate`, `runUnderRelayGate` with `os.Remove(RunFile)` at line 195, `stopAndLock`) |
| `ShutCloseListener` / `ShutAwaitFresh` | `internal/relay/daemon/run.go:179-183`, `internal/relay/daemon/accept.go:18-71` (`ln.Close`, `<-served`, `accepted.await`) |
| `ShutHttpTimeout` / `ShutOpenDone` / `Http*` | `internal/relay/daemon/run.go:142-156,184-190`, `internal/relay/relay.go:202-229` (`srv.Shutdown`, `srv.Close`, `open.Wait`, `r.refusing`, `cancel()`) |
| `EngineShutdownStart` / `EngineGraceTimeout` / `EngineFinish` | `internal/relay/run.go:27-41` (`r.sweep`, `r.dropHeldAtExit`, `close(r.stopping)`, `r.wg.Wait`, `Grace` -> `r.cancelSend`) |
| `SenderWakeOnStop` / `SenderCheckExit` / `SenderStartPost` / `SenderPostFinish` / `SenderCancelOnSendCtx` | `internal/relay/forward.go:106-261`, `internal/relay/projectsender.go:158-277` (`sender.loop`, `sleep`, `<-stop`, `<-ctx.Done()`) |
| `ShutEngineDone` / `ShutWorkersDone` | `internal/relay/daemon/run.go:191-192` (`<-engine`, `workers.Wait`) |
| `UpdaterAcquireLock` / `UpdaterFinishApply` / `UpdaterSendPass` / `UpdaterExitOnCancel` / `ExtInstallReplaceBinary` | `internal/relay/daemon/update.go:28-69`, `internal/cli/relay_run.go:136-154`, `internal/selfupdate/auto.go:12-18,50-143`, `internal/selfupdate/attempt.go:22-79`, `internal/selfupdate/selfupdate.go:223-229` |

## Confirmed findings on `main` (`c4832d89`)

Four real concurrency bugs were found by TLC on unmodified `main` (`c4832d89`) and confirmed by focused replays against the real Go code in `internal/relay/daemon`. F1–F3 are still open: each failing config stays in `expect.tsv` paired with a sibling must-pass twin. F4 is fixed: its config now passes and a vacuity break puts the bug back.

### Finding F1 (`handoff-finding-ensure-wrong-pid`, `fail:NoWrongPIDSignaled`) — `EnsureRoutingRelay` kills a freshly restarted routing-capable relay

- **Where:** `internal/relay/daemon/lifecycle.go:138-145` (`EnsureRoutingRelay`) and `lifecycle.go:55-65` (`relayPID`).
- **What happens:** After `Supersede` asks a pre-routing relay (`Routing: false`) to step aside, `awaitPreRoutingGone(dir, GateStopWait)` can time out just as the pre-routing relay exits and the new routing-capable relay (`Routing: true`) takes `daemon.lock` and writes `daemon.json`. Line 141 then calls `relayPID(dir)` **without re-checking `preRoutingGone(dir)` or `info.Routing`**, receives the brand-new routing relay's PID, and sends it `SIGTERM` at line 143. When called standalone (e.g. `cli/refresh.go:25`) on a hook/`--follow` relay, `SIGTERM` produces `stopAsked` (`Restart() == false`), killing the new relay permanently.
- **Must-pass twin:** `handoff-twin-ensure-recheck` (`FixEnsureRoutingRecheck = TRUE`: re-check `preRoutingGone(dir)` / `!info.Routing` before signaling).
- **Real-code replay (confirmed in 0.064 s):**
  Running `EnsureRoutingRelay(stateDir, "2.0.0")` with `GateStopWait = 0`, a pre-routing `RunInfo{PID: 999999, Version: "0.9.0", Routing: false}` while holding `daemon.lock`, and a concurrent goroutine swapping `daemon.json` to `RunInfo{PID: victim.Process.Pid, Version: "2.0.0", Routing: true}` 60 µs after `follow()` runs:
  ```text
  === RUN   TestFormalReproF1_EnsureRoutingRelayKillsFreshRoutingRelay
      formal_findings_repro_test.go:61: REPRO F1 CONFIRMED on attempt 13 (delay=60µs): EnsureRoutingRelay returned <nil> and KILLED fresh routing relay pid=2319978 with SIGTERM
  --- PASS: TestFormalReproF1_EnsureRoutingRelayKillsFreshRoutingRelay (0.06s)
  ```

### Finding F2 (`handoff-finding-stale-follow-orphan`, `fail:NoOrphanedHandoff`) — Stale `--follow` holding `FollowLockFile` blocks a newer supersede and orphans a hook relay

- **Where:** `internal/relay/daemon/lifecycle.go:108-123, 246-253` (`supersede`, `follow`), `internal/relay/daemon/run.go:78-102, 331, 345-347`, `internal/relay/daemon/lock.go:12-49`.
- **What happens:** A `--follow` process `F0` holds `follow.lock` for up to `replacedMaxWait + followSlack` (2 m 30 s) even after a different relay `A1` takes `daemon.lock` (for example because another `Spawn` beat `F0` during the 25 ms `followPoll` gap, or because two concurrent `follow()` calls both saw `follow.lock` free before either child acquired it at `run.go:80`). When a newer hook later supersedes `A1`, `supersede` writes `ReplaceFile = A1.PID` and calls `follow()`, which sees `follow.lock` busy and returns without spawning a new follower. While `A1` waits out `replacedMaxWait` holding spans, `F0`'s earlier deadline expires and `F0` exits. `A1` then exits with `stopReplaced` (`Service == false`, so `afterRelay` does not respawn it) and telemetry is left permanently dead. (Even when `A1` is not holding spans, `F0` takes over running the older binary version instead of the superseding version.)
- **Must-pass twin:** `handoff-twin-follow-handoff` (`FixFollowHandoff = TRUE`: stale followers whose target is no longer the lock holder exit `AlreadyRunning` instead of holding `follow.lock`, and superseding the current lock holder refreshes/retargets any waiting follower).
- **Real-code replay (confirmed in 36.00 s using real `followSlack = 30s` and `replacedMaxWait = 3s`):**
  Starting hook relay `A1` (v1.2.0) holding 5 sessionless spans (`postSessionlessSpans`), starting real `--follow` runner `F0` (v1.2.0) holding `follow.lock`, waiting 31 s, then calling `Spawn(stateDir, "1.3.0")`:
  ```text
  === RUN   TestFormalReproF2_StaleFollowBlocksNewerSupersedeAndOrphansHandoff
      formal_findings_repro_test.go:130: REPRO F2 CONFIRMED: A1 exited Replaced=true Service=false, stale F0 timed out (AlreadyRunning=false), newer supersede spawned 0 followers, Running(dir)=false
  --- PASS: TestFormalReproF2_StaleFollowBlocksNewerSupersedeAndOrphansHandoff (36.00s)
  ```

### Finding F3 (`handoff-finding-update-gate-orphan`, `fail:NoOrphanedHandoff`) — Self-updated hook relay handoff lost to concurrent `WithRoutingRelayGate`

- **Where:** `internal/cli/relay_run.go:108-119` (`afterRelay`), `internal/relay/daemon/lifecycle.go:81-96, 108-123, 157-197` (`SpawnFrom`, `supersede`, `WithRoutingRelayGate`).
- **What happens:** Two interleavings leave telemetry permanently dead after a hook-launched (`Service == false`) relay exits on `stopUpdated` / `stopUpdatedByAnother` (removing `daemon.json` and unlocking `daemon.lock` before `afterRelay` runs):
  - **F3a:** While `afterRelay` runs `terma update --refresh`, `WithRoutingRelayGate` checks `stoppedRelay := Running(dir)` (`false`) and acquires `daemon.lock` (writing no `daemon.json`). `afterRelay` then calls `SpawnFrom`: `TryLock(LockFile)` returns `IsBusy`, `supersede` sees `RunningRelay(dir) == false` and does not call `follow()`, and `SpawnFrom` returns. `WithRoutingRelayGate` finishes `fn()`, unlocks `daemon.lock`, sees `stoppedRelay == false`, and does not call `restartRelay`.
  - **F3b (surfaced by TLC):** Even if `afterRelay`'s `SpawnFrom` acquires and releases `daemon.lock` (`lifecycle.go:83-90`) *before* `WithRoutingRelayGate` locks it, `SpawnFrom` launches a non-`--follow` child (`poll = 0`). If `WithRoutingRelayGate` (with `stoppedRelay == false`) grabs `daemon.lock` before that child reaches `daemon.Run`, the child sees `IsBusy` and exits `AlreadyRunning = true`; the gate later unlocks without calling `restartRelay`.
- **Must-pass twin:** `handoff-twin-update-gate-handoff` (`FixUpdateGateHandoff = TRUE`: `afterRelay` spawns the updated hook relay with `--follow` so it waits cleanly across any concurrent `WithRoutingRelayGate`).
- **Real-code replay (confirmed in 0.00 s):**
  Running a real hook relay with `Updater: installsAtOnce()` until `res.Updated == true`, then running `WithRoutingRelayGate(stateDir, "1.3.0", fn)` whose `fn` invokes `SpawnFrom("/nonexistent/terma", stateDir, r.res.Installed)`:
  ```text
  === RUN   TestFormalReproF3_StopUpdatedHandoffLostToRoutingRelayGate
      formal_findings_repro_test.go:171: REPRO F3 CONFIRMED: hook relay exited Updated=true Installed=1.3.0, afterRelay SpawnFrom hit busy gate lock with no RunFile, gate finished with restarts=0 followCalls=0 Running(dir)=false
  --- PASS: TestFormalReproF3_StopUpdatedHandoffLostToRoutingRelayGate (0.00s)
  ```

### Finding F4 (`handoff-finding-gate-stale-pid`, fixed) — `WithRoutingRelayGate` did not clear stale `daemon.json`, letting `Stop` / `relayPID` signal a dead/recycled PID

- **Where:** `internal/relay/daemon/lifecycle.go:170-197` (`WithRoutingRelayGate`, `runUnderRelayGate`), `lifecycle.go:55-65` (`relayPID`), compared with `internal/relay/daemon/run.go:104`.
- **What happens:** Unlike `daemon.Run` (`run.go:104`, which removes stale `daemon.json` right after acquiring `daemon.lock` so `relayPID`'s 25 ms `settle()` rejects stale records), `WithRoutingRelayGate` acquires `daemon.lock` and holds it across `PurgeOldOutbox` and `fn()` without removing a stale `daemon.json` left by a crashed (`SIGKILL`) relay. Any concurrent `Stop(dir)` (or `stopAndLock` / `EnsureRoutingRelay`) runs `relayPID(dir)`: `Running(dir)` is `true` and `recordedPID(dir)` remains unchanged across the entire 25 ms `settle()`, so `relayPID(dir)` returns the stale crashed PID and `Stop(dir)` sends `SIGTERM` to it (killing an unrelated process if the OS recycled that PID).
- **Fix:** `runUnderRelayGate` (`lifecycle.go:195`) removes `RunFile` as soon as the gate holds `LockFile`, on both the `TryLock` and the `stopAndLock` path. The model clears `runFile` in `GateTryLock` / `GateStopAndLockTry`, so `handoff-finding-gate-stale-pid` now passes `NoWrongPIDSignaled`, and the `gateKeepsStaleRunFile` break in `breaks.tsv` restores the old behavior and fails it. The must-pass twin `handoff-twin-gate-clear-runfile` matched the fixed config exactly and was removed.
- **Go regression test:** `TestWithRoutingRelayGateClearsADeadRelaysRecord` in `internal/relay/daemon/lifecycle_routing_test.go`.
- **Real-code replay on `c4832d89` (confirmed in 0.10 s):**
  Writing a stale `daemon.json` naming a live unrelated child process (`supervisedChild("wait")`), confirming `relayPID(dir) == 0` when unlocked, then entering `WithRoutingRelayGate` and calling `relayPID(dir)` + `Stop(dir)` while the gate holds `daemon.lock`:
  ```text
  === RUN   TestFormalReproF4_WithRoutingRelayGatePreservesStaleRunFileAndSignalsDeadPID
      formal_findings_repro_test.go:214: REPRO F4 CONFIRMED: stale daemon.json survived WithRoutingRelayGate lock acquisition; relayPID(dir) returned 2314627 across 25ms settle() and Stop(dir) KILLED unrelated process pid=2314627
  --- PASS: TestFormalReproF4_WithRoutingRelayGatePreservesStaleRunFileAndSignalsDeadPID (0.10s)
  ```

### Additional model observation (non-orphan): stale `ReplaceFile` overwrite

During modeling of `handoff-twin-follow-handoff`, TLC also showed that because `supersede` (`lifecycle.go:110-119`) reads `RunningRelay(dir)` and later blindly overwrites `ReplaceFile` with `running.PID`, a slow earlier hook that observed Relay 1 can overwrite `ReplaceFile` with `1` right after a newer hook wrote `2` for Relay 2. Relay 2 then reads `1`, deletes `ReplaceFile`, and ignores it, staying on the older version while the newer follower waits out its 2 m 30 s timeout. Telemetry stays alive (so `NoOrphanedHandoff` holds), but the version upgrade is deferred until another hook runs.

## Expected verdicts

`expect.tsv` lists every config and its expected verdict; `breaks.tsv` lists the 15 per-rule vacuity checks.

| Config | Expect | Purpose |
|---|---|---|
| `handoff-safety-core` | `pass` | Multi-process safety (`NoSplitBrain`, `RoutingGateExclusive`, `NoWrongPIDSignaled`, deadlock-freedom) across pre-routing relay, `WithRoutingRelayGate`, `Stop(dir)`, supersede/`--follow`, SIGKILL crash + `settle()`, and setup removal (with the F1 fix enabled). |
| `handoff-chart-small` | `pass` | Chart-sized (`<= 500` states, 262 distinct states) pre-routing supersede + `WithRoutingRelayGate` config for clean `statechart` visualization. |
| `handoff-liveness-service` | `pass` (`NoOrphanedHandoff`) | `LiveSpec` service-supervised lifecycle: hook-to-waiting-service handoff (`ServiceWaitFile` suppresses `--follow`), `stopReplaced` supervisor restart, and `stopUpdated` supervisor restart. |
| `handoff-shutdown-update` | `pass` (`GracefulShutdownTerminates`) | `LiveSpec` full graceful shutdown + self-update: `fresh`/`inflight`/`idle_keepalive` HTTP conns, regular + policy-wait holds, `Quiesce`/`QuiesceDroppingPolicyWaits`, sleeping/keyless/backoff/posting outbox senders, `Updater.Run`, external binary replacement, `Stop`, `stopServeFailed`, and `stopSetupGone`. |
| `handoff-finding-ensure-wrong-pid` | `fail:NoWrongPIDSignaled` | Confirmed Finding F1 on `main`: `EnsureRoutingRelay` signals a freshly restarted routing relay. |
| `handoff-twin-ensure-recheck` | `pass` | Sibling must-pass twin for F1 (`FixEnsureRoutingRecheck = TRUE`). |
| `handoff-finding-stale-follow-orphan` | `fail:NoOrphanedHandoff` | Confirmed Finding F2 on `main`: stale `--follow` holding `follow.lock` blocks a newer supersede and orphans a `stopReplaced` hook relay. |
| `handoff-twin-follow-handoff` | `pass` (`NoOrphanedHandoff`) | Sibling must-pass twin for F2 (`FixFollowHandoff = TRUE`). |
| `handoff-finding-update-gate-orphan` | `fail:NoOrphanedHandoff` | Confirmed Finding F3 on `main`: `stopUpdated` hook relay handoff lost to concurrent `WithRoutingRelayGate`. |
| `handoff-twin-update-gate-handoff` | `pass` (`NoOrphanedHandoff`) | Sibling must-pass twin for F3 (`FixUpdateGateHandoff = TRUE`). |
| `handoff-finding-gate-stale-pid` | `pass` | Regression for fixed Finding F4: a crashed relay leaves `daemon.json`, `WithRoutingRelayGate` takes `daemon.lock` and clears it, and a concurrent `Stop`/`relayPID` never signals the crashed PID. |

Vacuity breaks in `breaks.tsv` prove each guarded invariant/property fails on its own mirrored break:
- `noRelayLock` -> `fail:NoSplitBrain`
- `gateSkipsLock` -> `fail:RoutingGateExclusive`
- `noSettleCheck`, `noRequestedPidCheck`, `gateKeepsStaleRunFile` -> `fail:NoWrongPIDSignaled`
- `noFollowOnSupersede`, `noServiceRestartOnReplaced`, `noAfterRelaySpawn` -> `fail:NoOrphanedHandoff`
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

Total runtime across all 11 configs and 15 vacuity breaks is ~1.8 minutes on a `large` Boat sandbox (8 vCPU, 16 GB RAM).

## Bounds and assumptions

- **Processes and PIDs:** `MaxProcs` is 1–5 depending on config, with monotonic deterministic PID allocation (each PID spawns at most once; OS PID reuse after `SIGKILL` is represented by checking whether `relayPID` ever returns a crashed relay's stale PID).
- **Timers abstracted without a global clock:** `lockSettle` (25 ms) is modeled as letting a newly locked relay clear stale `daemon.json` (`run.go:104`) before `settle()` completes (unless `Break = "noSettleCheck"`). The gate's own removal (`lifecycle.go:195`) is modeled as part of taking `daemon.lock`; the real gap is microseconds, and `relayPID` would need both of its reads, 25 ms apart, to land in it. Follower wait timeout (`replacedMaxWait + followSlack` = 2 m 30 s) can fire whenever the follower's target is no longer the lock holder, entered 12 h `updatePauseWait`, or was never asked to step aside (e.g. clobbered `ReplaceFile`). `Grace` (5 s) fires after `close(r.stopping)` once sleeping senders have woken on `<-r.stopping` (unless `Break = "noStopChanWake"`).
- **Shutdown detail split:** Multi-process handoff configs collapse shutdown to the LIFO `os.Remove(RunFile)` -> `unlock()` defer sequence to explore full cross-process interleavings cleanly; `handoff-shutdown-update` expands the full 8-step shutdown (`ln.Close` -> `<-served` -> `accepted.await` -> `srv.Shutdown`/`srv.Close` -> `open.Wait` -> `cancel` -> `<-engine` -> `workers.Wait`) with 2 HTTP connections (`fresh`, `inflight`, `idle_keepalive`), 1 bounded incoming export, regular + policy-wait held parts, 3 outbox senders (`idle`, `keyless`, `backoff`/`posting`), `Updater.Run`, and an external binary installer.
- **Left out:** `ErrorFile` (`RetryAfter = 1m`) backoff in `SpawnFrom`, Windows named-pipe/file-locking quirks (`flock_windows.go`), `serviceRunsThis == false` pre-routing service loops, `launchctl`/`systemctl` external exit-code quirks, `PolicyRefresher` HTTP refresh internals, `sweepHookState` filesystem sweeps, `selfupdate` Homebrew tap refresh / `Soaking` / `Attempt.landed` timestamp math, and `StopHeartbeat` (`exitBeatWait = 3s`) after `Run` returns.

## Real bug or modeling error?

1. Read the counterexample trace (via `statechart` with `handoff-view.mjs`, or `bash ./run.sh one <config>` inside a Boat sandbox) and match each action against the code map above.
2. If a step cannot occur in the Go code, fix `DaemonHandoff.tla` rather than weakening an invariant.
3. If every step matches the Go code, replay it with a focused `go test` in `internal/relay/daemon/` before treating it as confirmed, keep the failing config with a sibling must-pass twin, and report it.
4. A `MISMATCH` where a break or finding config passes means the model lost reach to check that guard.

## Keeping it in step

When covered Go code changes, update the matching actions and code map in `DaemonHandoff.tla` and this README, add a vacuity break for any new guard, rerun the full suite in a `large` Boat sandbox, and advance the sync commit above only once every config and break reports `OK`. Once any open finding (F1–F3) is fixed in product code, flip its config to a regression break or verify its must-pass twin replaces it, as F4 did.
