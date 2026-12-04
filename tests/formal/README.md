# Formal verification

Unit tests check the cases someone thought to write. These checks cover concurrency, pacing, retry, and shutdown invariants that break only on rare interleavings: two TLA+ models checked with TLC. Each folder's README says what it proves, which code it covers, its expected results, and its known findings.

| Area | Tool | What it checks |
|---|---|---|
| [`history-upload`](history-upload/README.md) | TLA+ | `internal/history` concurrent upload workers, shared 429 gate, preflight-first pacing, policy change during 429, and bounded parallel discovery scan with cancel/drain |

Agents reach these through the `formal-verification` skill in `.claude/skills/formal-verification/SKILL.md`, whose description names the Go files that should trigger a rerun.

## Run

From the repo root:

```sh
tests/formal/run.sh <area> [args...]   # one area; args go to the area's script
tests/formal/run.sh all                # every area
```

- **Boat or local.** With `boat` on `PATH`, each area runs in its own throwaway Boat sandbox (`boat run --no-env`, deleted when the run ends) that installs OpenJDK 21 itself. Without `boat`, the area runs on this machine. `--boat` / `--local` (or `FORMAL_RUNNER=boat|local`) override the choice.
- **Local prerequisites.** Java 11+; `tla2tools.jar` v1.7.4 is downloaded once to `~/.cache/tla` and checked against its sha256. The scripts work on Linux and macOS bash 3.2.
- **Sizes and timeouts.** `history-upload` uses a `large` Boat sandbox by default (`FORMAL_BOAT_TYPE` to change it). Locally TLC uses 75% of RAM unless `TLC_XMX` is set. `TLC_TIMEOUT` caps each TLC run in seconds.
- **Time** on Boat (`large`), including sandbox startup and Java install: `history-upload` takes about 1 to 2 minutes across all configs and vacuity breaks.

The models are hand-written abstractions of the Go code. Each area README maps every action to the exact file and line it represents, and confirmed findings are replayed against the real Go code with a focused `go test`.

Exit 0 means every config and vacuity break matched its expected verdict. A config expected to fail is either a documented finding on `main` (paired with a sibling must-pass twin) or a regression check reproducing a historical bug; the area's README lists each one.

On Boat, TLC's logs stay inside the throwaway sandbox. To inspect a counterexample trace in full, run `tests/formal/run.sh --local history-upload one <config>` inside a kept Boat sandbox (or locally where Java 11+ is installed); failing configs finish in about a second.

## When a check fails

Follow the area README's "Real bug or modeling error?" section: replay the counterexample step by step against the Go files and lines it cites. A step the Go code cannot take means the model is wrong; fix the model. Otherwise it is a real bug: replay it against real Go code, keep the failing config with a sibling must-pass twin, and report it. Never weaken an invariant to make a config pass.
