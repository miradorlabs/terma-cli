# Formal verification

Unit tests check the cases someone thought to write. These checks cover concurrency, isolation, pacing, retry, recovery, and shutdown invariants that break only on rare interleavings: seven TLA+ areas checked with TLC, paired with Go property and fuzz tests on privacy-critical pure logic. Each folder's README says what it proves, which code it covers, its expected results, and its confirmed findings.

| Area | Tool | What it checks |
|---|---|---|
| [`history-upload`](history-upload/README.md) | TLA+ | `internal/history` concurrent upload workers, shared 429 gate, preflight-first pacing, policy change during 429, offline holds, the final recheck before each POST, and bounded parallel discovery scan with `scan_cache` hits and cancel/drain |
| [`history-queue`](history-queue/README.md) | TLA+ | `internal/history` parent-before-child upload queue barrier, `settled[]` accounting, per-session crash/resume commits with hash-chain chunk checkpoints and the background strike cooldown, `APIHoldingsChecker` shared 429 gate with batch `POST` and `404` fallback, and foreground-preempts-background `upload.intent`/`upload.lock` handoff (`HistoryPreempt`) |
| [`oauth-refresh`](oauth-refresh/README.md) | TLA+ | Multi-process OAuth refresh token rotation, `RefreshInDoubtSince`/`RefreshBudget`/`sendGuard`, `SIGN_IN_RETIRED`, and `user-credentials.json` + OS keychain dual-write consistency |
| [`relay-fencing`](relay-fencing/README.md) | TLA+ | Live relay account-switch fencing (including ABA `Generation`), `cutoff` drops, hold/pinned queues, outbox `sender.loop`, policy narrowing, and project deselection / `OrgAccessLost` |
| [`spool-routing`](spool-routing/README.md) | TLA+ | Concurrent hook spool appends, routed multi-parcel flush with `revalidate`/`PartialDelivery`/`ackBatch`, and `setup` vs daemon `refreshProject` routing-state CAS |
| [`daemon-handoff`](daemon-handoff/README.md) | TLA+ | Relay daemon singleton locking, supersede/`--follow` handoff, `WithRoutingRelayGate`, self-update quiesce, PID signaling, and graceful shutdown |
| [`session-manifests`](session-manifests/README.md) | TLA+ | Lockless `.delta` fallback in `Touch`, `.owner` hard-link/`O_EXCL` claims, account isolation across `Consume`/`Merge`/`Prune`/`Retire`, and `Park`/`Unpark`/`Take` |

Code-level property and fuzz tests run directly against the real Go code via `go test` and `go test -fuzz`:
- Content withholding & canary-secret redaction: `internal/relay/content_property_test.go`, `internal/delivery/content_property_test.go`
- Entry grammar, wildcard soundness, and `Router.Route` / `Router.Recheck` coherence: `internal/routing/routing_property_test.go`
- Connect journal rollback & user-edit preservation: `internal/harness/connect_journal_property_test.go`
- Commit trailer idempotence, round-trip, and injection resistance: `internal/trailer/trailer_property_test.go`
- History chunking conservation, byte cap, and `historical` stamping: `internal/history/chunk_property_test.go`
- Cross-harness history conformance for every registered `HistorySource` (content policy canaries, attribute classification, model-call uniqueness, whole-session routing, path admission, files touched, forks, subagents, multi-cwd): `internal/history/conformance_test.go` with drivers in `internal/history/conformance_drivers_*_test.go` and `internal/history/conformance_opencode_*_test.go`
- History streaming fold safety, fork prefixes, parallel tool batches, and parser properties and fuzzers: `internal/agents/claude/history_property_test.go`, `internal/agents/copilot/history_property_test.go`, `internal/agents/antigravity/history_property_test.go`, plus `internal/agents/{antigravity,copilot,grok,muse,opencode,pi}/history_fuzz_test.go`
- Live-vs-history equivalence: `internal/agents/antigravity/history_equivalence_test.go`, `internal/history/muse_equivalence_test.go`

Agents reach these through the `formal-verification` skill in `.claude/skills/formal-verification/SKILL.md`, whose description names the Go files that should trigger a rerun.

## Run

From the repo root:

```sh
tests/formal/run.sh <area> [args...]   # one area; args go to the area's script
tests/formal/run.sh all                # every TLA+ area (in parallel on Boat)
```

- **Boat or local.** With `boat` on `PATH`, each area runs in its own throwaway Boat sandbox (`boat run --no-env`, deleted when the run ends) that installs OpenJDK 21 itself. Without `boat`, the area runs on this machine. `--boat` / `--local` (or `FORMAL_RUNNER=boat|local`) override the choice.
- **Local prerequisites.** Java 11+; `tla2tools.jar` v1.7.4 is downloaded once to `~/.cache/tla` and checked against its sha256. The scripts work on Linux and macOS bash 3.2.
- **Sizes and timeouts.** Every area uses a `large` Boat sandbox by default (`FORMAL_BOAT_TYPE` to change it). Locally TLC uses 75% of RAM unless `TLC_XMX` is set. `TLC_TIMEOUT` caps each TLC run in seconds.
- **Time** on Boat (`large`), including sandbox startup and Java install: individual areas take roughly 1 to 2.5 minutes across all configs and vacuity breaks, and `all` runs them concurrently.

The models are hand-written abstractions of the Go code. Each area README maps every action to the exact file and line it represents, and confirmed findings are replayed against the real Go code with a focused `go test`.

Exit 0 means every config and vacuity break matched its expected verdict. A config expected to fail is either a documented finding on `main` (paired with a sibling must-pass twin) or a regression check reproducing a historical bug; the area's README lists each one.

On Boat, TLC's logs stay inside the throwaway sandbox. To inspect a counterexample trace in full, run `tests/formal/run.sh --local <area> one <config>` inside a kept Boat sandbox (or locally where Java 11+ is installed); failing configs finish in about a second.

## When a check fails

Follow the area README's "Real bug or modeling error?" section: replay the counterexample step by step against the Go files and lines it cites. A step the Go code cannot take means the model is wrong; fix the model. Otherwise it is a real bug: replay it against real Go code, keep the failing config with a sibling must-pass twin, and report it. Never weaken an invariant to make a config pass.
