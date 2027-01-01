# Verify session manifests, .owner claims, delta fallback, retire, and parking (TLA+)

One TLA+ model (`SessionManifests.tla`) covering concurrent hook processes updating session manifests, lockless `.delta` fallback, `.owner` hard-link / `O_EXCL` claiming, `Consume`, `Merge`, `Prune`/`Retire`, and event/loss parking (`Park`/`Unpark`/`Take`) in `internal/session/` and `internal/flock/`.

Why TLA+ / TLC: every failure mode in `internal/session/` depends on multi-process interleavings of `flock` lock timeouts (`!held`), `.owner` file creation/deletion, `.delta` writes and folds, directory retirement, and parked log draining that unit tests only sample on selected schedules.

Sync commit: `3be0da73cdabf05fcbbfd40dd25e6708f740c4ea` (2026-12-09).

## Properties checked

| Property | Plain meaning | Harm if broken |
|---|---|---|
| `StrictAccountIsolation` | Account B can never fold its files into a session owned by Account A, overwrite `.owner`, leave a manifest/owner mismatch on disk, or `Merge` across accounts — even when `Touch` misses the flock (`!held`) and writes a `.delta` file concurrently with `Touch`, `Consume`, `Merge`, `Prune`, or `claim`. | Cross-account file attribution or leakage: one account's edited files are reported or merged under another account's lane. |
| `NoLostTouchedFile` | A file recorded by a succeeding fresh `Touch` (locked or lockless `.delta`) remains visible in `Manifests()` / `load()` (or its `Merge` target) unless explicitly removed by `Consume`. | Silently lost commit attribution for AI-edited files. |
| `NoRetireClobberingLiveWrite` | `Retire` (which unlinks `store.lock` and removes `s.dir`) racing with `create()`, `Touch`, `Park`, or `Consume` never breaks `store.lock` mutual exclusion (`LockMutualExclusion`), never deletes a directory holding live writes, and never causes a live `Park` (after `create()` succeeded) to fail with `ENOENT`. | Two concurrent locked writers corrupt manifests, or a live hook write fails/drops when an empty old store retires. |
| `NoLostParkedData` | Concurrent `Park` (locked `<name>.jsonl` or lockless `<name>~<hex>.jsonl`) racing with `Unpark` or `Take` (including callback errors) never silently loses parked events or losses. | Silently dropped hook events or loss counters while sandboxed or spool-blocked. |
| `OperationsTerminate` (liveness) + deadlock check | Under `LiveSpec`, `claim`'s 8-retry loop (`emptyOwnerWait` / `ErrExist`), `create`'s 3-retry loop, and all concurrent hook operations terminate cleanly without deadlock or livelock. | Hung agent hook process stalling the editor or CLI. |

## Code map

