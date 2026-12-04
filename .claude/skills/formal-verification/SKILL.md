---
name: formal-verification
description: Run the formal checks in tests/formal (TLA+ models checked with TLC for historical session upload transport, shared 429 gate, preflight-first byte pacing, policy change cancellation, and bounded parallel discovery scan), in a Boat sandbox when boat is installed, or locally. Use when asked to run formal checks or TLC, or when a diff touches internal/history/transport.go, internal/history/pacer.go, internal/history/retry_wait.go, internal/history/session_queue.go, internal/history/session_upload.go, internal/history/recheck.go, internal/history/discover_scan.go, or the discovery loop in internal/history/uploader.go.
---

# Formal verification

The TLA+ specs, configs, runner scripts, and documentation live in `tests/formal/`. Read `tests/formal/README.md` for runner options and `tests/formal/history-upload/README.md` for the code map, expected verdicts, known findings, bounds, and sync commit before changing a model or the Go code it covers.

## Which area a diff touches

| A diff touches | Area |
|---|---|
| `internal/history/transport.go` (`RoutePacer.Send`), `internal/history/pacer.go` (`RoutePacer.reserve`, `release`, `pauseGate`), `internal/history/retry_wait.go` (`classifyHTTPResponse`, `throttleTracker`), `internal/history/session_queue.go` (`sessionQueue.pool`, `record`, `UploadWorkers`), `internal/history/session_upload.go` (`beforeAttempt` closure), `internal/history/recheck.go` (`recheckRouteProject`, `routingPoliciesMatch`), `internal/history/discover_scan.go` (`scanHistoryFiles`, `scanHistoryFile`, `fileScans.get`, `fileScans.stop`, `discoverWindow`), `internal/history/uploader.go` (`discoverAndPlan` scan/merge loop) | `history-upload` |

Each README's code map names the exact functions and lines. A change that does not alter modeled control flow, locking, pacing, gating, cancellation, or windowing needs no rerun; state why in the PR.

## Run

Run TLC in a `--type large` Boat sandbox rather than on a worker VM. From the repo root:

```sh
tests/formal/run.sh history-upload              # all configs and vacuity breaks
tests/formal/run.sh history-upload configs      # configs only
tests/formal/run.sh history-upload breaks       # vacuity breaks only
tests/formal/run.sh history-upload one <config> # one config with full TLC output
tests/formal/run.sh all                         # every formal area
```

With `boat` on `PATH`, `tests/formal/run.sh` runs each area in a throwaway `--type large` Boat sandbox (`--no-env`, deleted when the run finishes); pass `--local` only inside an existing Boat sandbox or on a developer workstation with Java 11+.

Exit 0 means every config and vacuity break matched its expected verdict. A config expected to fail is a documented finding on `main` or a historical regression check: never flip its expectation or weaken an invariant to make a run pass.

## Inspect and visualize results

Inspect and visualize TLC results and shortest bug paths with the `statechart` skill, using `tests/formal/history-upload/transport-view.mjs` for `HistoryUploadTransport.tla` and `tests/formal/history-upload/discovery-view.mjs` for `HistoryDiscoveryScan.tla`. Keep `statechart` runs to small or failing configs; rely on multi-worker TLC counts from `tests/formal/run.sh` for the large 4-worker state spaces.

## Tell a real bug from a modeling error

1. Read the counterexample trace (via `statechart` or `tests/formal/run.sh --local history-upload one <config>` inside a Boat sandbox) and walk every step against the Go file and line listed in `tests/formal/history-upload/README.md`.
2. If a trace takes a transition the Go code cannot take (wrong lock scope, missing check, merged steps that execute separately), the model is wrong: fix the `.tla` action and rerun.
3. If every step matches the Go code, replay the trace against the real Go code with a focused `go test` in `internal/history/` before calling it confirmed. Keep the failing config in `expect.tsv`, pair it with a sibling must-pass twin, and report the confirmed finding.
4. If a vacuity break in `breaks.tsv` or a historical bug config starts passing (`MISMATCH`), the model lost reach to check that guard; fix the bounds or switches before trusting any `pass`.
5. If a documented finding config starts passing after a product fix, verify the fix in the Go code and replay the scenario with a focused `go test` in `internal/history/` first, then update its expectation in `expect.tsv` and update `tests/formal/history-upload/README.md`.

## Keep the sync commit honest

When covered Go code changes, update the matching TLA+ actions and code map, add a vacuity break for any new guard, rerun `tests/formal/run.sh history-upload`, verify every config and break reports `OK`, and advance the `Sync commit` in `tests/formal/history-upload/README.md` only after confirming full alignment.
