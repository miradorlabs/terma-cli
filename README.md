<p align="center">
  <a href="https://terma.ai">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset="docs/assets/terma-hero-dark.svg">
      <img src="docs/assets/terma-hero-light.svg" alt="terma cli — Every agent session, connected to Terma." width="896">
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
  <a href="#install">Install</a> &middot;
  <a href="#setup">Setup</a> &middot;
  <a href="#commands">Commands</a> &middot;
  <a href="#on-your-machine">On your machine</a> &middot;
  <a href="#contributing">Contributing</a> &middot;
  <a href="https://terma.ai">terma.ai &#8599;</a>
</p>

Single static Go binary that connects coding agents to [Terma](https://terma.ai) via a local loopback relay and optional git commit trailers (`Agent-Session-Id` / `Agent-Tool`).

> [!IMPORTANT]
> `terma` 0.4.x+ routes session data to your personal organization's default project only (multi-org routing is not supported — use the latest `0.3.x` release if you need to record for other organizations). Upgrading from `0.3.x` requires re-running `terma setup`.

## Supported agents

<p>
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/terma-agents-dark.svg">
    <img src="docs/assets/terma-agents-light.svg" alt="Supported agents — macOS, Linux, Windows: Claude Code, Codex, GitHub Copilot, OMP. macOS, Linux: Antigravity (agy), Grok Build (grok), OpenCode, Pi, Muse Code." width="896">
  </picture>
</p>

<sub>Links: <a href="https://github.com/can1357/oh-my-pi">OMP</a> &middot; <a href="https://pi.dev">Pi</a></sub>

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

**npm** (shim — adds Node startup overhead in git hooks; prefer a native binary when stamping commits):

```bash
npm install -g @miradorlabs/terma
```

**Releases / source:** Static binaries, `checksums.txt`, and Ed25519 signatures (`checksums.txt.sig`) are published on [Releases](https://github.com/miradorlabs/terma-cli/releases) with GitHub build provenance (`gh attestation verify <file> --owner miradorlabs`). To build from a clone: `make install`.

## Setup

```bash
terma setup
```

`terma setup` authenticates via browser PKCE, binds your personal project, configures the selected agents, writes machine-wide hooks, and starts the local `127.0.0.1` relay. Restart any running agents afterward and verify with `terma doctor`.

Non-interactive / CI setup (project server key with **Ingest only** scope — see the [headless setup guide](https://docs.terma.ai/cli/headless-setup)):

```bash
TERMA_API_KEY=ter_srv_… terma setup --yes --harness claude,codex
```

Useful setup flags: `--no-browser` (print login URL), `--device-auth` (on a remote machine: open the printed URL in any browser and type the 6-character code it shows), `--relay-service off` (start relay on demand instead of as a background service), `--print-config` (emit agent config for declarative config managers without signing in or writing files).

## Commands

```bash
terma setup                # sign in, select agents, and configure hooks/relay
terma projects             # show your project and what its policy collects
terma history              # upload past coding agent sessions
terma doctor               # verify sign-in, hooks, relay, and delivery end to end
terma update               # install the latest release (or refresh local hooks/services)
terma teardown             # undo setup on this machine (--sign-out also revokes sign-in)
terma route explain [path] # check locally whether a repo/path is collected and why
```

## On your machine

- **Data boundaries:** Policy filtering runs locally before export. Only repositories matched by your project's collection policy leave the machine; uncollected repos and directories outside git are dropped locally (unless your policy collects everything).
- **Repo hygiene & hooks:** `terma` never writes to a repository's working tree or committed files. When commit stamping is enabled, hooks are installed per-repo in `.git/hooks` only, chain any existing hook (`<name>.pre-terma`), make zero network calls (`prepare-commit-msg` stays under 50 ms), and become inert no-ops if `terma` is removed. Set `TERMA_HOOKS=0` to disable hooks for a shell or process.
- **State & credentials:** Credentials live in the OS keychain (indexed under `~/.config/terma` or `%APPDATA%\terma`; `--insecure-storage` opts into plaintext). Runtime state, local queue, and relay token live under `~/.local/state/terma` (`%LOCALAPPDATA%\terma`).
- **Auto-updates:** Background updates verify the Ed25519-signed `checksums.txt.sig` for the release tag before replacing the binary (disabled on Nix and Windows; opt out via `terma update --auto off`).
- **More docs:** [Agent-facing CLI guide](https://terma.ai/cli/llms.txt).

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Report vulnerabilities privately as [SECURITY.md](SECURITY.md) describes. Release notes are on [Releases](https://github.com/miradorlabs/terma-cli/releases).

## License

MIT — see [LICENSE](LICENSE).
