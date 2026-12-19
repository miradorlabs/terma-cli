<p align="center">
  <a href="https://terma.ai">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset="docs/assets/terma-hero-dark.svg">
      <img src="docs/assets/terma-hero-light.svg" alt="terma cli: Every agent session, connected to Terma." width="896">
    </picture>
  </a>
</p>

<p align="center">
  <a href="https://github.com/miradorlabs/terma-cli/releases/latest"><img src="https://img.shields.io/github/v/release/miradorlabs/terma-cli?style=flat&amp;label=release&amp;color=6b4fe0&amp;labelColor=21262d" alt="Latest release"></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/miradorlabs/terma-cli?style=flat&amp;label=go&amp;color=1d5c96&amp;labelColor=21262d" alt="Go version"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/miradorlabs/terma-cli?style=flat&amp;label=license&amp;color=30363d&amp;labelColor=21262d" alt="MIT license"></a>
  <a href="#install"><img src="https://img.shields.io/badge/platforms-macOS%20%C2%B7%20Linux%20%C2%B7%20Windows-30363d?style=flat&amp;labelColor=21262d" alt="Platforms: macOS, Linux, Windows"></a>
  <a href="https://github.com/miradorlabs/terma-cli/releases"><img src="https://img.shields.io/badge/verified-Ed25519%20%C2%B7%20Attested-1f6f43?style=flat&amp;labelColor=21262d" alt="Verified: Ed25519 signed and GitHub attested"></a>
</p>

<p align="center">
  <a href="#supported-agents">Agents</a> &middot;
  <a href="#why">Why</a> &middot;
  <a href="#install">Install</a> &middot;
  <a href="#setup">Setup</a> &middot;
  <a href="#commands">Commands</a> &middot;
  <a href="#on-your-machine">On your machine</a> &middot;
  <a href="#contributing">Contributing</a> &middot;
  <a href="https://terma.ai">terma.ai &#8599;</a>
</p>

