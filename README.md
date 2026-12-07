<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/terma-logo-dark.svg">
    <img src="docs/assets/terma-logo-light.svg" alt="terma" width="200">
  </picture>
</p>

The `terma` CLI connects coding agents to [Terma](https://terma.ai) and stamps the commits they produce so agent spend can be traced to shipped code. It supports Claude Code, Codex, GitHub Copilot, [OMP](https://github.com/can1357/oh-my-pi), Antigravity, Grok Build, OpenCode, [Pi](https://pi.dev), and Muse Code.

## Install

Install `terma`, then run `terma setup` once.

**macOS and Linux** (installs to `~/.local/bin`, no `sudo` required):

```bash
curl -fsSL https://terma.ai/install.sh | bash
```

**Windows** (PowerShell):

```powershell
irm https://terma.ai/install.ps1 | iex
```

**Homebrew** (macOS and Linux):

```bash
brew tap miradorlabs/tap
brew trust miradorlabs/tap
brew install terma
```

**npm**:

```bash
npm install -g @miradorlabs/terma
```

**Nix**:

```bash
nix profile install github:miradorlabs/nix-terma
```

For Home Manager configuration, see [miradorlabs/nix-terma](https://github.com/miradorlabs/nix-terma).

**Releases / source**: Download pre-built binaries from [Releases](https://github.com/miradorlabs/terma-cli/releases), or build from a clone with `make install`.

## Setup

```bash
terma setup
```

`terma setup` signs you in through your browser, connects your Terma project, configures your selected coding agents, and starts the local relay. Restart any running agents afterward, then verify with `terma doctor`.

For headless or CI environments, pass a project server key via `TERMA_API_KEY` (see the [headless setup guide](https://docs.terma.ai/cli/headless-setup)):

```bash
TERMA_API_KEY=ter_srv_… terma setup --yes
```

## Commands

```bash
terma setup       # sign in, select agents, and write machine-wide hooks
terma projects    # show your project and what its policy collects
terma history     # upload past coding agent sessions
terma doctor      # check setup, routing, and delivery
terma update      # install the latest release
terma teardown    # undo setup on this machine (--sign-out also signs out)
```

## Details

- **Collection & privacy:** Only repositories matched by your project's collection policy leave your machine; uncollected repositories and folders outside git are dropped locally. Nothing is written into your repository's working tree or committed files (git hooks live in `.git/hooks` only).
- **Updates:** `terma` updates itself automatically in the background (except Nix and Windows installs). Manage automatic updates with `terma update --auto off|on|status`.
- **Installer options:** `install.sh` and `install.ps1` support `TERMA_INSTALL_DIR`, `TERMA_VERSION=vX.Y.Z`, and `TERMA_NO_MODIFY_PATH`.
- **More docs:** See the [agent-facing CLI guide](https://terma.ai/cli/llms.txt).

## License

MIT — see [LICENSE](LICENSE).
