# `terma history upload --json-stream` Contract

This document specifies the machine-readable progress stream produced by `terma history upload --json-stream`, consumed by Terma Desktop.

## Invocation

```bash
terma history upload --json-stream [--since <window>] [--active-window <duration>] [--dry-run] [--retry-failed]
```

- `--json-stream` cannot be combined with `--output` / `-o` (including an empty value such as `--output=`).
- `--active-window` defaults to `1h` and accepts non-negative whole-second durations up to `36500d` (`876000h`) or `0` (disabled). Values containing a decimal point (such as `1.5h` — use `90m` instead) and non-whole-second durations (such as `500ms`) are rejected so `active_window_seconds` is always exact.
- Stdout carries **only** newline-delimited JSON objects (NDJSON), one object per line terminated by `\n`.
- Stderr carries human-readable diagnostics (such as error summaries) and must not be parsed as JSON.
- **Schema versioning:** `start.stream_version` is currently `1`. New event types, new optional fields on existing events, or new values in open string sets (`error.code`, `team_blocked.reason_code`, `session_skipped.reason`, skip-reason map keys) may be added within version `1`; readers must ignore unknown event types, unknown fields, and unrecognized string codes. If a consumer sees `stream_version > 1`, a breaking schema revision is in effect: do not rely on the version `1` event contract — send `SIGINT` to stop the process (or stop parsing subsequent events), keep draining stdout until EOF so the child exits cleanly, and surface a version-mismatch error prompting the user to update the consumer or CLI.

## Failures Before the Stream Starts

Some invocation failures happen before `history upload` runs (or inside Cobra before `--json-stream` is recognized) and therefore cannot write JSON to stdout:

- Config or state directory resolution failure at startup (for example, `HOME` unset when `TERMA_CONFIG_DIR` / `TERMA_STATE_DIR` are not set).
- Malformed boolean syntax on `--json-stream` itself (e.g. `--json-stream=maybe`).
- `--json-stream` consumed as the value of a preceding flag (e.g. `--since --json-stream`).
- `--json-stream` without an explicit value placed on the parent command (`terma history --json-stream upload`; note that `terma history --json-stream=true upload` is accepted by Cobra and reaches the uploader).
- An unknown root flag before `upload` that prevents Cobra from reaching `history upload` (note that `terma --invalid=x history upload --json-stream` does reach `history upload`'s flag-error handler and emits a JSON `error` line with `code: "failed"`), an older `terma` binary that does not recognize `--json-stream`, or `--help` (which prints help text and exits `0`).

**Consumer rule for failed starts:** If the process exits non-zero and stdout is empty (no JSON lines), the command failed before the stream started — treat the run as failed and show stderr to the user.

Errors observed once `history upload` handles `--json-stream` fall into three cases:
- **Flag/argument and environment validation errors before work begins** (unknown `upload` flags, `--invalid=x history upload --json-stream`, extra positional arguments, `--output=` / `-o`, invalid `--since` or `--active-window`, conflicting `GIT_*` environment variables) emit a single `error` line (`code: "failed"`, exit `1`) with no `start` or `summary`.
- **Pre-start operational failures** emit a single `error` line with a distinct code and exit code (`upload_running` / `4`, `not_set_up` / `5`, `signed_out` / `6`, or `failed` / `1` for other pre-start failures such as an unreadable or corrupt routing file) and no `start` or `summary`.
- **Fatal errors after `start`** (such as sign-in lost or retired mid-run, or a fatal state write error) emit `summary` followed by `error` (`signed_out` / `6` or `failed` / `1`).

## Unit of Progress ("N of M") and Byte Fields

- **The progress unit is one session-team upload.** A single transcript file whose segments route to two different teams produces **two** session-team uploads: `plan.sessions` is `2`, the upload emits `index: 1, total: 2` and `index: 2, total: 2`, and `summary.sent_sessions` is `2`.
- **Progress fraction:**
  - Before `plan` arrives there is no progress fraction (show an indeterminate state for discovery and holdings checks).
  - Once `plan` arrives, the denominator is `plan.sessions` (which can be `0`, meaning nothing is queued to upload).
  - The numerator (`completed`) is the count of session outcome events (`session_done`, `session_failed`, `session_skipped`) plus the `skipped` field of every upload-phase (`phase: "upload"`) `team_blocked` event.
  - On an unfinished run (cancellation or fatal error), outcomes will not sum to `plan.sessions`; leave the progress bar where it stopped rather than jumping to 100%.
- **Reconciliation invariant (completed, non-interrupted real upload — not `--dry-run`):** Every session-team upload counted in `plan.sessions` reaches exactly one terminal outcome:
  - one `session_done` line,
  - one `session_failed` line,
  - one `session_skipped` line, or
  - inclusion in a post-`plan` (`phase: "upload"`) `team_blocked` line's `skipped` count (including a session that triggered a route block after its `session_start`).
  - A successful `--dry-run` does not upload sessions and therefore emits `plan` (which may have `plan.sessions > 0`) followed directly by `summary`, with no session lines.
- **`source_bytes` vs `sent_bytes` (not comparable):**
  - `source_bytes` is an **estimate** derived from transcript file sizes on disk before routing, content filtering, and OTLP protobuf encoding.
  - `plan.source_bytes` deduplicates by transcript file so a transcript split across two teams is counted **once** in the top-level `plan.source_bytes` (while each team entry in `plan.teams` reports the `source_bytes` of its own sessions).
  - `session_done.sent_bytes` is the exact encoded OTLP request payload sent over HTTP.
  - **Sums rule:** On any run that reaches a complete `summary` line without write drop or truncation (including an interrupted run whose reader kept draining stdout within the cancel grace period), the count of `session_done` lines equals `summary.sent_sessions`, the sum of `session_done.records` equals `summary.sent_records`, and the sum of `session_done.sent_bytes` equals `summary.sent_bytes`.
  - Do not compute byte progress percentages as `sent_bytes / plan.source_bytes`; drive progress bars from the session progress fraction defined above.
  - `estimated_bytes` appears only in `--dry-run` plans and reflects estimated encoded OTLP request bytes.

## Ordering Rules

Unlike text and `-o json` modes (which plan and upload one team at a time), `--json-stream` plans every team before uploading any session so `plan` can report the total work up front. As a consequence of plan-first ordering in `--json-stream`, conditions discovered while planning a later team (such as a mid-run sign-out or a late `ORG_NOT_ACCESSIBLE` refusal on team B in the same organization as team A) stop the run or block the organization before any session is sent.

A real upload emits events in this order:

1. `start` — emitted once the per-profile upload lock is acquired and resume state is loaded (a `--dry-run` emits `start` after loading resume state, **without** taking the upload lock).
2. `discover` *(optional on early cancel/failure)* — emitted once local transcript discovery finishes. Nothing is emitted during the discovery walk between `start` and `discover`, which can be silent while enumerating large transcript trees. If the run is cancelled or fails fatally during discovery, `summary` (and `error` if fatal) follows `start` directly with neither `discover` nor `plan`.
3. Optional discovery-phase `team_blocked` lines (`phase: "discovery"`) — emitted once per blocked team (sorted by `enrollment_id`) when local routing holds sessions (including older resumable sessions outside `--since`) for a team already blocked in local routing state. These sessions are not in `plan` and are not counted in `summary.team_issues`:
   - `skipped` counts discovered sessions routed to that team and **can include sessions that were already uploaded** in an earlier run (routing runs before per-route resume state is checked).
   - `summary.skipped_segments` counts **segments**, not sessions.
   - The blocked team's name (`team_label` / `team_id`) does not appear in `plan.teams` or `summary.team_issues` (though it can still appear in `summary.failed` with `previously: true` if that team has a stored earlier failure).
   - A discovery-phase block does not by itself cause exit `1` (the run can still exit `0`), and the consumer cannot determine from this event alone whether un-uploaded work remains for that team. Show a non-fatal status notice naming the blocked team and `reason` (for example, that uploads for that team are paused/blocked) without marking the run failed or claiming a count of remaining un-uploaded sessions.
4. Planning phase (omitted in `--dry-run`, optional on early cancel/failure): for each remaining team in sorted `enrollment_id` order, `holdings` and/or planning-phase `team_blocked` lines (`phase: "plan"`). Nothing is emitted while a team's holdings API call is in flight.
   - A team whose only work is resumed/retried sessions (no new candidate sessions) emits neither `holdings` nor a holdings-check `team_blocked` (it may still emit a `plan`-phase `team_blocked` for a missing server key, an already-blocked organization, or a late organization refusal triggered by another team in the same organization).
   - If a team's holdings check fails while it also has resumed sessions, only its new candidates are blocked (`plan`-phase `team_blocked`); its resumed sessions remain in `plan` and still upload.
   - If team B's holdings check returns `ORG_NOT_ACCESSIBLE` after team A in the same organization already passed holdings, team B's `team_blocked` (`phase: "plan"`) is emitted first (when team B fails), and team A's `team_blocked` (`phase: "plan"`) is emitted second (when the organization block is retroactively applied before `plan`). None of those blocked teams' sessions appear in `plan`.
   - If the run is cancelled or fails fatally during planning (for example `signed_out` during a holdings check), `summary` (and `error` if fatal) is emitted with no `plan`.
5. `plan` *(optional on early cancel/failure)* — emitted once after all teams are planned and before the first session is uploaded. `plan.sessions` only counts work that will actually be attempted. A team with `sessions == 0` and an empty `skipped_sessions` map is omitted from `plan.teams`.
6. Upload phase (omitted in `--dry-run`): teams are uploaded in sorted `enrollment_id` order; within each team, resumed/retried sessions (`in_progress` and `--retry-failed` failures) are sent before new sessions. Nothing is emitted between `session_start` and its outcome, and a large session can be silent for minutes while chunks upload (silence can likewise occur during the discovery walk and holdings API calls). For each planned session-team upload:
   - `session_start` followed by `session_done`, `session_failed`, `session_skipped` (including `mixed`, `empty_after_filter`, or mid-read `active`/`missing_file`/`unreadable`), or a `team_blocked` (`phase: "upload"`) event that stops the team; **or**
   - `session_skipped` **without** a preceding `session_start` when the pre-read stat/active check skips the session (`active`, `missing_file`, or `unreadable`); **or**
   - `team_blocked` (`phase: "upload"`) **without** a preceding `session_start` when a pre-session route check or an earlier team's organization block stops the team (or after 5 consecutive server rejections on preceding sessions).
7. Upload lock release and terminal line(s): when the upload finishes (or stops), `terma` releases the per-profile upload lock **before** writing `summary` (and `error` if fatal).

A `--dry-run` acquires no upload lock, makes no network calls, and emits: `start`, `discover`, optional discovery-phase `team_blocked`, `plan` (`holdings_checked: false`), `summary`.

## Terminal-Line and Success Rules

**Success requires both a complete newline-terminated `summary` line (with no trailing `error`) and exit code `0`.** The process never exits `0` unless the final line was written completely.

| Outcome | Lines emitted | Exit code |
| --- | --- | --- |
| Failure before `history upload` sees `--json-stream` (`HOME` unset / directory error, `--json-stream=maybe`, `--since --json-stream`, `history --json-stream upload`, unknown root flag blocking command resolution, older CLI) | Empty stdout (non-JSON error on stderr) | Non-zero (usually `1`) |
| `--help` | Help text on stdout (not JSON) | `0` |
| Fatal error before work begins (`upload_running`, `not_set_up`, `signed_out` at start including retired sign-in with nothing to send, corrupt/unreadable routing file, bad flags/args including `--invalid=x history upload --json-stream`, `--output=`, `GIT_*` set) | `error` only (no `start`, no `summary`) | `4`, `5`, `6`, or `1` |
| Fatal error after `start` (sign-in lost or retired mid-run, fatal state write error) | `start` … `summary`, then `error` | `6` (`signed_out`) or `1` (`failed`) |
| Completed run with no new session failures or `plan`/`upload` team issues | `start` … `summary` | `0` |
| Completed run with one or more new session failures or `plan`/`upload` team issues | `start` … `summary` | `1` |
| Signal (`SIGINT`/`SIGTERM`) when no upload work remains and `summary` is written completely | `start` … `summary` (`interrupted` absent/false) | `0` or `1` (normal completion) |
| Interrupted run (`SIGINT` or `SIGTERM` after `start` while work remains) | `start` … `summary` (`summary.interrupted: true`) | `130` (`SIGINT`) or `143` (`SIGTERM`) |
| Post-cancel stdout write timed out (250 ms grace expired on an in-flight write or the final line's own 250 ms attempt) or failed (e.g. `ENOSPC`) after interruption | Stream may stop before `summary`, or end with a complete non-interrupted `summary` if a fatal error after `start` is followed by a signal and the trailing `error` line is not drained in time | `130` (`SIGINT`) or `143` (`SIGTERM`), or `1` on non-signal cancel (even if new failures were recorded) |
| Non-cancel stdout write error (e.g. broken pipe / closed stdout) | Upload is cancelled; stream stops without a complete final line | Non-zero (`1`, or terminated by `SIGPIPE`) |
| Second `SIGINT`/`SIGTERM` (after `signal.Stop` restores default signal handling), `SIGKILL`, crash, or OOM | Already-written bytes remain readable; stream ends with neither `summary` nor `error` (last line may be unterminated) | Non-zero / signal |

**Reader rules for incomplete or unterminated streams:**
- Every valid JSON line ends with `\n`. If EOF is reached with trailing bytes not terminated by `\n`, discard that unterminated last line.
- If the last complete line is neither `summary` nor `error` (or stdout is empty with a non-zero exit), the process did not finish cleanly; treat the run as failed and allow retry (resume).

## Error Codes and Exit Codes

`error.code` is an **open set**; new codes may be added over time and consumers must handle unknown codes as generic fatal failures (showing `error.message`). Values emitted today:

| `error.code` | Exit code | Meaning |
| --- | --- | --- |
| `upload_running` | `4` | Another `terma history upload` holds this profile's upload lock. |
| `not_set_up` | `5` | Terma is not set up on this machine, or routing state belongs to another account. |
| `signed_out` | `6` | Not signed in at start, sign-in already retired at start, or sign-in lost/expired/retired during the run. Before reporting `signed_out` mid-run (including on `SIGN_IN_RETIRED`), `terma` re-reads the profile's stored sign-in: if a valid replacement sign-in for the same person is already stored on disk, the run does **not** end with `signed_out`; instead the affected team stops with `team_blocked` (`phase: "upload"`, `reason_code: "send_failed"` leaving the session `in_progress` to resume, or `phase: "plan"`, `reason_code: "holdings_check_failed"`), recorded in `summary.team_issues`, and the run exits `1` (remaining teams continue with the replacement sign-in unless a sign-out or account switch incremented the sign-in generation, in which case their recheck stops them with `deselected`). |
| `failed` | `1` | Invalid flags/arguments, `--output` combined with `--json-stream`, conflicting `GIT_*` environment variables, a corrupt/unreadable routing file, or another fatal error. |

Non-`error` exit codes:
- `0`: completed cleanly with a complete `summary` line and no new failures or `plan`/`upload` team issues.
- `1`: completed with new session failures or `plan`/`upload` team issues (last line `summary`), or non-cancel stdout write error / non-signal cancellation without a complete final line.
- `130`: interrupted by `SIGINT` (`summary.interrupted: true`, cancellation prevented writing the final line within its 250 ms attempt — including a trailing `error` line after a complete non-interrupted `summary` — or a stdout write error occurred after the signal).
- `143`: interrupted by `SIGTERM` (`summary.interrupted: true`, cancellation prevented writing the final line within its 250 ms attempt — including a trailing `error` line after a complete non-interrupted `summary` — or a stdout write error occurred after the signal).

## Event Reference

### `start`

Emitted once resume state is loaded (and, outside `--dry-run`, once the per-profile upload lock is held), before discovery starts.

Fields:
- `type` (`string`): `"start"`
- `stream_version` (`int`): schema version, currently `1`
- `dry_run` (`bool`): whether `--dry-run` was set
- `since` (`string`): exact UTC cutoff timestamp used for discovery, formatted as RFC 3339 with zero to nine fractional digits (`2006-01-02T15:04:05.999999999Z`)
- `active_window_seconds` (`int64`): active-session window in whole seconds (`0` when disabled)
- `agents` (`array`): supported agents — `{name, display_name, history}` (`string`, `string`, `bool`) where `history` indicates whether terma can read that agent's past sessions

Example:
```json
{"type":"start","stream_version":1,"dry_run":false,"since":"2026-08-29T12:00:00Z","active_window_seconds":3600,"agents":[{"name":"claude","display_name":"Claude Code","history":true},{"name":"codex","display_name":"Codex","history":true},{"name":"omp","display_name":"OMP","history":true},{"name":"opencode","display_name":"OpenCode","history":false}]}
```

### `discover`

Emitted once local transcript discovery finishes.

Fields:
- `type` (`string`): `"discover"`
- `files` (`int`): transcript files found
- `skipped_sessions` (`object`, `map[string]int`, always present, `{}` when empty): sessions skipped during discovery by skip reason (open set; values emitted today: `active`, `outside_since`, `unreadable`, `missing_file`, and `record_too_large` on `--dry-run` only)

Example:
```json
{"type":"discover","files":12,"skipped_sessions":{"active":1,"outside_since":3}}
```

### `holdings`

Emitted before asking a team's API which new candidate sessions it already holds. Not emitted in `--dry-run` or for teams that have only resumed/retried sessions.

Fields:
- `type` (`string`): `"holdings"`
- `enrollment_id` (`string`)
- `team_id` (`string`)
- `team_label` (`string`)
- `sessions` (`int`): candidate sessions checked for this team

Example:
```json
{"type":"holdings","enrollment_id":"enr-a","team_id":"team-a","team_label":"Acme Core","sessions":4}
```

### `plan`

Emitted once after all teams are planned and before the first upload begins.

Fields:
- `type` (`string`): `"plan"`
- `holdings_checked` (`bool`): `true` on real uploads, `false` on `--dry-run`
- `sessions` (`int`): total session-team uploads to attempt
- `resume_sessions` (`int`): subset of `sessions` resuming from `in_progress` state or retried via `--retry-failed`
- `records` (`int`): record count (pre-filter on real upload, post-filter on `--dry-run`)
- `source_bytes` (`int64`): deduplicated on-disk transcript file bytes (estimate only; not comparable to `sent_bytes`)
- `estimated_bytes` (`int64`, optional): estimated encoded OTLP bytes (`--dry-run` only; omitted when `0` or on real uploads)
- `skipped_sessions` (`object`, `map[string]int`, always present, `{}` when empty): sessions skipped during planning (open set; values emitted today: `already_done`, `failed_previously`, `already_held`)
- `teams` (`array`, always present, `[]` when empty): per-team breakdown for teams with `sessions > 0` or non-empty `skipped_sessions`:
  - `enrollment_id` (`string`), `team_id` (`string`), `team_label` (`string`)
  - `sessions` (`int`), `resume_sessions` (`int`), `records` (`int`), `source_bytes` (`int64`)
  - `estimated_bytes` (`int64`, optional; `--dry-run` only)
  - `skipped_sessions` (`object`, `map[string]int`, always present)

Example:
```json
{"type":"plan","holdings_checked":true,"sessions":3,"resume_sessions":1,"records":42,"source_bytes":18432,"skipped_sessions":{"already_done":2,"already_held":1},"teams":[{"enrollment_id":"enr-a","team_id":"team-a","team_label":"Acme Core","sessions":3,"resume_sessions":1,"records":42,"source_bytes":18432,"skipped_sessions":{"already_done":2,"already_held":1}}]}
```

### `session_start`

Emitted immediately before reading and streaming a planned session-team upload. Nothing is emitted between `session_start` and the session's outcome (`session_done`, `session_failed`, `session_skipped`, or `team_blocked`), and a large session can be silent for minutes while chunks upload (silence can also occur during the discovery walk and holdings API calls).

Fields:
- `type` (`string`): `"session_start"`
- `index` (`int`): 1-based position in `plan.sessions`
- `total` (`int`): equals `plan.sessions`
- `enrollment_id` (`string`), `team_id` (`string`), `team_label` (`string`)
- `source_system` (`string`), `session_id` (`string`)
- `source_bytes` (`int64`): size of this session's transcript files on disk (`0` if unreadable at plan time)

Example:
```json
{"type":"session_start","index":1,"total":3,"enrollment_id":"enr-a","team_id":"team-a","team_label":"Acme Core","source_system":"claude","session_id":"11111111-1111-1111-1111-111111111111","source_bytes":6144}
```

### `session_done`

Emitted when a planned session-team upload finishes successfully. Always follows `session_start`.

Fields:
- All fields of `session_start`
- `records` (`int`): OTLP records sent
- `sent_bytes` (`int64`): encoded OTLP request bytes sent (reconciles with `summary.sent_bytes`)

Example:
```json
{"type":"session_done","index":1,"total":3,"enrollment_id":"enr-a","team_id":"team-a","team_label":"Acme Core","source_system":"claude","session_id":"11111111-1111-1111-1111-111111111111","source_bytes":6144,"records":14,"sent_bytes":2910}
```

### `session_failed`

Emitted when a session permanently fails — either because the server permanently rejected it (HTTP 4xx or OTLP partial rejection) or because of a local permanent failure (for example, a single record exceeding the maximum OTLP request size, which can occur after earlier chunks of the same session have already been sent). Always follows `session_start`. The failure is recorded on disk and skipped as `failed_previously` on later runs unless `--retry-failed` is passed.

Fields:
- All fields of `session_start`
- `reason` (`string`, optional): failure message (omitted when empty)

Example:
```json
{"type":"session_failed","index":2,"total":3,"enrollment_id":"enr-a","team_id":"team-a","team_label":"Acme Core","source_system":"claude","session_id":"22222222-2222-2222-2222-222222222222","source_bytes":5120,"reason":"HTTP 400: payload rejected"}
```

### `session_skipped`

Emitted when a planned session is skipped during the upload phase.
- May occur **without** a preceding `session_start` for pre-read stat/active checks (`active`, `missing_file`, `unreadable`).
- Occurs **after** `session_start` for `mixed`, `empty_after_filter`, and mid-read/post-read `active`, `missing_file`, or `unreadable`.
- `record_too_large` is **not** emitted on `session_skipped`: it appears only in `--dry-run` discovery skips (`discover.skipped_sessions` / `summary.skipped_sessions`), whereas on a real upload an oversized record emits `session_failed`.

Fields:
- All fields of `session_start`
- `reason` (`string`, optional): canonical skip reason (open set; values emitted today: `active`, `missing_file`, `unreadable`, `mixed`, `empty_after_filter`)

Example:
```json
{"type":"session_skipped","index":3,"total":3,"enrollment_id":"enr-a","team_id":"team-a","team_label":"Acme Core","source_system":"claude","session_id":"33333333-3333-3333-3333-333333333333","source_bytes":7168,"reason":"active"}
```

### `team_blocked`

Emitted when a team cannot be uploaded to during discovery, planning, or upload. May occur **without** a preceding `session_start`.

Fields:
- `type` (`string`): `"team_blocked"`
- `enrollment_id` (`string`), `team_id` (`string`), `team_label` (`string`)
- `phase` (`string`): when the block occurred:
  - `"discovery"` — team was already held in local routing state before planning. `skipped` counts discovered sessions routed to that team (and can include sessions already uploaded in earlier runs); `summary.skipped_segments` counts segments, not sessions. The team's name does not appear in `plan.teams` or `summary.team_issues` (though it can still appear in `summary.failed` with `previously: true` if that team has a stored earlier failure), the run can still exit `0`, and this line alone does not tell the consumer whether un-uploaded work remains. Consumers should display a non-fatal notice naming the team and `reason` rather than failing the run or reporting `skipped` as pending un-uploaded sessions.
  - `"plan"` — team stopped during planning (before `plan` is emitted); counted in `summary.team_issues` and `summary.skipped_sessions`, causes exit `1`
  - `"upload"` — team stopped during upload (after `plan` is emitted); counted in `summary.team_issues` and `summary.skipped_sessions`, causes exit `1`, and `skipped` reconciles against `plan.sessions`
- `reason_code` (`string`): canonical block reason (**open set**; values emitted today: `team_blocked:<state>` where `<state>` is a non-active routing state such as `suspended`, `expired`, `sign_in_needed`, `refused`, or a routing hold reason; `holdings_check_failed`; `org_access_lost`; `send_failed`; `deselected`; `policy_changed`; `not_collected`; `wrong_environment`)
- `reason` (`string`): human-readable reason
- `skipped` (`int`): count of sessions for this block (may be `0`; for `phase: "discovery"`, counts discovered routed sessions including already-done ones; for `phase: "plan"` and `"upload"`, counts sessions left for a later run)

Example:
```json
{"type":"team_blocked","enrollment_id":"enr-b","team_id":"team-b","team_label":"Acme Labs","phase":"plan","reason_code":"org_access_lost","reason":"organization is not accessible","skipped":2}
```

### `summary`

Carries the `Summary` object (same schema and fields as `terma history upload -o json`; values can differ under plan-first ordering — for example `team_issues` order, `skipped_segments` for discovery-blocked resumable sessions outside `--since`, or stopping before later teams upload).

Top-level fields:
- `type` (`string`): `"summary"`
- `summary` (`object`):

| Field | Type | Optional | Meaning |
| --- | --- | --- | --- |
| `dry_run` | `bool` | Yes (`omitempty`) | `true` on `--dry-run`, omitted on real uploads |
| `interrupted` | `bool` | Yes (`omitempty`) | `true` when stopped early by cancellation/signal, omitted otherwise |
| `discovered_files` | `int` | No | Transcript files examined during discovery |
| `sent_sessions` | `int` | No | Session-team uploads completed in this run |
| `sent_records` | `int` | No | OTLP records sent in completed sessions |
| `sent_bytes` | `int64` | No | Encoded OTLP request bytes sent in completed sessions |
| `planned` | `array` of `RoutePlan` | Yes (`omitempty`) | Pre-holdings / pre-plan-block per-route plan (same as `-o json`). Because `planned` is computed before holdings checks and `plan`-phase team blocks, `sum(summary.planned[].sessions)` can **exceed** `plan.sessions`. |
| `skipped_sessions` | `map[string]int` | Yes (`omitempty`) | Total sessions skipped across discovery, planning, and upload, by skip reason (open set) |
| `skipped_segments` | `map[string]int` | Yes (`omitempty`) | Segments skipped during discovery/routing (including `team_blocked:<state>`, `no_cwd`, `missing_cwd`, `origin_mismatch`, `unroutable`, `not_collected`, `wrong_environment`, `mixed`, `empty_after_filter`) |
| `withheld_records` | `int` | Yes (`omitempty`) | Records withheld at or after a session's Mixed cutoff |
| `failed` | `array` of `FailedSession` | Yes (`omitempty`) | Permanent session failures (both new in this run and stored from earlier runs) |
| `team_issues` | `array` of `TeamIssue` | Yes (`omitempty`) | Destination-level failures from `plan` and `upload` phases (never `discovery` blocks) |
| `unreadable` | `array` of `string` | Yes (`omitempty`) | Up to 3 transcript or directory paths discovery could not read |

`summary.planned[]` (`RoutePlan`):

| Field | Type | Optional | Meaning |
| --- | --- | --- | --- |
| `enrollment_id` | `string` | No | Team enrollment ID |
| `team_id` | `string` | No | Destination team ID |
| `team_label` | `string` | No | Human-readable team label |
| `sessions` | `int` | No | Pre-holdings session count for this team |
| `resume_sessions` | `int` | Yes (`omitempty`) | Subset resuming from `in_progress` or `--retry-failed` |
| `records` | `int` | No | Record count |
| `estimated_bytes` | `int64` | No | Estimated encoded OTLP bytes (`0` on real uploads; non-zero on `--dry-run`) |

`summary.failed[]` (`FailedSession`):

| Field | Type | Optional | Meaning |
| --- | --- | --- | --- |
| `enrollment_id` | `string` | No | Team enrollment ID |
| `team_id` | `string` | No | Destination team ID |
| `team_label` | `string` | No | Human-readable team label |
| `source_system` | `string` | No | Agent source system (e.g. `claude`, `codex`, `omp`) |
| `session_id` | `string` | No | Session identifier |
| `reason` | `string` | No | Permanent failure reason |
| `rejected_records` | `int64` | Yes (`omitempty`) | Number of records reported rejected by OTLP partial success |
| `previously` | `bool` | Yes (`omitempty`) | `true` when carried forward from a prior run's state (does not cause exit `1`) |
| `failed_at` | `string` (RFC 3339) | No | UTC timestamp when the failure was recorded |

`summary.team_issues[]` (`TeamIssue`):

| Field | Type | Optional | Meaning |
| --- | --- | --- | --- |
| `enrollment_id` | `string` | No | Team enrollment ID |
| `team_id` | `string` | No | Destination team ID |
| `team_label` | `string` | No | Human-readable team label |
| `skipped` | `int` | No | Number of sessions skipped due to this team issue |
| `reason` | `string` | No | Human-readable failure reason |

Example:
```json
{"type":"summary","summary":{"discovered_files":12,"sent_sessions":1,"sent_records":14,"sent_bytes":2910,"planned":[{"enrollment_id":"enr-a","team_id":"team-a","team_label":"Acme Core","sessions":3,"records":42,"estimated_bytes":0}],"skipped_sessions":{"active":2,"already_done":2,"already_held":1,"outside_since":3},"failed":[{"enrollment_id":"enr-a","team_id":"team-a","team_label":"Acme Core","source_system":"claude","session_id":"22222222-2222-2222-2222-222222222222","reason":"HTTP 400: payload rejected","failed_at":"2026-11-27T12:00:05Z"}]}}
```

### `error`

Always the last line when present. Indicates a fatal error that prevented the run from finishing.

Fields:
- `type` (`string`): `"error"`
- `error` (`object`):
  - `code` (`string`): error code (open set; see Error Codes above)
  - `message` (`string`): human-readable error message

Example:
```json
{"type":"error","error":{"code":"signed_out","message":"not signed in: signed out during upload"}}
```

## Cancel and Resume Contract

- **Cancelling a run:** Send one `SIGINT` (preferred) or `SIGTERM` to the `terma` process and **keep draining stdout until EOF**.
  - On the first signal, `terma` cancels in-flight work, releases the per-profile upload lock when the upload returns (before writing the final line), gives any in-flight write 250 ms from cancellation, and gives the final line (`summary` or `error`) its own bounded 250 ms attempt measured from submission (even if an earlier blocked write timed out, waiting within that 250 ms for the writer to come free if the reader resumes draining). When the run was interrupted (`summary.interrupted: true`, cancellation prevented writing the final line, or a stdout write error such as `ENOSPC` occurred after the signal), `terma` exits `130` (`SIGINT`) or `143` (`SIGTERM`) — even if earlier session failures or team issues were recorded.
  - If the signal arrives when no upload work remains (for example, after the last planned session has already finished uploading and remaining teams have nothing to send) and the final `summary` line is written completely, the run completes normally (`interrupted` absent/false, exit `0` or `1`).
  - After receiving the first `SIGINT` or `SIGTERM`, `terma` calls `signal.Stop` so default OS signal handling resumes; a subsequent `SIGINT` or `SIGTERM` terminates the process immediately via the default action. Closely spaced signals delivered before `signal.Stop` runs can coalesce into one, and any bytes already written to stdout before termination remain readable (with the last line potentially unterminated if interrupted mid-write).
  - If the reader stops draining stdout before cancelling, `terma` gives up on a blocked post-cancel write once its 250 ms grace expires, releases the upload lock (as soon as the upload returns), and exits `130` (`SIGINT`) or `143` (`SIGTERM`) — never `0`.
  - If a stdout write fails before cancellation (for example, the reader closed stdout early), `terma` cancels the upload (or is terminated by `SIGPIPE`), releases the lock, and never exits `0`.
- **Resuming a run:** Run the same `terma history upload --json-stream ...` command again.
  - Before the first HTTP request of a session is sent, `terma` persists `in_progress` in per-route state; it marks the session `done` only after every chunk of the session succeeds. There is **no** per-chunk checkpoint: resuming an interrupted session resends from the start of that session, so chunks that already succeeded before the interruption may be sent again.
  - Completed sessions are skipped in `plan.skipped_sessions.already_done`.
  - Unfinished (`in_progress`) sessions and (when `--retry-failed` is passed) earlier permanent failures are counted in `plan.resume_sessions` and uploaded first **within each team** (without a holdings check).
  - Wait for the previous process to exit (or handle `upload_running` / exit `4`) before starting a new run.
- **Handling `signed_out` (exit `6`) and `not_set_up` (exit `5`):** Prompt the user to complete sign-in / setup before re-running `terma history upload`.