`terma` is the open-source CLI for [Terma](https://terma.ai). Run `terma setup` once to connect the coding agents you already use across your whole machine, capturing each session's turns, tool calls, edited files, and token usage. Inside Terma, you can review and replay runs, see where a session went in circles, track your prompts, models, and tools, and keep an eye on plan limits. Terma's insights also score your sessions over time, highlight which prompts land on the first try, call out what to try differently (linked back to the exact turns), and suggest skills and MCP servers for instructions you keep repeating.

## Supported agents

<p>
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/terma-agents-dark.svg">
    <img src="docs/assets/terma-agents-light.svg" alt="Supported agents. macOS, Linux, Windows: Claude Code, Codex, GitHub Copilot, OMP, Antigravity (agy), Grok Build (grok), OpenCode, Pi, Muse Code." width="896">
  </picture>
</p>

<sub>Links: <a href="https://github.com/can1357/oh-my-pi">OMP</a> &middot; <a href="https://pi.dev">Pi</a></sub>

## Why

You used to learn from code review. Now coding agents write much of the code, and nobody reviews how you worked with them: where a session drifted, what burned tokens and retries, or which habits actually pay off. `terma` sends your real sessions to Terma in the background without changing how you work:

- **A review after every session:** See what went well, where a session lost time and tokens, and what to do differently next time, linked back to the underlying turns so you don't have to reread whole transcripts.
- **Spot what actually works:** Find which opening prompts land on the first try without corrections, catch instructions you keep repeating across sessions (with skill and MCP suggestions to match), and track how your workflow improves over time.
- **Stay ahead of plan limits:** Follow usage, spend, and reset windows across connected plans in one place before a limit stops you mid-task.
- **One setup across every agent:** Switch freely between Claude Code, Codex, GitHub Copilot, and the rest of the supported agents (or import past sessions with `terma history upload`), with no per-repo configuration.
- **Fast, local, and reversible:** Uncollected repos are dropped locally before export, optional commit stamping runs in under 50 ms with zero network calls (leaving human-only commits untouched), and `terma teardown` undoes setup anytime.

## Install

**macOS / Linux** (POSIX `sh`, installs to `~/.local/bin`, no `sudo`, verifies `checksums.txt`):

```bash
curl -fsSL https://terma.ai/install.sh | bash
```

**Windows** (PowerShell, installs to `%LOCALAPPDATA%\Programs\terma`, user `PATH` only):

```powershell
irm https://terma.ai/install.ps1 | iex
```

Both scripts accept `TERMA_INSTALL_DIR`, `TERMA_VERSION=vX.Y.Z`, and `TERMA_NO_MODIFY_PATH`.

**Homebrew** (macOS / Linux):

```bash
brew tap miradorlabs/tap
brew trust miradorlabs/tap
brew install terma
```

**Nix** (flake and Home Manager module at [miradorlabs/nix-terma](https://github.com/miradorlabs/nix-terma)):

```bash
nix profile add github:miradorlabs/nix-terma
```

On Lix or Nix before 2.30, use `nix profile install github:miradorlabs/nix-terma`.

**npm** (shim that adds Node startup overhead in git hooks; prefer a native binary when stamping commits):

```bash
npm install -g @miradorlabs/terma
```

**Releases / source:** Static binaries, `checksums.txt`, and Ed25519 signatures (`checksums.txt.sig`) are published on [Releases](https://github.com/miradorlabs/terma-cli/releases) with GitHub build provenance (`gh attestation verify <file> --owner miradorlabs`). To build from a clone: `make install`.

## Setup

```bash
terma setup
```

`terma setup` authenticates via browser PKCE, binds your personal project, configures the selected agents, writes machine-wide hooks, and starts the local `127.0.0.1` relay. Restart any running agents afterward and verify with `terma doctor`.

Non-interactive / CI setup (project server key with **Ingest only** scope; see the [headless setup guide](https://docs.terma.ai/cli/headless-setup)):

```bash
TERMA_API_KEY=ter_srv_… terma setup --yes --harness claude,codex
```

With `terma setup --harness`, Terma configures the listed agents and leaves previous selections in place. To remove an agent, run `terma setup` interactively and clear its checkbox.

Useful setup flags: `--no-browser` (print login URL), `--device-auth` (on a remote machine: open the printed URL in any browser and type the 6-character code it shows), `--relay-service off` (start relay on demand instead of as a background service), `--print-config` (emit agent config for declarative config managers without signing in or writing files).

## Commands

```bash
terma setup                # sign in, select agents, and configure hooks/relay
terma projects             # show your project and what its policy collects
terma history upload       # upload past sessions (also: status, pause, resume)
terma doctor               # verify sign-in, hooks, relay, and delivery end to end
terma update               # install the latest release or refresh hooks/services (--check, --auto)
terma teardown             # undo setup on this machine (--sign-out also revokes sign-in)
```

## Coach (experimental)

Type `terma on` in an agent or run `terma notifications on` in a terminal. Both use the same machine-wide opt-in. If you previously enabled notifications, the coach is already enabled. Set `TERMA_NOTIFICATIONS=off` or `TERMA_COACH=off` to keep it off without changing your saved preference. Server feedback notes are paused for everyone in this experimental build (`ServerNotes=false`).

Use `terma coach nudges [guide|balanced|quiet]` or `TERMA_COACH_NUDGES` to adjust nudge frequency (default `balanced`).

Selecting Cursor installs hooks without configuring a separate relay exporter. Cursor hooks still record events such as tool calls and completed subagents under the project's collection policy.

The coach watches structural signals in each session (a big turn, repeated failures, loops, a write that is reverted and repeated, an Esc interrupt, a code change finished without a test run) and asks the agent for one short Terma line when one fits. Type `terma snooze` or `terma off` as a whole message to pause or stop it. The habits of people you follow are listed in the session-start rules, within a small fixed budget that rotates across sessions when you follow many people. Every coach hint also names one followed habit that matches its signal (a plan habit for a big turn, a narrow-test habit for a failure or an untested change), rotating so the same habit isn't repeated turn after turn, and the visible notice names it too. When it plausibly fits, the Terma line opens with it, e.g. "@theo normally writes a 3-line plan before touching more than one file — worth trying here." `terma stats` counts a habit as used when a reply credits it that way.

```bash
terma follow         # list who you follow; the default follows come from the habit packs (today the demo developer @theo)
terma unfollow @theo # back to the base coach (remembered)
terma follow @theo   # follow @theo again (the bare handle `theo` works too)
terma stats          # nudges, how often the line was written, snoozes, helped rate, ~token cost
```

Additional commands (omitted from `terma --help`; run any with `--help` for flags):

```bash
terma status               # quick, offline view of sign-in, repo admission, hooks, and agents
terma agents               # list recognized agents, OS support, and connection status (--json)
terma route explain [path] # check locally whether a repo/path is collected and why
terma tools <list|install> # inspect user-level skills/MCP servers or install skills
terma notifications <cmd>  # on | off | snooze [1h|today|1w] | status (experimental)
terma config <subcommand>  # manage profiles and config (profiles | show | use | set)
terma spool flush          # deliver queued local events to Terma now
terma version              # print the terma version (also terma --version)
```

### In-agent notifications (experimental)

While server notes are paused, these commands control the coach. Session recording follows your project's collection policy independently.

Send any of these as a standalone message in an agent chat (applies machine-wide across all agents and sessions):

```text
terma on                   # opt in (or resume from snooze)
terma off                  # opt out (also: terma stop, terma mute)
terma snooze [1h|today|1w] # pause (default: until tomorrow)
terma status               # check the current state
```

From a terminal, use the same verbs with `terma notifications`, for example `terma notifications snooze 1h`.

## On your machine

- **Data boundaries:** Policy filtering runs locally before export. Only repositories matched by your project's collection policy leave the machine; uncollected repos and directories outside git are dropped locally (unless your policy collects everything).
- **Repo hygiene & hooks:** `terma` never writes to a repository's working tree or committed files. When commit stamping is enabled, hooks are installed per-repo in `.git/hooks` only, chain any existing hook (`<name>.pre-terma`), make zero network calls (`prepare-commit-msg` stays under 50 ms), and become inert no-ops if `terma` is removed. Set `TERMA_HOOKS=0` to disable hooks for a shell or process.
- **State & credentials:** Credentials live in the OS keychain (indexed under `~/.config/terma` or `%APPDATA%\terma`; `--insecure-storage` opts into plaintext). Runtime state, local queue, and relay token live under `~/.local/state/terma` (`%LOCALAPPDATA%\terma`).
- **Auto-updates:** Background updates verify the Ed25519-signed `checksums.txt.sig` for the release tag before replacing the binary (disabled on Nix and Windows; opt out via `terma update --auto off`).
- **More docs:** [Agent-facing CLI guide](https://terma.ai/cli/llms.txt).

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Report vulnerabilities privately as [SECURITY.md](SECURITY.md) describes. Release notes are on [Releases](https://github.com/miradorlabs/terma-cli/releases).

## License

MIT. See [LICENSE](LICENSE).
