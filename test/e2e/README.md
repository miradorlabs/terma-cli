# e2e

Real harnesses and the real `terma` binary, with credential-free fixture scenarios
and separate authenticated provider scenarios. Each scenario names the capability it
proves (`compat.go`), and the generated compatibility matrix is built from their results.

```sh
make test                      # offline value contracts; no harnesses or credentials
cp .env.example .env.local     # fill in what you have
make telemetry                 # real harnesses, local provider fixtures, no credentials
make run                      # build in Docker, run natively, write report/latest.md
make run RUN=TestClaudeSubscriptionSession
E2E_UPDATE_GOLDEN=1 make run # re-record the attribute key sets after a harness upgrade
make machines                  # global mode and the relay on a fresh Linux machine, in Docker
```

`make machines` runs in Docker Desktop as it is. On an Ubuntu 24.04+ host, Codex's tool
sandbox (bwrap) also needs `sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0`
first, as CI's machine job does; without it every Codex tool command fails inside the
container.

Every scenario runs in a sandbox: scratch Terma config, scratch harness config, a
scratch git global config and a scratch git repository, with the machine-wide hooks
`terma setup` writes for a developer (the agents' user-level hooks), the commit hooks a
claimed session installs in the scratch repository's own `.git/hooks`, and the export
pointed at an OTLP receiver inside the test:
through the local relay, or straight there by an exporter the sandbox writes into the
agent's own config. The project policy's repository list (`WithRepositories`, default the
scratch repository's origin, `github.com/acme/repo`) decides where the hooks record
anything. Contracts then read
three planes together:

- the hook events (`terma.session.start`, `terma.session.quota`, `terma.files.touched`, `terma.commit.stamped`, …), read from the spool file or, more often, from what the end-of-turn flush has already delivered to the receiver,
- the receiver (the harness's own OTLP records: `api_request` with `speed`, `cost_usd`, `session.id`, resource identity; and Terma's own delivered events, as `service.name=terma-cli` logs stamped with the project, which is the shape the backend parses),
- the terminal (the pseudo-terminal the interactive harness draws into: replies, Terma's mark, the pre-existing status line).

Delivery is asserted, not assumed: the profile's ingest URL is the receiver, the
`Stop` and `SessionEnd` hooks start the background flushes a developer's machine
would start, and the contracts wait for the events to arrive.

Interactive sessions are driven through a real pty because the status line, the
trust dialog and permission prompts only exist there. A terminal emulator
reconstructs incremental redraws when matching replies.

Value contracts check finite, nonnegative token counts and positive completed-turn
usage and Claude cost, while allowing zero cache counts and empty Codex response
records preceding the reply. Claude's separate input
buckets are summed; Codex's cached input must fit inside its total input. Quota
percentages must be finite and nonnegative (Claude can report more than 100%),
and resets must be after the observation timestamp,
so delayed delivery does not turn a valid snapshot into a failure. Claude's quota
prompt ID must join to a request in the same session; it need not be the first
request received. Codex's subscription windows also need positive durations.

`make test` exercises these checks with synthetic valid and malformed evidence,
including timestamp preservation through OTLP delivery. It skips real harness
scenarios explicitly. A passing offline run does not establish provider
compatibility; `make run` runs those scenarios and propagates a failing test's
exit status to the caller.

The receiver retains complete OTLP payloads; telemetry tests validate
logs, traces and metric values together.

## Credentials and modes

| variable | enables | route |
|---|---|---|
| `CLAUDE_CODE_OAUTH_TOKEN` | isolated Claude Code sessions on a subscription | subscription |
| `TERMA_E2E_REAL_LOGIN=1` | the same with the developer's own login (no token needed) | subscription |
| `ANTHROPIC_API_KEY` | headless Claude Code on the Console route | api_key |
| `OPENAI_API_KEY` | Codex on the API route | api_key |

A missing credential makes its scenarios "not run" in the report. Nothing here
passes by absence.

`TERMA_ENV` is the one terma setting the sandboxes inherit (`TERMA_ENV=dev make run …`),
so anything that is not the in-test receiver stays off production. How the sandbox
is set up without an account is under "Sandbox setup" at the end.

For Codex API tests, the suite pipes the key to `codex login --with-api-key` in
its scratch `CODEX_HOME`, using `cli_auth_credentials_store="file"` for login and
execution. Supplying `OPENAI_API_KEY` alone left requests unauthenticated on the
tested builds. The temporary profile is removed after the test; the key is never
put in command arguments. See [Codex authentication](https://learn.chatgpt.com/docs/auth).

Both authentic API routes passed on 2026-09-15: Claude 2.1.270–2.1.272 and Codex
0.153.3–0.154.0. Run only these scenarios with:

```sh
TERMA_E2E_REPORT=report/api-routes make run RUN='^(TestClaudeAPIKeyHeadless|TestCodexAPIKey)$'
```

`TestClaudeIsolatedRenderer` and `TestClaudeStopFailureDelivery` use real Claude
binaries with controlled loopback responses and dummy keys. They verify installed
hook/renderer behavior independently of provider credentials; they do not verify
the authentic API billing route.

## CI

The main CI workflow runs this module's offline contracts with the race detector
and the credential-free telemetry scenarios against pinned real harness builds,
tolerating only Codex's documented SessionEnd race there
(`TERMA_E2E_KNOWN_UPSTREAM=codex-session-end`; see `TestCodexSessionEndProbe`).
A watched harness's build (`reference/new-builds.sh`) is tested when it comes out:
the Harness Reference's frequent check (`reference.yml`, below) runs every scenario of the
harness's against it once, terma's contracts included, and its Slack announcement says whether
terma works with it. Nothing runs on a schedule. `E2E harness contracts` (`live.yml`) is a full
run by hand: every contract of every harness at the builds its variables pick, publishing
nothing. Every contract that needs no account runs against local fixture providers, as
PR CI's do: the relay and hook contracts, the field census and the drift digest. One that needs
an account runs where the `live-harnesses` environment has its secret, `OPENAI_API_KEY` for
Codex's real API scenarios and `ANTHROPIC_API_KEY` for Claude's, and is skipped where it has
not; the job summary says which. A missing secret narrows the run; it does not fail it.

The workflow file `live.yml`, its `live-harnesses` environment and CI's `live-contracts`
check keep those names: the repository ruleset and the OpenAI secret name them.

The repository was recreated on 2026-10-06, and `live-harnesses` has had neither secret since.
Claude formerly signed in through GitHub OIDC with Anthropic workload identity federation, but
the federation rule in workspace `terma-cli-ci` (`wrkspc_01Ug36g2VPKLUSFZ9LZXFTvU`) matches the
old repository's ID, `1383906316`, not this one's; the suite no longer uses it. Restoring Claude's
real API scenarios is an `ANTHROPIC_API_KEY` from that workspace, or a rule re-pointed at this
repository and the federation support put back.

Codex's real API scenarios need `OPENAI_API_KEY`, a restricted service-account key in a
dedicated CI project: OpenAI project `terma-cli-ci` (`proj_lQLLGXqCoNP9vAVYyhJokAu5`), service
account `terma-cli-live-ci`, with `api.responses.write` and `api.model.read`. A $10/month project
spend limit was configured, but OpenAI returned enforcement status `inactive`; do not rely on it
as an enforced cap until that is resolved.

Subscription scenarios receive no subscription credentials unless a run asks for them
(`include_subscriptions`), and are reported as **not run**, not passed. The GitHub job summary includes the detailed coverage report.

To run subscription checks manually, enable **include_subscriptions** when
running the workflow and supply `CLAUDE_CODE_OAUTH_TOKEN` and `CODEX_AUTH_JSON`
(a dedicated test account's auth.json) in the same environment. Both are then
required. Refresh the Codex login when it expires; it is copied into a private
temporary file and removed after the job. Only summary reports are retained.

### Provisioning CI credentials

Create dedicated credentials in each provider console; do not reuse a personal
login, production key, or admin key. For Anthropic, restrict the service account to the CI
workspace and set a low monthly spend cap and conservative rate limits there.
For OpenAI, create a CI project and service account, restrict inference permissions
to what Codex needs, and configure model access/rate limits. Verify the allowed
model against the harness's default model before running the suite. Project budget
alerts should not be treated as a hard spending cap.

Store each key using the interactive secret prompt (never put its value in a
command argument, source file, or chat):

```sh
gh secret set OPENAI_API_KEY --repo miradorlabs/terma-cli --env live-harnesses
gh secret set ANTHROPIC_API_KEY --repo miradorlabs/terma-cli --env live-harnesses
```

After this workflow change is on the branch GitHub will run, trigger and inspect
an API-only run:

```sh
gh workflow run live.yml --repo miradorlabs/terma-cli -f include_subscriptions=false
gh run list --repo miradorlabs/terma-cli --workflow live.yml --limit 3
```

The API keys are supplied only to the test run, not checkout or build steps; the summary
step is told only whether each is set. An API-only pass does not establish subscription-route
compatibility.

## Cost

Claude uses Haiku with short prompts and a budget flag for headless runs; the
multi-turn scenario intentionally sends two prompts. Codex uses the tested build's
default model with low reasoning effort. Short replies can still involve sizable
input context. The report sums available harness-reported USD; Codex usage is
recorded in tokens and is not priced there. Treat that sum as partial, not the
combined provider bill.

## Golden key sets

`golden/<harness>/<surface>.json` holds the attribute names each surface
carried when last recorded. A missing key fails (interface drift); a new key is
noted in the report so the matrix can grow. Re-record with `E2E_UPDATE_GOLDEN=1`
after checking what changed.

## Field census and drift

The goldens pin the few surfaces terma parses. The field census covers everything else:
every attribute key each harness build exports over OTLP, on every surface the relay applies
its content policy to (a log event, a span, its events and links, a metric and its exemplars,
the instrumentation scope, the resource), with the kinds of value it carried (`text`,
`number`, `bool`, `list`, `map`, `bytes`). The workload scenarios' direct runs and
`TestClaudeInteractiveFields` (the events only an interactive session sends, such as
`permission_mode_changed`) record it, and the run writes `report/fields.json`, and beside it
`report/census.json`: the builds those scenarios ran (`TakesCensus`), each by scenario, and
whether one failed for a build. A build's census is whole only if every census scenario that
ran that night ran it and none failed: one a scenario failed for, or did not run (a release
between two scenarios' lookups), is partial. A scenario that ran no build at all (one that
could not list or fetch its releases) is not seen, and its builds count as whole without it. Each key is
classified by the terma under test, `terma relay classify`, as its relay treats it where it
sits (a record, a resource, a span event or a metric, as the census saw it) when a project withholds
content; the relay also names the kinds of value it keeps of the key there, so the catalog
and the digest judge a key withheld from what the relay says, never from a rule of their own:

| class | what the relay does |
|---|---|
| `safe` | sends it, whatever the policy |
| `prompt` / `tool_content` | sends it only when the project collects prompts / tool content |
| `unclassified` | drops it, and counts it, unless it keeps the value's kind: a number or flag on a record, nothing on a resource |

The catalog, `docs/compat/fields.json`, lives beside the compatibility history on the
`compat-matrix` branch, and `docs/FIELDS.md` renders it: per harness, per surface, each key's
class, kinds, the first build it was seen in, and whether the newest build censused whole
still has it (a partial census's absences are no evidence). A
key keeps its first build and its newest five, and apart from them the newest builds a
whole census saw it in, the evidence a build sent it (what only a failed run saw, an error
path's, is not, though the build is censused whole another night). Its kinds are the newest
of those builds' (a failed run's only until a whole census sees it), and its class the
latest run's, the terma under test's answer; a harness keeps its newest
five censuses, and five whole ones however old (a
partial census, one a census scenario failed before taking whole, does not push out the
whole ones), and a key leaves once none of them saw it. The file holds one entry a line, so a night's change is a diff of what changed.

The frequent check's publish job (`reference.yml`) starts from the published history and catalog,
merges each capture in and publishes it; `live.yml`'s `compat` job, run by hand, also says what
its run changed against them (`make compat` and `make drift` do the same locally, into `docs/`,
where git ignores them). Its two
git steps are `compatgen/publish.sh restore` and `publish`, which `TestPublishTwoNights`
runs over two nights against a scratch origin. The digest,
`report/drift.md`, `drift.json` and `slack.json`, leads with one verdict a harness: does its
newest build tested tonight send all the telemetry terma expects? ✅ where every capability
check it ran passed (each capability on each platform once; a skipped one is not counted), ❌
naming the checks it failed and whether it passed them before, ⚪ where it ran none; a newer
build whose every check was skipped is named beside the newest that ran, and older builds
tested tonight that failed are named too. A scenario that cannot drive a build skips it
through `SkipBuild`, saying why, and the reason goes beside its ⚪: a T3 build serving neither
API the driver speaks would be untested in the open, never failed. The history keeps the
reason, and it replaces what an earlier run recorded of that build; the matrix's newest build
verified is the newest that ran a check. A build tested for the first time, and newer than
any tested before (an older one, re-run or backported, is no news), is marked new, against the
newest build known before it. Red comes first, and the list is split across Slack sections
rather than cut. The notification says whether every harness sends what terma expects, or how
many do not and how many ran no checks.

A field the relay has not classified is never a failure there: the nightly runs the scenarios'
tripwire for one (`failUnclassified`) with `TERMA_E2E_UNCLASSIFIED=note`, so the field is
withheld, as always, and noted, and the harness stays green. Each run writes what it noted to
`report/notes.json`, which both platforms upload, so a key only the Linux machines met is
still said under what is to note. A key is noted with the harness of the scenario that met it
(each `forEach…` helper's build says it, and `Proves`), and weighed against that harness's census alone: one harness withholding `state`
does not hide another meeting it, even on a night the other's census is missing. T3 Code and
the desktop apps, which take no census, are weighed against the census of the agents they run. Pull-request CI leaves it unset, so a pinned build bumped
past a new field fails until the field is classified.

What is to note follows, never red: the fields new tonight that the relay withholds until
someone classifies them, those it has withheld for longer, and each harness's field changes.
What came and what went are signed as a diff signs them (`+key`, `-key`) and coloured: in Slack
each harness's are an attachment with a green bar and one with a red, and in the run's summary
each line has a green or red mark. For each harness's newest build it gives:

- **new surfaces**: surfaces no build had, once each with its keys counted, so a renamed
  span is one line, not one per key
- **new fields**: keys new to their surface, or new to the harness anywhere, in any build the
  night censused, so whatever goes into the catalog is said new the night it does
- **removed fields** and **surfaces no longer sent**: what each build the night censused
  whole for the first time no longer sends, oldest first, each against the build before it,
  the first against the newest older build censused whole: by what it sent tonight, where it
  is censused whole tonight too, and by its earlier nights' whole censuses where its census
  tonight is partial or it was not censused tonight, which the digest says (a removal says the build it went in, where that
  is not the last). Each build is judged on one night, so a key or surface a harness sends
  only sometimes (Claude's `retention_sweep`, Codex's sampled `codex.rollout.persistence.*`)
  can read gone on a night the build before sent it and the new one did not; for Codex the
  source note says whether it is still in the new build's source. Only a whole census is evidence: a partial one is a failed
  run, where keys of an error path come, so a night whose newest build is partial judges the
  whole ones before it, or nothing, and says so. A build is judged once, and only while no
  newer build has a whole census: a re-run that did not reach an error path is no evidence.
  The digest names the builds judged and judged against where they are not the newest and
  the previous one
- **newly withheld fields**: unclassified keys the relay drops;
  classify each in `internal/relay/allow.go`, an agent's capture rules, or as content. Those
  still withheld from before are one reminder line until they are.

For a harness whose source is public (Codex, OpenCode, Pi, OMP, dsh, T3 Code
and Hermes: `Sources` in `sourcelink/sourcelink.go`, one line each, with its tag, the folders
that ship and the language its files are read in, Rust, TypeScript or Python), `-source`
links each of these to the lines of the build's source that name it, read from its release
tag's tarball, and a new build's headline links the comparison of the two tags. Tests, test
modules, comments and documentation are not the build's source. `sourcelink` is a package
of its own so the harness reference's generator can link what it finds too: any name the
source quotes (`Find`), and a passage of a prompt or a tool's description wherever the tree
keeps it, a Markdown file or a template literal (`FindText`); `TERMA_SOURCELINK_LIVE=1 go
test ./sourcelink/ -v` reads a release of each harness and says what it found. A key is
linked beside its surface's name (or the constant that holds it): a line that names a key
belongs to the surface named nearest it in the same function, of all the harness is known to
send, so a generic key leads to its own metric or event, not to every line that says it nor
to another event in the same file; a key named nowhere beside its surface is linked
only if a few lines name it, and a name as common as `model` is left unlinked. A field or
surface gone says which it is: **still in** the new build's source beside its surface (it was
not sent tonight: a condition, a schedule, a scenario) or **gone from** it (removed), with
where the build before named it. Slack shows one link a finding, and none where the links
would cut a section short. A source that cannot be read leaves its findings unlinked, and
the digest says so. Nothing is read on a night with nothing to link.

It also lists capabilities whose result changed, and says so when the census did not run,
did not reach a harness censused within the week or whose census scenarios ran that night,
or did not reach the newest build: the
newest the catalog had, or the newest the night's census scenarios ran (`report/census.json`).
A census that did not run never reads as a
quiet run. The digest goes to the run's summary and its artifacts. Drift never fails a run; a
removed key on a surface terma parses fails its golden.

## Harness Reference

The public reference of what each harness build does and what changed from one build to the
next (`reference/SCHEMA.md`). Profile scenarios (`profile_test.go`) run each build with its own
defaults, none of the suite's settings, against a fixture provider that records every request
(`profile.go`): the system prompt and injected context, tools, model and parameters, cache
breakpoints, headers and betas, side requests, and the build's help. Behaviour probes add how
it retries, compacts, truncates tool output and delegates, and the hooks probe
(`hooks_probe.go`) every hook event the build knows, what each hands a hook and what a hook's
answer does (`TERMA_E2E_PROBES=hooks`); out-of-band captures add its
network egress, what it writes to disk and what its binary says of itself. The run writes
`report/profiles.json`, credentials redacted.

`refgen` normalizes each build's profile (the run's paths, ids, dates and prompt become
placeholders), builds its snapshot with its field census and its capability history, merges
it into the published snapshots (a section the night did not capture keeps the last night's),
compares each harness's versions in order, checks each change against the vendor's changelog,
and writes `docs/harnesses/`. The frequent check (`reference.yml`) runs it for the builds it
captures, and `live.yml`'s `compat` job after compatgen; both write the tree for `compat-matrix`
beside the matrix, and `publish.sh restore` starts each from it.

```sh
make run RUN='^(TestClaudeProfile|TestCodexProfile)$'
go run ./refgen -profiles report/profiles.json -fields report/fields.json -census report/census.json \
  -history ../../docs/compat/history.json -compat ../../docs/compat/compat.json -out ../../docs/harnesses -fetch
```

`-catalog docs/compat/fields.json` takes a census from the field catalog for each build a
whole census saw, for a backfill whose builds were censused on earlier nights. `-now` pins the
time a run stamps, so two runs over the same input write the same bytes. A republish is
incremental where that is cheap: a diff whose two snapshots did not change is kept, an observed
field that one pass over its JSON shows nothing to name is not walked, and a file that already
holds its bytes is not rewritten. `-full` walks and rewrites everything, a full render to
compare a republish with (`TestIncrementalRenderIsAFullOne`). `-timeline-steps` sets how many
steps `timeline.json` and each of its archives hold.

refgen names the machine's paths (`machinepaths.go`: an installed program by its name, Xcode
as `<xcode>`, a home `<home>`, a runner's checkout `<checkout>`) in every observed value it
publishes, and in every snapshot it loads back, so republishing corrects what was published
before a rule. `TestPublishNamesNoMachinePaths` is the guard over the fixtures; to scan a
published tree, or a re-render of one, with the same rules:

```sh
git archive origin/compat-matrix docs | tar x -C /tmp/pub
REFGEN_SCAN_DIR=/tmp/pub/docs/harnesses go test ./refgen -run TestPublishedMachineLeaks -v
```

A build's `config` itemizes every option it reads and every environment variable
(`configschema/`). With `-source`, a public harness's are read from its source at the
release's tag (Codex's `config.schema.json`, Pi's settings schema, OpenCode's
Effect Schema, OMP's `register()` calls, DeepSeek Harness's config catalog, Hermes's
`DEFAULT_CONFIG`, and the variables the code reads), so no capture is needed. Claude Code's and
the Copilot CLI's are read from the bundle at capture time (`settingsfacts.go`): its settings
schema and the variables its JavaScript reads. `TestClaudeProfileBinary` and
`TestCopilotProfileBinary` take only a build's binary facts and signing, no turn, for a backfill
that re-reads many builds' facts quickly; refgen prefers their facts to an earlier scenario's.

The files profile (`TestClaudeProfileFiles`, `TestCodexProfileFiles`, `filetrace.go`) traces
the profile's first turn and a tool turn: every path the build reads, writes, creates, deletes,
renames or looks for, by phase (startup, turn, exit), the programs it starts, the sockets it
listens on and connects to, and whether it touches the fake credentials and sockets planted in
its home and repository (`decoys.go`); refgen publishes it as the snapshot's `filesystem`
section, by platform. Each program started says which commands started it (`parents`), whether
it was the build's own doing or the tool call's (`role`), and, for a well-known command, what it
is for (`purpose`, from `execPurposes` in `filetrace_purpose.go`). The run is a clean room
(`CleanRoom` in `sandbox.go`): no terma setup, hooks, relay or exporter, HOME and the
harness's config folders the sandbox's, `SHELL` the OS's default login shell (`/bin/zsh` on
macOS, `/bin/bash` on Linux), and the network only through the recording proxy. The hooks
probe's recorder is registered for every hook event the build knows, so the build runs as it
does with hooks configured, and the trace drops it (`dropped.hooks`). Linux traces with strace, in the machine image (`make machines`, which
runs the scenarios on the image's builds, or on `MACHINE_CLAUDE_VERSIONS` /
`MACHINE_CODEX_VERSIONS`). macOS traces with Endpoint Security's `eslogger`, which needs root and
Full Disk Access: the suite runs exactly `sudo -n /usr/bin/eslogger …` (a sudoers rule for it and
`/usr/sbin/lsof` alone), directly, or through `TERMA_E2E_ESLOGGER_VIA` (`ssh localhost`, where
Remote Login grants its sessions Full Disk Access and the terminal has none), and samples
sockets with lsof. GitHub's hosted macOS runner lets eslogger run directly, so the macOS jobs
trace there as they run everything else. Where neither tracer can run, the scenarios skip and
say why.
`TestFileTracerCheck` traces a shell script, to check a machine's tracer, and that no eslogger is
left running. `TERMA_E2E_TRACE_DIR` keeps each raw trace (it holds the decoys' fake contents and
the build's environment: never publish it).

```sh
make machines HOST_ARCH=arm64 MACHINE_CLAUDE_VERSIONS=2.1.318 MACHINE_CODEX_VERSIONS=0.166.0 RUN='^(TestClaudeProfileFiles|TestCodexProfileFiles)$'
TERMA_E2E_ESLOGGER_VIA="ssh localhost" make run RUN='^(TestClaudeProfileFiles|TestCodexProfileFiles)$'
```

The desktop apps' profiles (`TestClaudeDesktopProfile`, `TestCodexDesktopProfile`,
`profile_desktop_test.go`, `desktop.go`) run each release of Claude Desktop and of the Codex
app whole, versioned by the app's own release, fetched from its update feed: one first turn
against the fixture provider, the window driven as a person drives it (Claude Desktop through
the accessibility API, `desktop/ui.swift`, built with swiftc; the Codex app through its DevTools
protocol, `cdp.go`), the app's other requests through the recording proxy. When Codex asks
“What type of work do you do?”, the driver clicks Skip and waits for the composer to take
focus. Claude Desktop runs in its third-party inference mode, set up with an organization's
managed preferences. The Codex app signs in with an API key and uses the fixture provider.
Besides the agent's sections
they record how the app started its agent (its command line and environment, read from the
kernel), the app bundle's signature and the agent it bundles or downloads. They change
machine-wide settings (managed preferences, the proxy's CA trusted in the System keychain) and
put them back, so they run only on a CI runner: `TERMA_E2E_DESKTOP_APPS=1` opts in, and every
change they make as root goes through one guard (`rootCommand` in `desktop_root.go`) that refuses
unless the machine is a GitHub-hosted runner (`GITHUB_ACTIONS=true`,
`RUNNER_ENVIRONMENT=github-hosted`) or says it is as throwaway
(`TERMA_E2E_ALLOW_ROOT_CHANGES=1`). A developer's machine only ever runs `sudo -n
/usr/bin/eslogger` and lsof under sudo;
`TERMA_E2E_CLAUDE_DESKTOP_APP_VERSIONS` / `TERMA_E2E_CODEX_DESKTOP_APP_VERSIONS` pick releases
(`latest`, `lastN` or versions the feed lists); `TERMA_E2E_DESKTOP_DEBUG` keeps screenshots,
the window's accessibility tree and the app's logs.

Each build is captured once, whole, when it comes out. `reference.yml` checks every quarter
hour: `reference/new-builds.sh` asks each registry for the builds the reference has yet to
capture whole (a few requests, no build; nothing else runs when there are none): a new release
among each harness's newest five, or one of its newest five published builds whose capture was
partial and whose last attempt (`attempted_at`) is six hours old, until it has made four
attempts. For desktop apps only the latest release in the update feed is eligible.
An npm release counts as out only once npm has its builds for every platform
`TERMA_REFERENCE_PLATFORMS` names (`darwin-arm64 linux-x64`): npm skips a missing optional
platform package without an error, so a capture started earlier would install a build that
cannot run. Until then the check prints a `::notice::` and leaves the release for the next one. An
install that fails anyway is published as not tested, never as broken with terma. It reads the published index through
GitHub's API, so a check queued behind a capture sees what that capture published. Only then does it capture them, everything the suite does with a build: on
macOS, one job a harness, every scenario of the harness's against these builds alone
(`TERMA_E2E_ONLY` and the versions: its profile and probes, its files profile, terma's contracts
and the field census); on Linux, Claude Code's and Codex's relay contracts and files profiles;
and a desktop app's on a machine of its own. The publish job waits for all of them, so a build's
page and changelog are published together with the available checks
(`publish.sh publish-reference`). A capture any scenario of which failed (its profile, a files
profile, the field census), or a job of it that did not finish, is marked `partial` in the
index. `reference/capture-args.sh` passes `-attempted` for every build. It adds `-unfinished`
when a required platform lacks matching rows in `compat.json` or the macOS result lacks a
matching profile. It reads both flat and nested downloads. A
capture scenario (`Test<Harness>Profile…`, `Test<Harness>Probe…`) that fails before it records
anything still leaves its profile of the build, failed (`scenarioOfBuild`).

Slack announces a release only after a complete first turn and a compatibility verdict.
Every recorded check must have passed or failed, including the last verified release's
checks on each platform and the required desktop checks. A check removed from
`Capabilities` (`compat.go`) stops being required. A post leads with any model the build names
that its vendor has not listed yet (`refgen/sightings.go`). The post gives the pass count, any failed
checks and the changes since the last complete profile. A failed check is a result worth
reporting. An unfinished profile or missing checks keep the release pending. The same
retry limits apply to missing checks. Running out of attempts never sends an incomplete
post: Slack gets a note that the release is held, why, and how to run it by hand
(`refgen/held.go`). A pending build that leaves the retry window stays on the site without a post.

A new model does not wait for a release post. `new-models.yml` watches the newest Claude Code
build, the model lists in Codex's and the vendors' SDK source, the vendors' docs and APIs and the public catalogs, and posts a model the
first time one of them names it (`modelref/SCHEMA.md`, "Watching for new models").

T3 runs a first turn through both Codex and Claude Code against local providers. The main
request shows Codex. `behavior.claude` holds Claude Code's request, model, tools, prompt and
caching. `behavior.orchestration` records T3's API and both agent versions. A comparison needs
both turns on both releases and a relay result on the new one. To establish a baseline when
older captures exhausted their retries, run the Harness Reference workflow with two builds
together (for example `t3=0.1.15,0.1.16`). Clear `publish` to preview without posting.

A broken test setup leaves the affected checks marked as not run and still fails the test
job. Global mode uses the same account fixture throughout setup and advances its policy
revision. For failed checks the post shows the platform, any recorded symptom and a link
to the run. Only include fixed descriptions of observed symptoms in `checkFailure`. Logs
can contain local paths, account data and session IDs.

Each desktop build gets a fresh macOS runner. This keeps the test certificate and app state
local to that build and preserves other captures if one times out. The app launches from
a temporary copy so an automatic update on quit leaves the downloaded bundle intact for
inspection and relay tests. Desktop checks are keyed by the agent version the app runs. The Codex app job runs
`TestRelayCodexDesktop` and `TestRelayCodexDesktopResumedElsewhere` with its bundled binary,
including builds never released separately. The Claude app job runs `TestRelayClaudeDesktop`
with the Claude Code version pinned by that release. Agent captures also run their desktop checks
(`TERMA_E2E_ONLY=claude` includes `claude-desktop`). The publish job shares a concurrency
group with Model Reference so only one job pushes `compat-matrix` at a time.

A build is tested when it comes out, which is when it can stop sending what terma expects, and
terma's own changes are tested by CI: nothing else runs on a schedule. A harness the frequent
check does not watch (omp, Hermes) is tested by `live.yml`, by hand. Terma's checks alone never
begin a build's page (`refgen`).

## Model Reference

The same for the models the harnesses run on (`modelref/SCHEMA.md`, published as
`docs/models` on `compat-matrix`, shown at terma.ai/models and terma.ai/m/<model>). Every
quarter hour `models.yml` runs `modelref`, which reads Anthropic's, OpenAI's, Google's and xAI's
model docs as Markdown, models.dev and OpenRouter, and each vendor's API where its key is set
(`ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, `GEMINI_API_KEY`, `XAI_API_KEY`); probes each model it has
not probed with small requests that change one parameter each (`modelref/probe_vendors.go`), and
every model once a day; joins the Harness Reference for the harnesses that use each model; and
writes each model's facts, notes against the model before it in its family, and a timeline of
what changed. A run that finds nothing new writes the same bytes, so `publish.sh publish-models`
commits only on change; a source not read (an outage) or a probe not answered keeps what it said
before. A new model waits for limits, notes and a complete API probe before Slack posts
the accepted and rejected parameter counts and links to the breakdown. Missing keys or
incomplete probes leave the announcement pending in `probes.json`. The X post's text is in
the run's summary.

```bash
git archive origin/compat-matrix docs/models | tar -x -C /tmp/ref
go run ./modelref -out /tmp/ref/docs/models -probe none \
  -harnesses https://raw.githubusercontent.com/miradorlabs/terma-cli/compat-matrix/docs/harnesses
```

## Relay restarts

`TestRelayClaudeMidTurn` and `TestRelayCodexMidTurn` stop the relay at a session's second
model request and hold the reply for longer than Claude Code's five-second export. Every
run proves the upgrade: a hook-started relay asked to make way is followed at once by the
relay that takes its place, and the session arrives whole. `TERMA_E2E_RELAY_COMPARE=1`
runs the whole comparison instead, each of `killed` and `replaced` under each way the
relay runs: started by hooks, or kept by launchd or systemd as the service definitions
ask (emulated: a failed relay is started again at once once it ran 5 seconds, or 5
seconds after it exits). A killed relay loses what the agent exports before another
starts, so those cells fail by design; what they lost is the measurement.

## Chaos

`make chaos`, from the repository root, runs the real `terma` binary while parts of it and of
its cloud fail at random. It needs no agent, account, credential or Docker, and does not run on
Windows.

```sh
make chaos                                    # a new seed, 2 minutes, every fault
make chaos SEED=4711 FOR=5m                   # deal the faults of an earlier run again
make chaos FOR=20s FAULTS=relay_sigkill       # one fault, or several separated by commas
```

Three workers run agent sessions: hooks as an agent calls them, log and trace exports through
the relay (about one log export in eight is 600 KB) and real git commits. Meanwhile two lanes
deal faults from a shuffled deck, holding back a fault that needs a part another one is using. A
seed fixes the order and length of the faults, not how processes interleave, so a rare failure
can need several replays. The faults are listed in `chaos_faults_test.go`: add one there with
the parts it occupies, and have it return whether it took effect.

The fake cloud fails the way mirador-platform's gateways do, as read from their source: a
refresh kills the old access token before the new one is stored, so a refresh that then fails
leaves neither working; after the token cache is lost, ingest and account calls answer 503 and
then 401 until the next refresh, while coach guides and notifications answer 401 at once; ingest
refuses a body over 4 MiB with a 400; errors to a protobuf client are protobuf.
`chaos_platform_test.go` holds these answers and those of what stands between terma and the
platform: a proxy's HTML 502, a block page sent with a 400, 403, 405 or 451, and a network's
sign-in page sent with a 200 or a redirect. When a gateway changes how it fails, change it there.

When the faults stop, the run waits up to 90 seconds for terma to catch up. A hook that cannot
write to the queue leaves its event in the repository's `.git`, and the next hook there sends it,
so while records are missing the run starts a session in every worker's repository. Then it checks:

| check | what must hold |
|---|---|
| `no_silent_loss` | every record the relay accepted arrives, and every hook event arrives or is counted as lost |
| `never_signed_out` | no fault removes a sign-in whose session is still live |
| `accounts_stay_apart` | each record goes to its own user's project, with that user's token |
| `no_token_reuse` | no replaced refresh token is presented once its replacement was used |
| `hooks_never_fail`, `hooks_never_block` | every hook exits 0 within 10 seconds |
| `commits_never_fail`, `commits_stamped` | every commit succeeds, and one of an agent's edit carries its session's trailer |
| `setup_recovers` | `terma setup` works during and after faults |
| `flushes_stay_few` | at most 10 flushes over a second old run at once |
| `relay_comes_back`, `no_leftover_processes` | one relay answers at the end, and no flush is left running |
| `repositories_untouched` | nothing but the workers' own files appears in their repositories |
| `faults_land` | with `FAULTS` set, each named fault took effect at least once |

Repeated records, records accepted while signed out, and hook times under the limit are reported
without failing the run.
The report goes to `report/chaos.md` and `report/chaos.json`. The nightly run is
`.github/workflows/chaos.yml`; start it by hand to replay a seed.

## Versions

Each scenario runs against the installed binary and the last three releases
(`TERMA_E2E_CLAUDE_VERSIONS`, `TERMA_E2E_CODEX_VERSIONS`, and each harness's own: `installed`,
`lastN`, `checked`, or a comma list), oldest first. `checked` is: the
newest release the history at `TERMA_E2E_CHECKED` has a pass or a failure of on this platform
(the Linux machine job's rows say nothing of what macOS checked), and every release since. It
keeps terma tested on the build people run, and judges what is new against it on the same
night. Of a burst of more than five releases between nights, only the newest five are tested,
and the next night starts from the newest. Where the history has no release of a harness on
this platform, or cannot be read, it is the last three, and the report says why. Version lists come from the npm registry;
binaries come from Claude Code's download service (manifest checksum) and
Codex's GitHub release tarballs (CLI and code-mode host), cached under `versions/`. A recording shim in
front of `terma` keeps every hook payload each build sends, so payload shapes
are golden files too. The complete Codex installation matters: the companion host makes file-edit hooks
work on 0.153.3 and 0.153.4 too. Missing edit events fail the attribution contract;
they must not count as a pass for an assumed unsupported version.

OpenCode's list holds both majors: OpenCode 1 is published as `opencode-ai`, OpenCode 2 as
`@opencode/cli`, and a build is fetched from its major's package. OpenCode 2 shares OpenCode 1's
config and data folders and database, so every OpenCode process runs with the four XDG folders
set inside the sandbox, and OpenCode 2 runs nowhere else. Its `opencode run` gets
`--standalone`, a private server; only `TestOpenCodeBackgroundService` starts the background
service, and it stops it. CI runs OpenCode's scenarios in two shards, `opencode-1` and
`opencode-2`, each with its major's oldest supported build and its latest.

## Adding a harness

One driver file (start it, get past its dialogs, send a prompt, exit), one
test file with the contracts the matrix row promises, and golden files. Codex
uses `codex exec` for the API route, the developer's `~/.codex/auth.json`
copied into the scratch `CODEX_HOME` for the ChatGPT route, and terma's machine-wide
`CODEX_HOME/hooks.json`, which setup approves in the scratch config's `[hooks.state]`.

`TestMachineHooks*` covers where those hooks record: beside a repository's own Claude
Code, Codex and git hooks; the listed origin from a subdirectory, a differently named
checkout, its ssh and https forms and linked worktrees; nothing in a same-named folder
with another origin, a fork, a repository with no origin or a folder outside git; and a
Codex thread resumed into an unlisted repository.

## Cursor

`terma setup` offers Cursor as Coming Soon and writes no Cursor hooks, so every Cursor
scenario below is recorded as not run until it does.

`TestCursorHookDelivery` needs no provider credentials: it sends synthetic payloads
through installed hooks and the real Terma binary to the loopback OTLP receiver,
checking ordering, private-content exclusion and the kill switch. Run it with
`TERMA_E2E=1 TERMA_E2E_BINARY=../bin/terma go test -run '^TestCursorHookDelivery$' .`.

`TestCursorCLITurnObservations` runs two turns in one conversation through the
real CLI, checks installed hooks and their optional token snapshots against
OTLP delivery, and verifies the resulting commit attribution. It needs
`CURSOR_API_KEY` (a CLI key, not a team admin API key); missing credentials or a
missing binary are explicit skips. The CLI runs with a scratch home and repository.

```sh
# Build the root binary locally first: make build
TERMA_E2E=1 TERMA_E2E_BINARY=../bin/terma \
  TERMA_E2E_CURSOR_BINARY=/absolute/path/to/cursor-agent \
  go test -v -run '^TestCursorCLITurnObservations$' .
```

Supply the key through the environment, never a command argument. This verifies
CLI collection only, not plan classification, billing reconciliation, full token
coverage or IDE behavior. The same hooks serve the IDE;
its authenticated check remains manual.


`TestCursorBillingSession` is the narrower conversation-billing check: two real
file edits with the same resumed conversation, plus delivered session/account
identity. It does not require per-turn hooks. On 2026-09-16 this passed with CLI
`2026.09.10-fd3934a`; the strict turn-hook scenario failed because headless Cursor
emitted only lifecycle hooks. This is recorded as a provider coverage gap.

Set `TERMA_E2E_CURSOR_CAPTURE=report/cursor-billing-validation/session.json` when
running that test to save a private capture and the synthetic CLI responses.
The standalone billing importer (outside this repository) accepts this capture
and joins it to team billing using a separate `CURSOR_ADMIN_API_KEY`. A successful
capture can contain fewer lifecycle snapshots than CLI invocations; neither
lifecycle generations nor observation counts are a reliable turn counter.


`TestCursorInteractiveTurnObservations` runs two prompts in one pseudo-terminal
session and checks the same strict hook/token/order/file/commit contracts. It
passed on `2026.09.10-fd3934a` on 2026-09-16. The shared assertion waits for both
Stops to reach the receiver, because raw shim capture precedes detached delivery.
Use `make run RUN='^TestCursorInteractiveTurnObservations$'` (and the optional
binary/capture variables above). The inspected `--print` runner lacks the local
turn-hook invocations present in the interactive UI; the headless test remains a
separate regression check.

## Sandbox setup

Each sandbox runs `terma setup --project … --harness claude,codex --yes --no-browser
--relay-service off` with a local account fixture that supplies the developer login,
project list, and collection policy. Setup runs from the recording shim's path, since
the hooks it writes call terma by absolute path; the relay it starts and its check-in
are cleared before the scenario. The relay forwards only agents the profile records,
and setup records only Claude Code and Codex, so relay scenarios for other agents
record them in the profile themselves. Each scenario points its exporter separately, with a dummy key for the
loopback receiver. Account hosts are persisted in the private profile so relay
services load the same scoped policy after a restart. No real provider credentials
are needed for the deterministic telemetry scenarios.
Terma setup subprocesses have a 30-second deadline, so a login regression fails
promptly rather than consuming the entire suite timeout
(`TestSandboxSetupWithoutProviderCredentials` checks this offline).
