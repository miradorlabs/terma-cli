---
name: formal-verification
description: Run the formal checks in tests/formal (TLA+ models checked with TLC for history upload transport/discovery, history queue/holdings, OAuth refresh rotation/keychain dual-write, relay account fencing/outbox, spool flush/routing-state CAS, daemon handoff/self-update, and session manifest deltas/ownership) plus Go property/fuzz checks, in offload jobs when offload is installed, or locally. Use when asked to run formal checks or TLC, or when a diff touches internal/history/, internal/account/api/refresh.go, internal/account/api/token*.go, internal/account/auth/{store,tx,keychain}.go, internal/relay/, internal/relay/daemon/, internal/selfupdate/auto.go, internal/spool/, internal/delivery/, internal/routing/, internal/cli/{relay_signin,setup_commit,setup_projects}.go, internal/session/, internal/harness/connect_journal.go, internal/trailer/trailer.go, internal/agents/*/history*.go, internal/agents/codex/spawn.go, internal/agents/antigravity/transcript*.go, internal/agents/muse/{parser,tools}.go, or internal/agents/builtin/builtin.go.
---

# Formal verification

The TLA+ specs, configs, runner scripts, and documentation live in `tests/formal/`. Read `tests/formal/README.md` for runner options and the matching area's `README.md` for the code map, expected verdicts, confirmed findings, bounds, and sync commit before changing a model or the Go code it covers.

## Which area a diff touches

| A diff touches | Area / checks |
|---|---|
| `internal/history/{transport,transport_config,transport_post,paced_reader,sleep_detect,pacer,retry_wait,session_upload,recheck,discover_plan,discover_scan,scan_cache,scan_cache_store,worktree,waves,uploader,route,route_stop,holdings_filter,holdings_retry,holdings_batch}.go`, `internal/account/api/client.go`, `internal/cli/{history_account,history_retry,history_upload_supervised,history_supervised_outcome}.go` | `history-upload` |
| `internal/history/{session_queue,session_upload,parents,state,state_preload,plan,waves,uploader,upload_options,progress_writer,store,checkpoint,holdings,holdings_batch,holdings_retry,retry_wait,transport_config,pacer}.go`, `internal/history/backfillmeta/`, `internal/relay/daemon/{backfill,backfill_stats}.go`, `internal/cli/{history_control,history_retry,history_upload_supervised,history_supervised_outcome,relay_backfill}.go` | `history-queue` |
| `internal/account/api/{refresh,token,token_post,client}.go`, `internal/account/auth/{store,tx,keychain}.go` | `oauth-refresh` |
| `internal/relay/{relay,lane,hold,route,projects,projectsender,forward,send}.go`, `internal/relay/daemon/{projects,projectprofiles}.go`, `internal/cli/relay_signin.go` | `relay-fencing` |
| `internal/spool/{spool,flush,turn}.go`, `internal/delivery/{delivery,routed,routed_admit}.go`, `internal/routing/{state,store}.go`, `internal/cli/{setup_commit,setup_projects,spool}.go`, `internal/relay/daemon/projectrefresh.go` | `spool-routing` |
| `internal/relay/daemon/{lifecycle,run,lock,supervise,update}.go`, `internal/relay/run.go`, `internal/selfupdate/auto.go`, `internal/cli/relay_run.go` | `daemon-handoff` |
| `internal/session/{session,owner}.go`, `internal/flock/flock*.go` | `session-manifests` |
| `internal/relay/{content,filter,rules,messages}.go`, `internal/delivery/content.go`, `internal/config/entry.go`, `internal/routing/{route,recheck,state}.go`, `internal/harness/connect_journal.go`, `internal/trailer/trailer.go`, `internal/history/{chunk,chunk_traces,files_touched,route}.go`, `internal/agents/*/history*.go`, `internal/agents/codex/spawn.go`, `internal/agents/antigravity/transcript*.go`, `internal/agents/muse/{parser,tools}.go`, `internal/agents/builtin/builtin.go` | Go property/fuzz tests (`*_property_test.go`), history conformance and live-vs-history equivalence tests |

Each area README's code map names the exact functions and lines. A change that does not alter modeled control flow, locking, fencing, pacing, gating, cancellation, or persistence needs no rerun; state why in the PR.

## Run

Run TLC and bounded Go fuzzing in an `offload` job rather than on a worker VM. From the repo root:

```sh
tests/formal/run.sh <area>              # all configs and vacuity breaks for one area
tests/formal/run.sh <area> configs      # configs only
tests/formal/run.sh <area> breaks       # vacuity breaks only
tests/formal/run.sh <area> one <config> # one config with full TLC output
tests/formal/run.sh all                 # every TLA+ area (parallel offload jobs)
```

With `offload` on `PATH` or in `~/.fleet/bin`, `tests/formal/run.sh` runs each area in a throwaway offload job (deleted when the run finishes); pass `--local` only inside an existing offload machine or on a developer workstation with Java 11+.

Exit 0 means every config and vacuity break matched its expected verdict. A config expected to fail is a documented finding on `main` (paired with a sibling must-pass twin) or a historical regression check: never flip its expectation or weaken an invariant to make a run pass.

The history upload checks cover `14428f40a7e7429da388188e811633d6a77090be`. The history queue checks cover `cf1e0898e12b411712569f1be15cb07e6ffe5f4f`. Run the matching configuration with `tests/formal/run.sh`.

| Area and arguments | Coverage |
|---|---|
| `history-upload one requests-safety` | Codex parent eligibility, request admission and time spent on failed lookup and send attempts |
| `history-upload one worktree-safety` | Thread ownership, deleted bindings, Grok summary conflicts, durable ambiguity, upgrades, write failures and pruning |
| `history-queue one backfill-safety` | Job identity, deadlines and changing sibling readiness during throttles |
| `history-queue one outage-safety` | Separate lookup and upload counters across worker restarts, capped at five deferrals |

`history-queue one preempt-safety` covers the supervisor drain during credential renewal. Run both complete areas to check the deliberate failures too. The area READMEs describe the bounds and separate the newer code maps from the original ones.

## Run Go conformance, property, and fuzz checks

The history checks run against the real Go code. Scoped runs are quick enough for a worker VM:

```sh
TERMA_ENV=dev go test -race ./internal/history -run 'TestHistoryConformance|TestConformanceCheckersRejectViolations|TestOpenCodeConformanceV1Fork|TestMuseLiveHooksMatchHistoryPrepareSegment|TestMuseEquivalenceCheckerRejectsViolations'
TERMA_ENV=dev go test -race ./internal/agents/claude -run 'TestClaudeStreamingFoldSafetyProperty|TestClaudeInterleavingPreconditions|TestClaudeForkPrefixProperty|TestClaudeForkPrefixKnownLimits|TestClaudeFoldCheckerRejectsViolations'
TERMA_ENV=dev go test -race ./internal/agents/copilot -run 'TestCopilotStreamingFoldSafetyProperty|TestCopilotInterleavingPreconditions|TestCopilotFoldCheckerRejectsViolations'
TERMA_ENV=dev go test -race ./internal/agents/antigravity -run 'TestAntigravityParallelBatchAndAdmitProperty|TestAntigravityBatchCheckerRejectsViolations|TestAntigravityLiveVsHistoryEquivalence'
GOOS=windows go test -c ./internal/history -o /dev/null
```

Run the bounded fuzzers in an offload job (`offload run --mem 16G --cpu 8 -- '<command>'`), 30 seconds each:

```sh
TERMA_ENV=dev go test ./internal/agents/claude -run='^$' -fuzz=FuzzClaudeHistoryStreamInterleaving -fuzztime=30s
TERMA_ENV=dev go test ./internal/agents/claude -run='^$' -fuzz=FuzzClaudeForkPrefix -fuzztime=30s
TERMA_ENV=dev go test ./internal/agents/copilot -run='^$' -fuzz=FuzzCopilotStreamInterleaving -fuzztime=30s
TERMA_ENV=dev go test ./internal/agents/antigravity -run='^$' -fuzz=FuzzAntigravityParallelBatch -fuzztime=30s
```

`TestHistoryConformanceCoversAllRegisteredSources` fails when a registered `HistorySource` has no driver in `internal/history/conformance_drivers_*_test.go`. A new history source needs a driver with its signals, canaries and model-call identity before it ships. Each `*CheckerRejectsViolations` test feeds its checker broken output; it must keep passing. Never weaken a conformance check to make a run pass: a failure is a privacy, routing or data-loss finding until shown otherwise.

## Inspect and visualize results

Inspect and visualize TLC results and shortest bug paths with the `statechart` skill, using each area's `*-view.mjs` module:
- `history-upload`: `transport-view.mjs`, `discovery-view.mjs`
- `history-queue`: `queue-view.mjs`, `holdings-view.mjs`
- `oauth-refresh`: `oauth-refresh-view.mjs`, `keychain-dual-write-view.mjs`
- `relay-fencing`: `fencing-view.mjs`, `sender-view.mjs`
- `spool-routing`: `flush-view.mjs`, `cas-view.mjs`
- `daemon-handoff`: `handoff-view.mjs`
- `session-manifests`: `manifests-view.mjs`

Keep `statechart` runs to small/chart-sized or failing configs; rely on multi-worker TLC counts from `tests/formal/run.sh` for large state spaces.

## Tell a real bug from a modeling error

1. Read the counterexample trace (via `statechart` or `tests/formal/run.sh --local <area> one <config>` inside an offload machine) and walk every step against the Go file and line listed in the area's `README.md`.
2. If a trace takes a transition the Go code cannot take (wrong lock scope, missing check, merged steps that execute separately), the model is wrong: fix the `.tla` action and rerun.
3. If every step matches the Go code, replay the trace against the real Go code with a focused `go test` before calling it confirmed. Keep the failing config in `expect.tsv`, pair it with a sibling must-pass twin, and report the confirmed finding.
4. If a vacuity break in `breaks.tsv` or a historical bug config starts passing (`MISMATCH`), the model lost reach to check that guard; fix the bounds or switches before trusting any `pass`.
5. If a documented finding config starts passing after a product fix, verify the fix in the Go code and replay the scenario with a focused `go test` first, then update its expectation in `expect.tsv` and update the area's `README.md`.

## Keep the sync commit honest

When covered Go code changes, update the matching TLA+ actions and code map, add a vacuity break for any new guard, rerun `tests/formal/run.sh <area>`, verify every config and break reports `OK`, and advance the `Sync commit` in the area's `README.md` only after confirming full alignment.