| Model action / state | Go code (`3be0da73`) |
|---|---|
| `StartOp` | `internal/session/session.go:222` (`Touch`), `572` (`Consume`), `595` (`Merge`), `656` (`Prune`), `668` (`Retire`), `696` (`Park`), `723` (`Unpark`), `754` (`Take`) |
| `CreateMkdir` / `CreateCheckMissing` | `internal/session/session.go:187-198` (`create`: 3-attempt `os.MkdirAll` + `acquire()` + `!s.missing()`) |
| `FlockOpen` / `FlockAcquire` / `FlockTimeout` / `LockGonePC` | `internal/session/session.go:200-220` (`acquire`, `lockOrBusy`, `unlessGone`; `Consume` and `Merge` return `ErrBusy` wrapping the lock error on a timeout, and `nil` when the lock open hit `ENOENT` because `Retire` removed `s.dir`, `session.go:576-580,603-607`), `internal/flock/flock_unix.go:13-68` (`lock`, `held`, `lockOnce` with `ctx.Done()` timeout) |
| `ClaimReadOwner` / `ClaimLoad` / `ClaimLink` | `internal/session/owner.go:54-145` (`owner`, `claim` 8-retry loop + `emptyOwnerWait`, `link` hard-link `os.Link`) |
| `ClaimLinkOExclCreate` / `ClaimLinkOExclWrite` | `internal/session/owner.go:147-164` (`writeExclusive` 2-step `O_CREATE\|O_EXCL` fallback leaving a transient 0-byte `.owner` between open and write) |
| `TouchCheckOwner` / `TouchUnlockedManifest` / `TouchUnlockedWriteDelta` / `TouchAfterOwnerDone` | `internal/session/session.go:235-269,331-341,954-969` (`conflicts`, `!held` manifest check, `writeDeltaFile` through `writeFile`'s `MkdirAll` + retry-on-`ENOENT` loop, `afterOwner` recheck + delta rollback) |
| `TouchLockedLoad` / `TouchLockedWrite` | `internal/session/session.go:270-287,297-313,343-384` (`load`, `loadWithOwner`, `fold`, `writeJSON`, `removeAll(deltas)`) |
| `OwnerAdmits` / `ResolveAccount` / `ClaimedFromDeltas` | `internal/session/owner.go:23-46` (`effective`, `conflicts`, `admits`, `resolveAccount`), `internal/session/session.go:100-102,315-324` (`conflicts`, `claimed`) |
| `ConsumeLoad` / `ConsumeWrite` | `internal/session/session.go:572-593` (`Consume`: `lockOrBusy()`, `ErrBusy` on a lock failure -> `loadClaimed` -> delete files -> `writeJSON` -> `removeAll`), `session.go:386-395` (`loadClaimed`: `loadWithOwner`, returning directly when `o.claimed`, else `claim` and `load` again when the session exists) |
| `MergeLoadSrc` / `MergeLoadDst` / `MergeAfterClaim` / `MergeWriteInto` / `MergeRemoveFrom` | `internal/session/session.go:595-654` (`Merge`: `lockOrBusy()`, `ErrBusy` on a lock failure -> `load(from)` -> `loadClaimed(into)` -> `claim(into)` when `into` is empty -> account match -> `writeJSON(into)` -> `os.Remove(from)`) |
| `PruneSnapshot` / `PruneDeleteManifest` / `PruneDeleteOwner` / `PruneOwners` | `internal/session/session.go:656-666,803-838` (`Prune`, `prune`, `!s.hasDeltas`), `internal/session/owner.go:171-207` (`pruneOwners`) |
| `RetireCheckEmpty` / `RetireUnlinkLock` / `RetireUnlock` / `RetireRemoveDir` | `internal/session/session.go:668-694` (`Retire`), `internal/flock/flock.go:47-55` (`Remove`: unlink before unlock on Unix), `internal/flock/flock_unix.go:28-31` |
| `ParkWrite` | `internal/session/session.go:696-721,954-969` (`Park`: locked append to `<name>.jsonl` vs `!held` `writeFile` to `<name>~<hex>.jsonl`, which runs `MkdirAll` and the write up to 5 times while either fails with `ENOENT`) |
| `UnparkRead` / `UnparkDeliverOk` / `UnparkDeliverFail` | `internal/session/session.go:723-752` (`Unpark`: `if !held { return nil }`, read snapshot, `deliver`, `removeAll(read)`) |
| `TakeRenameAndGlob` / `TakeStepOk` / `TakeStepFail` | `internal/session/session.go:754-779` (`Take`: `if !held { return nil }`, rename open log to `<name>~<hex>.jsonl`, `take(path, id)` per file) |

## Confirmed findings on `c4832d89` (replayed against real Go code)

All four findings below were discovered on the unmodified model of `c4832d89` (`Park` writing without `MkdirAll`, `Consume` and `Merge` ignoring `!held`, and `Consume` and `Merge` folding deltas without a claim) and reproduced against the real Go code in `internal/session/` using pure public `Store` methods. All four are fixed: their finding configs now pass as safety configs, and the `consumeIgnoresHeld`, `mergeIgnoresHeld`, `consumeSkipsClaim`, `mergeSkipsClaim` and `parkSkipsMkdir` breaks bring them back.

### Finding F1a (fixed) — `Consume` ignored `!held` lock timeout and clobbered a concurrent locked `Touch` (`NoLostTouchedFile`)

- **Code:** `s.lock()` discarded `held`, and `Consume` called `defer s.lock()()`.
- **Config:** was `manifests-finding-unlocked-consume-loss` (`fail:NoLostTouchedFile`, 11-step counterexample). Now `manifests-safety-consume-held` passes on the real Go code, and the `consumeIgnoresHeld` break fails with `NoLostTouchedFile`.
- **Fix:** `Consume` calls `acquire()` and returns `ErrBusy` without reading or writing anything when `held` is false (`session.go:501-505`). Its callers (`hookrun/commit.go`, `agents/codex/expected.go`) log the error and go on; the files stay in the manifest. `internal/session/lock_held_unix_test.go` replays the trace below.
- **Plain-English trace:**
  1. Session `s1` starts with `seed.go`.
  2. Hook 1 calls `Touch(s1, ["fresh.go"])` and acquires `store.lock`.
  3. Hook 2 calls `Consume(s1, ["seed.go"])`; `s.lock()` times out waiting on `store.lock` (`held == false`) and returns a no-op unlock without stopping `Consume`.
  4. Hook 2 loads `s1.json` (`{seed.go}`), removes `seed.go` in memory (`{}`), and pauses before `writeJSON`.
  5. Hook 1 finishes locked `Touch`: loads `{seed.go}`, folds `fresh.go`, writes `s1.json = {seed.go, fresh.go}`, unlocks, and returns `nil`.
  6. Hook 2 runs `writeJSON(s1.json, {})`, silently wiping `fresh.go`.
- **Note:** Under the same root cause, an unlocked `Consume` racing `Prune` + Account B `Touch` can also overwrite Account B's newly claimed `s1.json` with Account A's stale manifest while `s1.owner = "B"`, violating `StrictAccountIsolation`.

### Finding F1b (fixed) — `Merge` ignored `!held` lock timeout and deleted a concurrent locked `Touch`'s file (`NoLostTouchedFile`)

- **Code:** `s.lock()` discarded `held`, and `Merge` called `defer s.lock()()`.
- **Config:** was `manifests-finding-unlocked-merge-loss` (`fail:NoLostTouchedFile`, 17-step counterexample). Now `manifests-safety-merge-held` passes on the real Go code, and the `mergeIgnoresHeld` break fails with `NoLostTouchedFile`.
- **Fix:** `Merge` calls `acquire()` and returns `ErrBusy` without reading or writing anything when `held` is false (`session.go:528-532`). Its caller (`agents/cursor/subagent.go`) logs the error and goes on; the child's files stay in the child's manifest. `internal/session/lock_held_unix_test.go` replays the trace below.
- **Plain-English trace:**
  1. Source session `s1` starts with `seed.go`.
  2. Hook 1 calls `Touch(s1, ["fresh.go"])` and acquires `store.lock`.
  3. Hook 2 calls `Merge("s1", s2)`; `s.lock()` times out (`held == false`) and proceeds unlocked.
  4. Hook 2 loads `s1` (`{seed.go}`), claims `s2`, and writes `s2.json = {seed.go}`.
  5. Hook 1 completes locked `Touch(s1, ["fresh.go"])`, writing `s1.json = {seed.go, fresh.go}` and returning `nil`.
  6. Hook 2 runs `os.Remove(s.manifestPath("s1"))`, deleting `s1.json` along with `fresh.go`. Neither `s1` nor `s2` retains `fresh.go`.

### Finding F2 (fixed) — Even when `Consume` holds `store.lock`, folding an ownerless `.delta` + `claim()` TOCTOU flips Account A's files to Account B (`StrictAccountIsolation`)

- **Code:** `internal/session/session.go:490-500` (`Consume` folds deltas into `s1.json` without claiming/verifying `.owner`; `Merge` has the same gap on `into` when `dst != nil` at `session.go:517-551`), `internal/session/owner.go:95-103` (`claim` loads session state then links `.owner` after an `f.Sync()` window at `owner.go:132`), and `internal/session/owner.go:41-46` (`resolveAccount` lets `.owner` unconditionally override `manifest.Account`).
- **Config:** was `manifests-finding-consume-claim-isolation` (`fail:StrictAccountIsolation` and `NoLostTouchedFile`, 25-step counterexample). Now `manifests-safety-consume-claim-fixed` (`Consume`) and `manifests-safety-merge-claim-fixed` (`Merge` into an aged session) pass on the real Go code, and the `consumeSkipsClaim` and `mergeSkipsClaim` breaks fail with `StrictAccountIsolation`.
- **Fix:** `Consume` and `Merge` load the session through `loadClaimed` (`session.go:361-370`). When the session exists, it claims `.owner` and loads again before anything is written, so `.owner` names the account of the files being folded. A racing `claim()` that saw no session then fails to link, reads `.owner` = A and returns A, so the other account's `Touch` returns `ErrAccountConflict`. `internal/session/fold_owner_test.go` replays the trace below for both `Consume` and `Merge`.
- **Plain-English trace:**
  1. Aged session `s1` belongs to Account A (`s1.json` old, `s1.owner = "A"`).
  2. `Prune` acquires `store.lock`; Account A's `Touch(s1, ["secret-a.go"])` times out (`!held`), reads `s1.owner = "A"`, passes `s.manifest(s1)`, and pauses before `writeDeltaFile`.
  3. `Prune` deletes old `s1.json` and `s1.owner` (`!hasDeltas`), then unlocks.
  4. Account B's `Touch(s1, ["b.go"])` enters `claim(s1)`: sees `s1.owner` missing and `s.load(s1) == nil`, picks `account = "B"`, and enters `s.link(s1, "B")` (pausing during temp-file `f.Sync()` before `os.Link`).
  5. Account A writes `s1~hex.delta` (`Account: "A", Files: {"secret-a.go"}`), pausing before `afterOwner`.
  6. **Locked** `Consume(s1, ["unrelated.go"])` acquires `store.lock`, loads `s1~hex.delta`, writes `s1.json = {Account: "A", Files: {"secret-a.go"}}` (leaving `s1.owner` missing!), removes `s1~hex.delta`, and unlocks.
  7. Account B finishes `os.Link(tmp, s1.owner)` -> creates `s1.owner = "B"` on top of Account A's `s1.json`.
  8. Account A runs `afterOwner := claim(s1)` -> sees `"B" != "A"` -> tries `os.Remove(deltaPath)` (already folded and deleted by `Consume`) -> returns `ErrAccountConflict`, while `secret-a.go` remains permanently inside `s1.json` under `s1.owner = "B"`.
  9. `Manifests()` / `Accounts()` call `o.resolveAccount(true, "A", nil)` -> report `secret-a.go` under Account **B**. A subsequent locked `Touch(s1, ["b-added.go"])` by Account B succeeds (`conflicts("B", "B") == false`) and writes `s1.json = {Account: "B", Files: {"secret-a.go", "b-added.go"}}`.

### Finding F3 (fixed) — Unlocked `Park` racing `Retire` failed with `ENOENT` after `create()` succeeded (`NoRetireClobberingLiveWrite`)

- **Code:** `create` returns `(noop, held=false, nil)` when `acquire` times out while `!s.missing()`, `Retire` unlinks `store.lock` and removes `s.dir`, and `Park` `!held` called `config.WriteFileAtomicNoSync` directly, without `writeJSON`'s `os.MkdirAll` retry loop.
- **Config:** was `manifests-finding-park-retire-enoent` (`fail:NoRetireClobberingLiveWrite`, 17-step counterexample). Now `manifests-safety-park-retire` (which adds a `Consume` worker) and `manifests-safety-retire-fixed` pass on the real Go code, and the `parkSkipsMkdir` break fails both with `NoRetireClobberingLiveWrite`.
- **Fix:** the `!held` `Park` writes through `writeFile` (`session.go:892-907`), the helper behind `writeJSON`: it runs `os.MkdirAll` and the write up to 5 times while either fails with `ENOENT`. The old loop retried only when `s.dir` was still missing after the failed write, so a second writer that recreated `s.dir` in between made it return `ENOENT` anyway; the Go stress test below failed 18 of 20 runs with that loop. `Consume` and `Merge` now wrap the lock error in `ErrBusy` and return `nil` when the lock open hit `ENOENT` because `Retire` removed `s.dir`. `internal/session/park_retire_unix_test.go` replays the trace below deterministically (`TestAParkThatMissesTheLockSurvivesARetire`) and races real `Retire`, `Park` and `Touch` calls (`TestWritesRacingRetireAreAllKept`), then reads every parked line back through `Unpark` or `Take`. `TestANestedWriteRetriesWhenRetireRemovesItsParents` removes a delta's parents between `MkdirAll` creating them and the child `mkdir`, which failed with `ENOENT` before `writeFile` retried `MkdirAll` errors too.
- **Plain-English trace:**
  1. Empty store has an old `store.lock`; `Retire` acquires `store.lock` and passes `ReadDir` (sees only `store.lock`).
  2. `Park("events", line)` calls `s.create()`: `MkdirAll` succeeds, `acquire()` times out (`held == false`), `!s.missing()` is `true`, so `create()` returns `(noop, false, nil)`.
  3. `Retire` executes `flock.Remove` and `os.Remove(s.dir)`, deleting `s.dir`.
  4. `Park` (`!held`) calls `config.WriteFileAtomicNoSync(filepath.Join(s.dir, "events~hex.jsonl"), ...)` without `os.MkdirAll` and fails with `ENOENT` (causing `hookrun/lanes.go:45,199` to drop the parked event or loss record).

### Real Go replay proof (`TERMA_ENV=dev go test -v -count=1 ./internal/session/ -run TestReproF`)

All four findings were replayed against unmodified `internal/session/session.go` and `internal/session/owner.go` at `c4832d89` using a temporary test in `internal/session/`. The F1a and F1b replays now live in `internal/session/lock_held_unix_test.go`, the F2 replay in `internal/session/fold_owner_test.go`, and the F3 replay in `internal/session/park_retire_unix_test.go`:

```go
func TestReproF1aUnlockedConsumeLosesTouchedFile(t *testing.T) {
	now := time.Now()
	sess := Session{ID: "s1", Tool: "codex"}
	for round := range 200 {
		dir := t.TempDir()
		steady := bound(Open(dir), "aaaaaaaaaaaaaaaa")
		steady.lockWait = time.Minute
		hasty := bound(Open(dir), "aaaaaaaaaaaaaaaa")
		hasty.lockWait = time.Nanosecond
		if err := steady.Touch(sess, []string{"seed.go"}, now); err != nil {
			t.Fatal(err)
		}
		fresh := fmt.Sprintf("fresh-%d.go", round)
		var wg sync.WaitGroup
		wg.Go(func() { _ = steady.Touch(sess, []string{fresh}, now.Add(time.Second)) })
		wg.Go(func() { _ = hasty.Consume(sess.Key(), []string{"seed.go"}) })
		wg.Wait()
		ms, err := steady.Manifests()
		if err != nil {
			t.Fatal(err)
		}
		if len(ms) != 1 || ms[0].Files[fresh].IsZero() {
			t.Fatalf("CONFIRMED F1a on round %d: locked Touch(%s) succeeded, then unlocked Consume lost it; manifests=%+v", round, fresh, ms)
		}
	}
}
```

Observed output across all four repro tests (`1.779s` total):

```text
=== RUN   TestReproF1aUnlockedConsumeLosesTouchedFile
    formal_findings_repro_test.go:49: CONFIRMED F1a on round 8: locked Touch(fresh-8.go) succeeded, then unlocked Consume lost it; manifests=[{SessionID:s1 Tool:codex ToolVersion: StartedAt:2026-12-04 20:54:51.060356685 +0000 UTC UpdatedAt:2026-12-04 20:54:51.060356685 +0000 UTC Files:map[] Account:aaaaaaaaaaaaaaaa}]
--- FAIL: TestReproF1aUnlockedConsumeLosesTouchedFile (0.03s)
=== RUN   TestReproF1bUnlockedMergeLosesTouchedFile
    formal_findings_repro_test.go:95: CONFIRMED F1b on round 0: locked Touch(fresh-0.go) succeeded, then unlocked Merge lost it; manifests=[{SessionID:parent Tool:cursor ToolVersion: StartedAt:2026-12-04 20:54:52.08557727 +0000 UTC UpdatedAt:2026-12-04 20:54:52.08557727 +0000 UTC Files:map[seed.go:2026-12-04 20:54:51.08557727 +0000 UTC] Account:aaaaaaaaaaaaaaaa}]
--- FAIL: TestReproF1bUnlockedMergeLosesTouchedFile (0.01s)
=== RUN   TestReproF2LockedConsumeAndClaimTOCTOUFlipsAccount
    formal_findings_repro_test.go:161: CONFIRMED F2 on round 56: owner={account:bbbbbbbbbbbbbbbb claimed:true} manifest={SessionID:s1 Tool:codex ToolVersion: StartedAt:2026-12-04 20:54:51.090693016 +0000 UTC UpdatedAt:2026-12-04 20:54:51.090693016 +0000 UTC Files:map[secret-a.go:2026-12-04 20:54:51.090693016 +0000 UTC] Account:bbbbbbbbbbbbbbbb}; subsequent B Touch err=<nil> manifests=[{SessionID:s1 Tool:codex ToolVersion: StartedAt:2026-12-04 20:54:51.090693016 +0000 UTC UpdatedAt:2026-12-04 20:54:52.090693016 +0000 UTC Files:map[b-added.go:2026-12-04 20:54:52.090693016 +0000 UTC secret-a.go:2026-12-04 20:54:51.090693016 +0000 UTC] Account:bbbbbbbbbbbbbbbb}]
--- FAIL: TestReproF2LockedConsumeAndClaimTOCTOUFlipsAccount (1.42s)
=== RUN   TestReproF3UnlockedParkRacingRetireHitsENOENT
    formal_findings_repro_test.go:202: CONFIRMED F3 on round 262 (lockWait=63µs): Park returned ENOENT while racing Retire: create temp file: open .../store/.tmp-994089365: no such file or directory
--- FAIL: TestReproF3UnlockedParkRacingRetireHitsENOENT (0.33s)
FAIL	github.com/miradorlabs/terma-cli/internal/session	1.779s
```

## Expected verdicts

`expect.tsv` lists every config and its expected verdict; `breaks.tsv` lists the per-rule vacuity checks.

| Config | Expect | Purpose |
|---|---|---|
| `manifests-accounts-isolation` | `pass` | Real Go code: 3 workers (Account A `Touch`, Account B `Touch`, `Prune`) with `!held` delta fallback, `afterOwner` recheck, and 2-step `O_EXCL` empty `.owner` fallback. Proves `StrictAccountIsolation`, `NoLostTouchedFile`, and `LockMutualExclusion`. |
| `manifests-safety-consume-merge-fixed` | `pass` | Real Go code: 3 workers across 2 sessions (`s1`, `s2`) and 2 accounts (`A`, `B`) running `Touch` (locked & `!held`) and `Merge` (same-account & cross-account). |
| `manifests-safety-consume-claim-fixed` | `pass` | Real Go code for F2 (fixed): 4 workers (`Prune`, A `Touch`, A `Consume`, B `Touch`) on aged `s1`. Proves `Consume` claiming `.owner` before it folds a delta closes F2. Break `consumeSkipsClaim` fails. |
| `manifests-safety-merge-claim-fixed` | `pass` | Real Go code for F2 in `Merge`: 4 workers (`Prune`, A `Touch` on aged `s2`, A `Merge(s1 -> s2)`, B `Touch` on `s2`). Proves `Merge` claiming `into`'s `.owner` before it folds a delta closes F2. Break `mergeSkipsClaim` fails. |
| `manifests-safety-consume-held` | `pass` | Real Go code for F1a (fixed): a locked A `Touch(s1)` races an A `Consume(s1)` whose lock times out. Proves `Consume` returning `ErrBusy` on `!held` keeps the touched file. Break `consumeIgnoresHeld` fails. |
| `manifests-safety-merge-held` | `pass` | Real Go code for F1b (fixed): a locked A `Touch(s1)` races an A `Merge(s1 -> s2)` whose lock times out. Proves `Merge` returning `ErrBusy` on `!held` keeps the touched file. Break `mergeIgnoresHeld` fails. |
| `manifests-safety-retire-fixed` | `pass` | Real Go code: 3 workers (`Retire` + 2 `Touch`/`Park` workers) with full 2-step Unix `flock` open/lock/`held` + `os.Remove(lockFile)` + `unlock` + `os.Remove(s.dir)`. Break `parkSkipsMkdir` fails. |
| `manifests-safety-park-retire` | `pass` | Real Go code for F3 (fixed): `Retire`, a `Park` whose lock times out, and a `Consume` on an empty old store. Proves the `!held` `Park` recreating `s.dir` keeps the record while a `Consume` runs alongside. `Consume` reaching `LockGonePC` after the `rmdir` is reachable (14 steps), but no invariant checks its return value. Break `parkSkipsMkdir` fails. |
| `manifests-safety-parking` | `pass` | Real Go code: 3 workers running concurrent `Park` (locked & `!held`), `Unpark`, and `Take` with callback failures enabled (`AllowDeliverFail = TRUE`). Proves `NoLostParkedData` and `LockMutualExclusion`. |
| `manifests-liveness` | `pass` (`OperationsTerminate`) | Real Go code under `LiveSpec`: 3 workers across 2 accounts and 2 sessions, exercising `O_EXCL` empty `.owner` fallback on `s1` and a permanently empty `.owner` hitting `claim`'s exact 8-retry cap (`MaxClaimRetries = 8`) on `s2`. |
| `manifests-chart` | `pass` (`OperationsTerminate`) | Real Go code, chart-sized (`<= 500` states, 279 states): 2 competing accounts racing `Touch` with `!held` fallback and `.owner` claiming, used for full-graph `statechart` rendering. |

Per-rule vacuity breaks in `breaks.tsv` verify every guarded property and active guard fails when removed from its passing base config: `overwriteOwner`, `noAdmitsFilter`, `noTouchOwnerCheck`, `noAfterOwnerCheck`, `noMergeAccountCheck`, `consumeSkipsClaim`, `mergeSkipsClaim`, `consumeIgnoresHeld`, `mergeIgnoresHeld`, `removeAllCurrentDeltas`, `noFlockHeldCheck`, `retireRemoveAll`, `retireUnlocksBeforeUnlink`, `parkSkipsMkdir`, `unparkIgnoresHeld`, `unparkRemovesAllCurrent`, `unparkRemovesOnFail`, `takeRemovesOnFail`, `claimInfiniteRetry`, and `noUnlockOnConflict`.

## Run it

From the repo root (via offload where it is installed):

```sh
tests/formal/run.sh session-manifests              # all configs and vacuity breaks
tests/formal/run.sh session-manifests configs      # expect.tsv only
tests/formal/run.sh session-manifests breaks       # breaks.tsv only
tests/formal/run.sh session-manifests one manifests-safety-merge-claim-fixed
```

## Bounds and assumptions

- **Lock polling:** `lockOnce` waits through `lockWait.pause` in `internal/flock/flock.go`. The model covers acquisition and context expiry with `FlockAcquire` and `FlockTimeout`. Polls while another process holds the lock change no modeled state. Session hooks have a 250 ms wait budget, so they never need the slower polling interval.
- **Concurrency & domains:** 2–4 concurrent hook processes across 2 bound accounts (`A` and `B`), 1–2 sessions (`s1`, `s2`), 1 operation per worker per trace, 1 distinct touched/parked file per worker plus seeded old/fresh/parked records. `MaxClaimRetries` is 8 in `manifests-liveness` (exact Go bound) and 2–3 in multi-op safety configs; `MaxCreateRetries` is 3 in `manifests-safety-retire-fixed`, `manifests-liveness`, and `manifests-safety-park-retire` (exact Go bound).
- **Unix flock semantics:** Models `internal/flock/flock_unix.go` (inode-level exclusive `flock`, `held()` `os.SameFile` verification, and Unix `Remove` unlinking `store.lock` before unlocking). In configs without `Retire`, `store.lock` is never unlinked so open+lock collapses into one step; in `Retire` configs, open and lock are split to expose the unlinked-inode race.
- **Transient 0-byte `.owner` under `O_EXCL`:** `writeExclusive` (`owner.go:147-164`) creates a 0-byte `.owner` before `f.Write`. `NoLostTouchedFile` treats that mid-syscall state (`claim_oexcl_write`) as transient while verifying the file remains persisted on disk; once `writeExclusive` completes, the file must be readable in `EffectiveFiles`. Note that a concurrent `Manifests()` call during that microsecond would temporarily skip the session (fail-closed) until `f.Write` finishes.
- **`writeFile` retries:** an unlocked `Park` or `Touch` delta write recreates `s.dir` and writes in one step (`dirExists' = TRUE`). The Go loop runs `MkdirAll` and the write up to 5 times while either fails with `ENOENT`. A delta sits three folders deep: `Retire` removes the tool folder, `manifests` and `s.dir` bottom-up, and `Sweep`'s `os.Remove` of an empty workspace folder (`internal/hooks/hookrun/state.go:106`) removes `s.dir` once more, so one cleanup pass can cost up to four attempts. Both remove only folders that hold nothing but an old `store.lock` or nothing at all. Right after an `rmdir`, Linux can still resolve the removed folder by path for a moment (`stat` succeeds, `mkdir` inside it fails with `ENOENT`), so on a heavily loaded host one removal can cost more than one attempt; a scratch stress run under `-race` failed all 5 attempts in about 1 round in 10,000.
- **`LockGonePC` is atomic:** the model sends `Consume` and `Merge` to `done_ok` when the lock open finds no `s.dir`. Go checks `s.missing()` afterwards, so if a `Park` or `Touch` recreates `s.dir` in that gap, Go returns `ErrBusy` wrapping `ENOENT` instead. Neither outcome writes anything, so no invariant depends on it.
- **Left out:** Windows `LockFileEx` (`internal/flock/flock_windows.go`, which unlocks before deleting the lock file and has no `held()` check), unbound legacy stores (`s.account == ""`), `SetActive` / `ClearActive` (`session.json`), torn/corrupt JSON manifest pruning (`readTool` `tornIDs`), `removeTemps`, `rand.Read` 64-bit hex suffix collisions, partial short `write(2)` of the 18-byte `.owner` JSON string, and filesystem permission (`EACCES`) / disk-full (`ENOSPC`) errors.

## Real bug or modeling error?

1. Inspect the counterexample trace (via `statechart` with `manifests-view.mjs`, or `tests/formal/run.sh --local session-manifests one <config>` inside a kept offload machine) and match each step against the code map above.
2. If a step cannot occur in the Go code, fix `SessionManifests.tla` rather than weakening an invariant.
3. If every step matches the Go code, replay it with a focused `go test` in `internal/session/` (using `TERMA_ENV=dev` and no Go comments) before treating it as confirmed, keep the failing config with a sibling must-pass twin, and report it.
4. A `MISMATCH` where a break or finding config passes means the model lost reach to check that guard (or a confirmed finding was fixed — in which case promote the finding config and update `expect.tsv`).

## Keeping it in step

When covered Go code in `internal/session/` or `internal/flock/` changes, update matching actions and the code map, add a vacuity break for any new guard, rerun `tests/formal/run.sh session-manifests`, and advance the sync commit above only once every config and break reports `OK`. The `maintain-formal-verification-skill` skill describes the routine.
