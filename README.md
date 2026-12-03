<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/terma-logo-dark.svg">
    <img src="docs/assets/terma-logo-light.svg" alt="terma" width="200">
  </picture>
</p>

The `terma` cli connects coding agents to [Terma](https://terma.ai), then stamps the commits
they produce so agent spend can be traced to shipped code. It supports **Claude Code**
(CLI and Desktop), **Codex** (CLI and Desktop), **GitHub Copilot** (CLI and VS Code),
**[OMP](https://github.com/can1357/oh-my-pi)**, **Antigravity** (the `agy` CLI 1.2.4 or later, on macOS and Linux),
**Grok Build** (xAI's `grok` CLI 1.0.92 or later, in beta, on macOS and Linux), **OpenCode**
(1.16.0 or later, or 2.0.0 or later, in beta, on macOS and Linux) and **[Pi](https://pi.dev)**
(1.5.0 or later, in beta, on macOS and Linux).

## Get started

Install terma one of these ways, then run `terma setup` once.

**Installer script** (macOS and Linux). Installs to `~/.local/bin`, without sudo, and
verifies `checksums.txt`. terma keeps it up to date by itself (see [Updates](#updates)).
When `~/.local/bin` is not on your PATH, the installer adds it in your shell's startup
files, so new terminals find `terma`, and prints the `source` command that puts it on
PATH in the terminal you installed from: run that first.

```bash
curl -fsSL https://terma.ai/install.sh | bash
# run the `source …` command it printed, if any, then:
terma setup
```

**Installer script** (Windows). Installs to `%LOCALAPPDATA%\Programs\terma`, without
administrator rights, verifies `checksums.txt`, and adds that folder to your user PATH (never
the machine's), so new terminals find `terma`, and so does the PowerShell you run it in. It
runs in Windows PowerShell 5.1 and PowerShell 7, and takes the same `TERMA_INSTALL_DIR`,
`TERMA_VERSION` and `TERMA_NO_MODIFY_PATH` as the script above. In PowerShell:

```powershell
irm https://terma.ai/install.ps1 | iex
terma setup
```

From Command Prompt, `powershell -NoProfile -ExecutionPolicy Bypass -Command "irm https://terma.ai/install.ps1 | iex"`
installs the same way; open a new terminal before `terma setup`, since the PATH of the one you
ran it from does not change.

**Homebrew** (macOS and Linux). terma keeps it up to date through the Homebrew that owns it
(see [Updates](#updates)); `terma update` runs `brew upgrade terma` there at once.

```bash
brew tap miradorlabs/tap
brew trust miradorlabs/tap     # once; Homebrew will not load an untrusted tap
brew install terma
terma setup
```

**npm**. terma keeps a global install up to date in place, as the installer script's,
replacing the package's binary (see [Updates](#updates)); `npm ls -g` shows the version npm
last installed until your next `npm i -g`. When a newer release is out, `terma update` runs
`npm install -g @miradorlabs/terma@latest` through the npm that owns it. A project's own
dependency is upgraded in that project. The npm shim adds Node's startup time to every commit, so prefer
the installer script or Homebrew where terma runs inside git hooks.

```bash
npm install -g @miradorlabs/terma
terma setup
```

**Nix and Home Manager** (NixOS, Linux and macOS). The
[miradorlabs/nix-terma](https://github.com/miradorlabs/nix-terma) flake packages each
release. Its Home Manager module installs terma and writes the hooks and extensions that
hold no secrets, for the agents you turn on:

```nix
# flake.nix: inputs.nix-terma.url = "github:miradorlabs/nix-terma";
# home.nix, with nix-terma.homeManagerModules.default imported:
programs.terma = {
  enable = true;
  agents.claude.enable = true;
  agents.codex.enable = true;
};
```

After `home-manager switch`, run `terma setup` once. It signs in, starts the local relay
and writes the files that hold the relay's token, which Home Manager leaves writable. The
files Home Manager made read-only are left as they are. Without Home Manager,
`nix profile install github:miradorlabs/nix-terma` installs terma alone. To manage agent
configs with another tool, `terma setup --print-config` prints them. The flake's README
lists the rest of its options.

**Direct download or source**. Binaries are on
[Releases](https://github.com/miradorlabs/terma-cli/releases), with checksums; on macOS and
Linux, terma keeps a downloaded release up to date by itself. From a clone of this
repository, `make install` builds terma; a build between release tags is never updated
until `terma update --force` replaces it with the latest release. On Windows, download each
new release from Releases: terma does not update in place there yet.

```bash
make install
terma setup
```

The installer script takes `TERMA_INSTALL_DIR` to change the destination,
`TERMA_VERSION=vX.Y.Z` to pin a release, and `TERMA_NO_MODIFY_PATH` (set to anything,
even empty) to leave your shell's startup file alone. It is POSIX `sh`, so `| sh` works too.

`terma setup` signs you in once through your browser with your Terma account, then asks:

1. **Projects**: one checklist of your organizations' projects. With only a personal organization
   there is nothing to ask; Personal is always kept.
2. **Coding agents**: the ones installed on this machine are preselected.

It then points your agents at terma's local relay, writes their machine-wide hooks, and tells
you of any policy conflict: a repository two projects' policies both list. `terma doctor`
shows the routing order, most recently updated policy first and Personal last, which
changes whenever a project updates its policy.
Restart any agent that was already running so it loads the new configuration, then check
the result:

```bash
terma doctor
```

No browser on the machine, such as CI or an ephemeral VM? Sign in with a project server key
instead: see [Scripted and headless setup](#scripted-and-headless-setup).

## How it works

```mermaid
flowchart LR
  agent["Claude Code / Codex / Copilot / OMP / Grok Build / OpenCode / Pi"] -- "telemetry" --> relay["terma relay<br/>(127.0.0.1)"]
  agent -- "hook events" --> hook["terma hook"]
  git["git commit"] -- "commit hooks" --> hook
  hook -- "routes & claims session<br/>for matching project" --> relay
  hook --> queue["local queue"]
  relay -- "claimed sessions,<br/>filtered by project policy" --> terma[("Terma")]
  queue -- "delivered after<br/>commits and session ends" --> terma
```

Each selected project's collection policy, set in the Terma web app, lists the repositories it
collects. Using your one sign-in, hooks route each session to the matching project and the
relay forwards only claimed sessions — filtered by that project's policy — never mixing
organizations. A session that moves to another repository is claimed there, and what it does
from then on goes to that repository's project. Everything else — uncollected repositories and folders outside git —
never leaves your machine unless you also enabled Personal. When a project's policy asks for
commit stamping, a commit of files an agent session edited gets an `Agent-Session-Id` trailer.

## Commands

Every command is safe to run again:

```bash
terma setup          # sign in once, choose agents and projects, write machine-wide hooks
terma projects       # pick which projects collect across organizations
terma doctor         # check routing state, per-project health, losses, and delivery
terma update         # install the latest release, or refresh what terma installed
terma teardown       # undo setup on this machine (--sign-out also signs out)
```

Run `terma setup` again to repair the machine or refresh a sign-in; it reuses a working
sign-in and updates all selected projects. Run `terma projects` to tick or untick projects across
your organizations, see policy conflicts, or release a suspended project.
Run `terma route explain [path]` (or `--json`) to see which project a directory or repository
routes to and why using the exact same router hooks and the relay use.

`terma doctor` shows its report in sections:

- **This machine**: the environment, terma's folders, and how terma last updated.
- **Where your data goes**: your projects in the order they are tried, each with its state.
  Under each project are the repositories it collects. A repository two projects list shows once,
  under the project whose newer policy wins.
- **This repository**: which project collects it, and the agent work not yet committed.
- **Checks**: sign-in, hooks, agent export, the event queue, and delivery.

It ends with what needs you, each with the one command that fixes it.

### Managing projects and switching accounts

Use `terma projects` to change which organizations and projects collect on this machine — no extra
per-organization sign-ins are needed. To sign in as another account, run
`terma teardown --sign-out` and then `terma setup` (open the sign-in link in a private window
if the Terma app is signed in as another account; `terma setup --no-browser` prints it).

Hidden commands remain for diagnostics (`terma route explain`), hook execution, the local
relay, spool delivery, shell completion, and Terma's own engineers.

## Updates

terma keeps itself up to date. It looks for a new release (after a failed lookup, again in
15 minutes, then less often, up to hourly) and installs it in place, verified against the
release checksum, or through Homebrew where Homebrew installed terma; a global npm
package's binary is replaced in place too. The local relay does this every few minutes in
the background, so a machine nobody runs a terma command on still updates, and each terma
command you run in a terminal does it at most hourly, though it leaves Homebrew's upgrade,
which can take minutes, to the relay and only says a release is out. Hooks, scripts, CI and `--output` other than a
table never look. A relay that installed a release keeps running until nothing it holds
is waiting, no export is arriving and none
has for half a minute (after 12 hours it stops waiting for that pause), then restarts on
the new binary. It never restarts while it holds anything, so the restart loses nothing:
what it has queued for delivery is on disk, and the new relay sends it; an export that
arrives as it stops is answered "try again", and the agent sends it to the new relay. A
relay that a hook started, rather than the background service, starts its successor
itself. While it waits to restart it goes on looking, so a release published meanwhile is
installed too, and every hook and command runs the latest.

A terma installed through Nix never replaces itself: `terma doctor` says it updates
through Nix, and `terma update` tells you to update it through your Nix configuration. The
nix-terma flake picks up each release when it is published, so
`nix flake update nix-terma` and a rebuild bring it in.

A patch release (1.4.2 → 1.4.3) installs as soon as it is found, within 10 minutes of
its build finishing on a machine whose relay runs. A new minor or major
version (1.4 → 1.5, 1 → 2) installs once it has been out for 24 hours, so one that breaks
can be pulled before it reaches every machine. `terma update` never waits.

A release is installed only once it is whole. GitHub names a release the latest from the
moment it is published, but its archives, checksums and signature come from a build that
starts once a reviewer approves it, and the signing key exists nowhere else: a release
without them has not been through that approval yet. terma tries nothing until they are
all there; it asks again at its next look, and `terma update` says the release is still
being built.

```bash
terma update --check        # check without installing
terma update                # install the latest release, or refresh what terma installed
terma update --auto off     # only say when one is out
terma update --auto on      # install new releases automatically again (the default)
terma update --auto status  # show the current choice
```

A Homebrew installation updates the same way, on the same schedule, through the Homebrew
that owns it — that one, never whichever is first on PATH — which the relay runs with no
terminal, its output in `upgrade.log` in terma's state folder, `update/`. It runs apart from
the relay, and from the relay's service under systemd, so a relay that stops meanwhile
leaves it to finish rather than leave terma half installed; after 15 minutes it is stopped.
Homebrew updates its taps before an upgrade only once a day, so on its first tries at a
release the relay has it update them first; it upgrades terma alone, and leaves your other
packages, and Homebrew's cleanup of them, alone. The tap is published a little after the
release itself: when Homebrew does not have the release yet, or another of its processes is
running, the relay asks again in 15 minutes, then less often, up to hourly, rather than
waiting a day as it does after a failed install, such as a tap Homebrew does not trust; a
tap that is behind installs the release it has. A relay that installed a release has it
refresh what terma installed (see below), then restarts on the link Homebrew moved to it.
A global npm installation is updated in place, as the installer script's: the package is a
shim that runs its binary, which terma replaces, so the relay never needs npm or node.

The relay prints nothing, so the next terma command you run in a terminal says what it
installed, once, and `terma doctor` shows how yours updates, the last release terma
installed by itself, and why the last attempt failed, if it did. `terma setup` says how
yours updates too. A project's npm dependency, a Homebrew installation without its brew,
and an installation terma may not write (a root-owned npm prefix, another user's Homebrew, a
binary installed with sudo) only get the notice; `terma update` runs the package manager's
upgrade at once, and when it cannot find that package manager it names the command to run.
A Windows binary only gets the notice, and is replaced by hand, as Get started says. A build between release tags is never updated and gets no notice.

**Signed releases.** Every release's `checksums.txt`, which names each archive's digest, is
signed together with the release's tag, and terma installs only a release whose signature
a key built into it made for that tag: a release asset that was tampered with, swapped, or
taken from an earlier release is refused, by `terma update` and by the background update
alike. The public key is
`cb6646bf0ec98128bcab6bd5a4b92d0ca4ade2d9e3f17e12e06e33725240667b` (the list, with any
being rotated in, is in `internal/selfupdate/sign.go`); to check a release by hand, download
its `checksums.txt` and `checksums.txt.sig` and run `go run ./scripts/releasesign verify
<tag> checksums.txt checksums.txt.sig` from a clone. A key is rotated by releases signed
with both the old key and the new for as long as builds without the new key are still
updating; a build that only knows a retired key cannot update, and is reinstalled with the
installer script. The installer script and the npm package do not check
the signature: on a first install, the script, the key it would check against and the
archives would all come from the same place, so the check would add nothing; what covers
them is the build provenance GitHub attaches to every release asset (`gh attestation
verify <file> --owner miradorlabs`).

**A bad release.** terma never installs an older version over a newer one, so a release
is rolled back by rolling forward: delete the bad release, or mark it a pre-release, so
GitHub's latest release is the previous one again and machines that have not taken it
never will, then publish a fixed patch release, which every machine whose relay runs installs
within 10 minutes. Pull a bad minor or major release within its 24 hours and no machine
installs it automatically.

After an update, the new version also refreshes what earlier versions wrote in your home
directory — the wrapped Claude Code status line, the OpenCode plugin, the relay's service —
keeping every choice you made. It works from what is on disk, never signs in, and adds no
file but one: terma's hook in a T3 Code Antigravity folder made after setup, as described
under Antigravity below. After an update the relay installed, the relay has the new version
run it before it restarts, and otherwise your next terma command runs it. On the latest release,
`terma update` does just that refresh.

## Scripted and headless setup

Every question `terma setup` asks has a flag:

```bash
terma setup --org acme --project platform --harness claude,codex,copilot,omp --yes
```

- `--org <name-or-id>` narrows non-interactive project selection to that organization (your
  single Terma account sign-in covers every organization you belong to).
- `--project <name-or-id>` selects that project alongside any already-selected projects for your
  account; with `--yes` and no `--project`, setup keeps your current selection (or picks the
  only available project on a fresh machine). Use `terma projects` to tick or untick projects at
  any time.
- `--harness <agents>` records those agents (`claude`, `codex`, `copilot`, `omp`, and on macOS and Linux `antigravity`, `grok`, `opencode` and `pi`); with `--yes` or no
  terminal and no `--harness`, setup records the supported agents detected on this
  machine. The picker ticks the same agents, marked "detected", and nothing else.
- `--yes` skips interactive prompts, keeping the projects already ticked (all of them on a first
  setup).
  On a fresh machine with several projects, pass `--project` (and `--org` if ambiguous).
- `--no-browser` prints the sign-in URL instead of opening a browser.
- `--relay-service off` starts the relay on demand from hooks instead of as a background
  service; `--relay-addr <host:port>` moves it off a loopback port another program holds.
- `--insecure-storage` saves credentials in plain text instead of the system keychain.
- `--managed-config <dir>` writes the machine-wide hooks as managed configuration for your
  organization to deploy, and exits; each developer still runs `terma setup` once.

A machine with no one to sign in, such as CI or an ephemeral VM, signs in with a project server
key instead. Create one in the Terma web app under **Project settings → API keys**, with
**Ingest only** selected, and run setup with it in `TERMA_API_KEY`:

```bash
TERMA_API_KEY=ter_srv_… terma setup --yes --harness claude
```

Setup configures a single-project routing state for the key's project, with no browser, and stores
the server key in the system keychain (indexed by `keys.json`) so hooks, the relay,
`terma doctor`, `terma route explain`, and `terma status` need no `TERMA_API_KEY` afterwards.
Setup itself does: run it again with the key set, or with a new key to rotate it. It refuses
a key that cannot ingest, and warns about one that can also read or write the project's data,
since anything on the machine can use it. On a machine with no system keychain, setup keeps
the key in `keys.json` in plain text and says so; `--insecure-storage` chooses that up front.
The [headless setup guide](https://docs.terma.ai/cli/headless-setup) covers rotation, sign-out
and what `terma doctor` reports.

## Collection

### Which repositories are collected

Your project's collection policy, set in the Terma web app, lists the repositories it
collects. A session or commit is collected only in a repository the list names;
everywhere else the hooks collect nothing. They leave only a local note that the session
is not collected (its id, the agent and its process ids; no project or
repository), so the relay drops its telemetry at once instead of holding it.

Each entry is a repository as `host/owner/name`, e.g. `github.com/miradorlabs/mirador-platform`.
The CLI admits a session only inside a git working copy whose `origin` remote, normalised,
equals an entry ignoring case: host lowercased without port or credentials, path with
`.git` and any trailing slash stripped, from scp (`git@host:path`), `https://`, `ssh://`
and `git://` forms. A linked worktree reads `origin` from its main repository. A folder
outside git, a repository with no `origin`, or an `origin` that is a local path or
`file://` URL is never admitted. An entry has a host and at least two path segments, none
empty; a longer path matches a longer `origin` path exactly (GitLab subgroups). An empty
list admits nothing.

An entry ending in `/*` collects every repository under that prefix on that host:
`github.com/acme/*` admits `github.com/acme/api` and every other repository of acme on
github.com, but not `github.com/acme` itself or `github.com/acmeco/api`; after a GitLab
subgroup, `gitlab.com/acme/platform/*` admits every repository below that subgroup. The
`*` is a whole last segment after at least a host and an owner, so `github.com/*` and
`github.com/acme/terma-*` collect nothing. A list that holds one makes the project's policy
2.x, which a terma from before wildcards refuses: it keeps the last policy it read for up
to seven days, then collects nothing until updated (`terma update`).

So a clone in any folder, a subdirectory of it, and a worktree of it at
`.claude/worktrees/fix-1` are all collected by `github.com/acme/api` when origin is
`git@github.com:acme/api.git` or `https://github.com/acme/api`; a fork whose origin is
`github.com/you/api` is not. An SSH host alias (`git@github-work:acme/api` through
`~/.ssh/config`) normalises to host `github-work` and does not match
`github.com/acme/api`: point origin at the real host and choose the key with
`core.sshCommand`, as `terma doctor` shows. When you select projects across organizations, each
project collects the repositories its policy lists. Where two policies list the same
repository, the most recently updated policy collects it: policies are tried newest
first, and the first that lists the repository wins. A project whose organization refused
you (access lost, project deleted) is passed over. Personal's global policy collects everything no ticked
organization's policy lists, including folders outside git. Each session
reports to the matching project on your machine, so two developers on different projects in one
repository each report to their own.

### Which commits are stamped

Commit stamping is the project policy's choice, off unless you turn it on for the project in the
Terma web app. Off, which work landed is inferred from the git commands
agents run; on, `post-commit` records every commit as it lands, including ones made
outside an agent, for commit-level accuracy. `terma setup` and `terma doctor` say so when
your project has it off. With it on, the first agent session claimed
in a repository the policy collects installs `prepare-commit-msg`, `post-commit` and `pre-push` into
that repository's own `.git/hooks` (the common one, so linked worktrees share them). A
repository no agent has worked in, and a folder outside git, get nothing. If they are
already there, terma does nothing. It never takes them out: switching the policy off only
stops terma adding them anywhere new, and `terma teardown` leaves them too, since once
terma is gone they only run the hook each one displaced. `terma doctor` reports this
repository's state.

Only a commit of files a session edited is stamped: your own commit beside an open
session is yours. A merge, a squash, and the commits a rebase or cherry-pick replays are
never stamped.

### Hook managers

git runs exactly one file per hook name, so terma chains: a hook already in `.git/hooks`
is renamed to `<name>.pre-terma` and terma's script runs it first, unchanged. It keeps
its veto — if it exits non-zero the commit stops — and once terma is gone it still runs.

- **pre-commit** and **lefthook** install normally, into `.git/hooks`: terma sets no
  `core.hooksPath`, which is what both of them refuse to install under. If terma's
  hooks are already there, their install moves terma's script aside, and at the next
  agent session terma chains to theirs instead. terma deletes no hook it did not write:
  if a hook it set aside earlier is still at `<name>.pre-terma` and differs from theirs,
  terma leaves the repository alone, `terma doctor` says so, and the tool's chain keeps
  running that hook and terma's. One sequence fails loudly for a while: re-running
  `pre-commit install` over terma's script, when terma had chained pre-commit's, makes
  the two scripts call each other, and commits fail with pre-commit's own message until
  the next agent session in that repository puts terma's script back.
- **husky v9** sets the repository's own `core.hooksPath`, so git never reads
  `.git/hooks`. terma skips such a repository rather than overriding what it chose, and
  `terma doctor` reports that commits here are not stamped.


## Routing

Your agents export to a relay terma runs on your machine (on `127.0.0.1`), from their own
user-level settings — which is also what Claude Desktop, Codex Desktop and IDE extensions
read, so they are covered too. A machine-wide hook routes each session against your selected
projects (`terma projects`) and claims it for the matching project; the relay forwards only claimed
sessions using your single user sign-in and `X-Mirador-Project` (or the stored server key on
a `TERMA_API_KEY` profile). Everything else — uncollected repositories and folders outside
git — never leaves your machine unless Personal is enabled. A session in an uncollected
location is dropped as soon as its first hook runs; anything else unclaimed waits briefly in
memory, never on disk, then is dropped; a relay restart drops it too. Each record goes to
the project of the repository its session was in when it was made. Run
`terma route explain [path]` to see how any directory or repository routes and why.

What content leaves is the routed project's collection policy, set in the Terma web app, and
nothing else. The relay and the hook queue's delivery refresh each selected project's policy
with your login; until they have, nothing they would send leaves. If an organization revokes
your access (`ORG_NOT_ACCESSIBLE`), terma refuses that organization's projects without retiring
your sign-in, while your other organizations and Personal continue uninterrupted. Agents send prompts, model responses and tool input and
output to the relay, and the relay removes what the policy does not collect before
anything leaves. The relay also names the checkout a session's hooks last ran in, which
the agents' own records do not: its repository's origin and branch (`vcs.repository.url.full`,
`vcs.ref.head.name`) and whether it is a linked worktree, as agents that run sessions side by
side make (`terma.repository.worktree.linked`). While the policy collects tool content, it
also names the working tree (`terma.repository.root`), the directory in it
(`terma.working_directory`) and the worktree's name (`terma.repository.worktree.name`), so
Terma can tell which checkout a git command ran in and where in it; they are local paths, or
names an agent often takes from the task, so they leave with tool content or not at all. The
working directory an agent reports itself is held to the same rule. Every record the relay forwards also names the terma version that
received it (`terma.version`). Hook events, which queue on this machine and never pass the relay, are
held to the same policy when they are sent: an event queued before the policy tightened
leaves without the content it no longer collects, and one from a repository no longer
listed does not leave. An edit the agent's hook saw names its checkout by
`terma.checkout.id`, a hash of the working tree's path, under any policy: it names no path,
though anyone who can guess the path can recompute it.

GitHub Copilot runs the same runtime in two places, and setup points each one's exporter
where it reads it. VS Code runs it in its agent host, configured from the user
`settings.json`: setup adds `chat.agentHost.otel.*` (the OTLP/HTTP exporter, replacing
a file or console one of yours) and lists those settings under
`settingsSync.ignoredSettings`, since they name this machine's relay. It changes no
other byte of the file, comments included, and `terma teardown` puts back what the
settings held before; restart VS Code after setup. VS Code reads an exporter from its
environment ahead of its settings, so where `OTEL_EXPORTER_OTLP_ENDPOINT` in your shell
names a collector of your own (or the relay over `https`), `COPILOT_OTEL_EXPORTER_TYPE`
any exporter but `otlp-http`, or a protocol variable (`OTEL_EXPORTER_OTLP_PROTOCOL`, its
traces variant, `COPILOT_OTEL_PROTOCOL`) gRPC, setup writes none of its settings into VS
Code and says so: Copilot there already exports where that says, and terma's settings
would only add what was said to it. The agent host's exporter is VS Code's, not Copilot's alone: the Claude and Codex
agents you have VS Code host there are handed the same one. An organization's policy for
Copilot's telemetry outranks both your environment and these settings, and terma reads
neither the policy nor what it sets: where it manages the agent host's exporter, Copilot
in VS Code exports where the policy says, the relay receives nothing from it, and `terma
doctor` still reports VS Code pointed at the relay, since it reads only the settings setup
wrote. Where the policy names an endpoint and leaves content capture to you, the
`captureContent` setup writes applies to that endpoint.
Copilot Chat's own exporter (`github.copilot.chat.otel.*`) is never switched on: VS Code
would copy its endpoint into every extension's environment. The Copilot CLI reads its
exporter only from its environment, so setup defines a `copilot` shell function in your
shell's startup file (zsh, bash or fish) that starts it through `terma launch copilot`:
the variables reach that one process, never your shell or other programs, and the file
holds no endpoint or token. An alias or function of your own named `copilot` is left as
it is, and a `copilot` started another way (a script, an absolute path, an editor) is
still claimed by its hooks but exports nothing. `TERMA_SHELL_LAUNCHERS=0` keeps the
function out of your startup files. Copilot reports token counts and AI credits, not a
cost, and a file one of its shell commands writes is not attributed to its session.

OMP exports natively and reads its exporter privately from its agent directory's `.env`
(`~/.omp/agent/.env`, or `$PI_CODING_AGENT_DIR/.env`), which no tool or shell it runs
inherits. Setup writes its `OTEL_*` keys there, pointed at the relay, in place of any
line of yours for the same key, and records what each held so `terma teardown` puts it
back; your other lines stay as they are. The relay's token leads the path of each endpoint
setup writes, never a header, so the file stays private to you (0600). Tokens, estimated
cost, tool calls and subagents ride OMP's own spans. terma's extension
(`~/.omp/agent/extensions/terma-omp.ts`) exports nothing and sets no exporter: its hooks
report sessions and the files OMP's edit and write tools change, for commit attribution,
and a subagent's start names the session that opened it, which the relay stamps on the
subagent's records as `terma.session.parent.id`, since OMP's spans do not. The name an
interactive OMP gives a session (a headless `omp -p` names none) is sent as its title, only
while you chose OMP at setup (or in global mode) and the project's policy collects prompts. Setup removes
the span-exporting extension and exporter hook an earlier terma wrote there.

terma needs OMP 18.18.2 or later: an earlier OMP loads its `.env` into its own environment, so the
tools it runs would inherit the relay's token, and setup refuses it while doctor fails it.

OMP's known limits: an `OTEL_*` export in your shell, or in the `.env` of the directory OMP
starts in, still outranks the file: a signal's endpoint there takes that signal's export,
but never terma's token, nor content on terma's request: the `.env` asks for none, and
terma's extension asks the running OMP for full content only while every signal goes to the
relay and you set no capture yourself. OMP started with `--no-extensions` sends no content. OMP
exports `http/protobuf` only, so a shell's per-signal
OTLP protocol set to anything else switches that signal off (the common
`OTEL_EXPORTER_OTLP_PROTOCOL` does not, since the file sets each signal's own), as do
`OTEL_SDK_DISABLED=true` and an
`OTEL_TRACES_EXPORTER` that names no `otlp`. `terma doctor` fails while your shell takes the
export elsewhere or switches it off; setup does not check your shell, so it can report OMP
set up while such an export stands. A named profile (`omp --profile`) has a directory of its
own that setup does not configure. A file one of OMP's shell commands writes is not
attributed to its session. A `PI_CODING_AGENT_DIR` that Pi and OMP share holds both terma
extensions, and each agent then loads the other's too. OMP's does nothing inside Pi, so a
Pi session is not recorded as an OMP one.

Antigravity's `agy` has no telemetry export, so nothing of it passes the relay. Setup adds
one named hook, `terma`, to `~/.gemini/config/hooks.json`, which every `agy` session loads,
and leaves the file's other hooks, and its comments, as they are. It needs `agy` 1.2.4 or later,
the first whose Stop hook runs reliably; `terma doctor` names the version it finds. Those hooks report the model, each turn,
each tool step (its name and whether it failed) and how the turn
ended, and the files `agy`'s own file tools write are stamped on your commits. They also
send the version of the program running the session, read from that program itself: the `agy`
CLI's, or in a T3 Code thread, that of T3 Code's own copy. When terma cannot tell, and on
Windows, no version is sent. Each hook
also reads the conversation's transcript and sends every model call written since the last
one: its model and its input, cache-read and output tokens. `agy` does not count thinking
apart from output, or cache writes, so neither is sent; there is no cost, which the
platform estimates from list prices. A call goes only from a hook of its own turn, in the
checkout and under the sign-in that turn began with, and only where your project's policy
collects. `agy` runs no hook after a turn you cancel, so the call in flight when you cancel
is not sent. Nor is the rest of a turn after one of its hooks ran where the policy collects
nothing, or got a payload over 4 MiB from `agy`, which repeats the prompt and the tool's
arguments in it. `terma doctor` counts these calls among what terma lost. A cancelled
turn's hook events go with the next turn's. The turns of a conversation before terma first
saw it are never sent. A subagent is its own conversation, linked to the one that opened it.
`agy` reports a conversation's first folder as its working directory for as long as the
conversation lasts, so one you resume from a second repository is still recorded under the
first, whichever of the two your project's policy collects
([#174](https://github.com/miradorlabs/terma-cli/issues/174)).

What a conversation says goes by the same rule, from the same hooks, while you chose
Antigravity at setup (or in global mode). Each prompt and each reply goes while your project's
policy collects prompts. A prompt still counts when its text is withheld. Each tool call's
arguments and each tool's result go while the policy collects tool content. The prompt and
the reply come from the transcript, never from the copy `agy` repeats in every hook. A
prompt from T3 Code loses T3 Code's own instructions and notes first, and keeps only the
request; when terma cannot tell where the request starts and ends, the prompt goes without
its text. A prompt or a reply longer than 16 KiB is cut there and marked as cut. A result is
cut at 16 KiB and ends with how many characters were dropped. Arguments longer than 16 KiB
keep their short values, such as a path or a command, and each long value is cut to 2 KiB
and ends the same way. Thinking is not sent. A tool's result on a transcript line over 8 MiB
is lost. The name `agy` gives a conversation, or the one you rename it to, goes as the
session's title under the same rules as a prompt, since it restates the first one. terma
reads it from the conversation's file in `agy`'s `annotations` folder when a turn starts
and when it ends. A headless `agy -p` names none.

Two rules limit what a session sends of another repository's content. They do not cover
every tool. terma checks what a call names for `agy`'s own file and folder tools only. A
shell command or an MCP tool that reads a repository your project's policy does not collect
sends its arguments and its result under the session's consent, as it does for Claude Code
and Codex.

The first rule is about where the conversation works. A conversation sends no content at all
while any folder it works in is outside a repository your project's policy collects: resumed
from such a repository, or from a folder outside git, it sends none for the rest of its
life. In global mode a folder outside git is collected, as a session outside git is. A
folder that is a link is judged by the repository it leads to.

The second rule covers `agy`'s own file and folder tools: the tools that read, write and
edit a file, and `list_dir`, `grep_search` and `find_by_name`. A call of one of them that
names a file or folder in a repository the policy does not collect sends no arguments, and
its result is withheld. So are the results of the other calls the model asked for in the
same response, though their arguments are sent: `agy`'s transcript does not say which result
belongs to which call. Links, nested clones and submodules are followed to the repository
that holds the path. A path terma cannot place counts as not collected, and so does one
under `~`, or any path with `GIT_DIR` set in the agent's environment. A file in no
repository at all, such as a note in your home folder, is shown, as Claude Code and Codex
show it. A folder in no repository is not, outside global mode, since a listing or a search
of it returns what is under it.

What the two rules leave: every tool outside that list is sent with no check of what its
arguments name. A search of a collected repository returns the files of a clone nested in
it. A reply can repeat what a refused read returned.

T3 Code runs its own copy of Antigravity, with a folder of its own in place of `~/.gemini`.
Setup writes the same hook into each T3 Code Antigravity provider folder too:
`~/.t3/userdata/providers/<instance>/<id>/config/hooks.json`, or the same path under
`$T3CODE_HOME` when that is set to an absolute path. terma finds these folders by the
`antigravity-acp` folder T3 Code keeps in each, whatever you named the instance, and offers
Antigravity at setup when one is there, even with no `agy` on your PATH. Setup then writes
`~/.gemini/config/hooks.json` too, for an `agy` you install later; a refresh never makes
`~/.gemini`. With an `agy` on your PATH older than 1.2.4, terma leaves `~/.gemini` out and
says so, and still sets up T3 Code's folders, which run T3 Code's own copy. A folder T3
Code creates after setup is picked up by the next
`terma setup`. It is also picked up by `terma update --refresh`, and on its own the first
time terma runs after an upgrade, when another folder has terma's hook switched on. A
`terma` hook you set `"enabled": false` in one folder stays off there and is never copied
to another. While a folder lacks the hook, `terma doctor` names its file. T3 Code
threads report what `agy` sessions do: the session, each turn, each tool step, each model
call with its tokens, what was said, and the files its file tools write. They report no
plan, quota or account, since T3 Code runs Antigravity with no status line.

Setup also puts `terma hook antigravity-statusline` in `statusLine` in
`~/.gemini/antigravity-cli/settings.json`. Its payload is the only place `agy` names your
plan, its quota buckets and the account's email, which terma sends as they change. Your
own status line keeps running behind it; without one, terma's draws nothing and `agy`'s
built-in line stays. The file is read as JSONC, as `agy` reads it, and its comments stay.
Setup switches terma's line back on, and says so, when it is set `"enabled": false`;
`terma update --refresh` leaves it as it is. `terma teardown` puts the file back as it was,
or only the `statusLine` entry when something else has changed the file since. `agy` runs a status line
only in its interactive CLI: an `agy -p` session reports no plan or quota.

Grok Build (xAI's `grok` CLI, in beta) exports natively. Setup writes eight keys into
`[telemetry]` in `~/.grok/config.toml` (`$GROK_HOME/config.toml`): the log stream on, sent to
the relay over `http/protobuf`, and every content switch on, since the relay withholds what
your project's policy does not collect. The relay's token leads the endpoint's path, so the file
stays private to you (0600). Setup records what each key held; `terma teardown` puts back each
key that still holds terma's value and names any you changed since. Setup writes no generic
`otel_endpoint` and no metrics exporter: grok's metric points carry your email, so they never
reach the relay. grok rewrites the file in its own form when it saves a setting, and drops
its comments; terma compares the keys by value, so that rewrite does not undo setup.

Setup also writes its own hooks file, `~/.grok/hooks/terma.json`, and leaves grok's other
hooks files alone. Its hooks claim each session for your project, send each prompt, and report
the files grok's `search_replace` tool edits, for commit attribution. For a subagent they name
the session it was opened from and the call that launched it, and how a background one ended
when its parent waits on it or kills it. grok's export can lose the prompt of a headless run,
so the prompt comes from the hook: always counted, with its text only while you chose Grok
Build at setup (or in global mode) and the project's policy collects prompts. The name grok gives
a session, or the one you `/rename` it to, goes as the session's title under the same rules:
terma reads it from the session's `summary.json` at the end of each turn. grok also runs the
entries in Claude Code's and Cursor's hooks files; terma's Claude Code and Cursor hooks do
nothing inside grok, so a grok session is never recorded as theirs.

Adding terma's hooks file gives grok a user hook. In a folder grok does not trust yet, its
interactive mode then asks "Do you trust the contents of this directory?" before anything
else, and answering No quits grok. Headless runs (`grok -p`) do not ask.

terma needs grok 1.0.92 or later: setup refuses an earlier one and doctor fails it. Setup also
refuses, before it writes anything, when your shell would take the export elsewhere, switch it
off or break it: `OTEL_EXPORTER_OTLP_LOGS_ENDPOINT` set to anything but the relay,
`OTEL_LOGS_EXPORTER` without `otlp`, `GROK_EXTERNAL_OTEL=0`, `OTEL_EXPORTER_OTLP_LOGS_PROTOCOL`
other than `http/protobuf`, `OTEL_EXPORTER_OTLP_COMPRESSION=none`, or a metrics exporter
(`OTEL_METRICS_EXPORTER`, or `otel_metrics_exporter` in grok's config) that would send to the
relay. Unset it, then run setup again. An `OTEL_LOG_*` content switch turned off in your shell
is only a warning. The generic `OTEL_EXPORTER_OTLP_ENDPOINT` and `OTEL_EXPORTER_OTLP_PROTOCOL`
are fine: the keys setup writes win over them.

Grok Build's known limits: a session grok runs in a sandbox (`--sandbox`, `GROK_SANDBOX` or
`[sandbox] profile` in its config, set to anything but `off`) is not collected. Its hooks
cannot write terma's state there, so nothing claims the session and the relay drops its
telemetry. `terma doctor` warns when your shell or grok's config turns the sandbox on. A file
grok's `write` tool creates, or one of its shell commands writes, is not attributed to its
session. grok writes your home directory as `~` in the paths it exports, so the relay sends its
own home directory beside them, with tool content only. Grok Build should work on macOS, but
has been verified on Linux only.

OpenCode (in beta) has no telemetry export of its own, so terma's plugin is its exporter.
Setup writes one file, `terma.js`, into OpenCode's plugins folder (`~/.config/opencode/plugins`,
or `$XDG_CONFIG_HOME/opencode/plugins`), and that one file serves OpenCode 1 and OpenCode 2.
The plugin sends each model call with its tokens and the cost OpenCode reports, each reply,
each tool call and MCP call, each subagent with the session that opened it, each prompt and
each session title to the relay, which forwards what your project's policy collects. It also runs
terma's hooks: they claim each session for its repository and record the files OpenCode's
edit tools change, with their repository, so those edits are stamped on your commits.

terma needs OpenCode 1.16.0 or later on OpenCode 1, and 2.0.0 or later on OpenCode 2: setup
refuses an earlier one and doctor fails it. OpenCode loads its plugins when it starts, so
restart OpenCode after setup, including a long-running `opencode serve`, OpenCode 2's
background service and T3 Code's OpenCode server. A run started with `opencode --pure` loads
no plugins and is not recorded.

OpenCode's known limits: on OpenCode 1, the call that writes a session's title has no tokens
or cost. On OpenCode 2.0.0, MCP calls made in code mode are recorded only as the code-mode
call that made them. Reasoning text is never collected, and a file one of OpenCode's shell
commands writes is not attributed to its session. On OpenCode 2, the first model call or
tool call of a session can be recorded a few tens of
milliseconds shorter than it was: OpenCode does not wait for terma's first check of the
session, and nothing is recorded as starting before the prompt that asked for it. On OpenCode
1, the first prompt an OpenCode process sends in a session waits for terma to claim that
session: usually a fraction of a second, a few seconds at most.

An image pasted from the clipboard has no file behind it: it is treated as your own input,
like pasted text, and nothing of the image is sent. Text that OpenCode puts into the prompt
itself, with nothing to say it came from a file, cannot be told from what you typed or pasted,
and is recorded as your prompt: OpenCode 2.4.1's own code does this with an SVG dragged into
the prompt (read in its code, not seen in a run).

A session you move to another repository on OpenCode 2 is recorded under that repository's
rules from the move on. What was said before the move stays as it was recorded, but the
session's title, and replies that draw on the earlier conversation, are recorded under the
new repository's rules once the session is there. terma takes a few tens of milliseconds to
claim the session in its new repository, and a model step or tool call that starts and ends
within that time is recorded under the repository the session came from, which can be another
project's or another organization's.

Pi (in beta) has no telemetry export of its own, so terma's extension is its exporter. Setup
writes one file, `terma.ts`, into Pi's extensions folder (`~/.pi/agent/extensions`, or
`$PI_CODING_AGENT_DIR/extensions`). The extension sends each model call with its tokens and the
cost Pi reports, each reply, each tool call and MCP call, each prompt, each message another
extension puts into the conversation, the name you give a session and each compaction to the
relay, which forwards what your project's policy collects. Its hooks claim each session for its
repository and record the files Pi's write and edit tools change, so those edits are stamped on your
commits. A resumed session is the same session; a fork or clone is a new one that names the
session it came from, as does a session an extension opens with a parent session named
(`ctx.newSession({parentSession})`). A fork or clone starts without its source's name, and is
named when you name it. A `pi` that a tool of another Pi session starts, such as a
subagent, is recorded as a run inside that session. Thinking text is never collected.

terma needs Pi 1.5.0 or later: setup refuses an earlier one (upgrade with `pi update`, or
`npm install -g @earendil-works/pi-coding-agent`), doctor fails it, and the extension records
nothing in it. Pi loads extensions when it starts, so a Pi already running, a T3 Code Pi thread
included, is recorded from its next start; T3 Code's Pi threads are then recorded like any other
session. terma's Pi extension records nothing inside Oh My Pi, so a `PI_CODING_AGENT_DIR` the two
share records each session once. `terma doctor` names the agent directory it checked: a Pi started
with another `PI_CODING_AGENT_DIR` loads another folder.

What terma does not see of Pi: a session of a Pi started with `--no-extensions`; a nested
session's parent; a child whose spawner scrubs the environment or whose parent shell has exited;
a subagent's name and outcome; a file a shell command writes; a person's `!` command; a `/tree`
branch summary's spend; what another extension does outside Pi's tool events.

`terma history upload` sends Pi sessions recorded before terma was set up, from the
transcripts Pi keeps: a folder per project under `~/.pi/agent/sessions` (or
`$PI_CODING_AGENT_DIR/sessions`), and the folder `PI_CODING_AGENT_SESSION_DIR` or an absolute
`sessionDir` in Pi's global `settings.json` names. It sends what the extension would have sent,
with the same ids, so a session already collected live is skipped. A fork or clone sends only
what it added; when the session it came from can no longer be read, the fork is skipped as
unreadable rather than risk sending what it copied, as is any other session Pi started from
another one. A transcript does not hold everything the
extension sees: Pi's version and mode, whether a call used a sign-in, why a session was
compacted, a nested `codemode` call's output, and which session a child `pi` worked for are
missing, and tool and compaction times are the transcript's. In a folder Pi and Oh My Pi both
write to, a transcript that shows neither's own entries is left out by both. Pi's history is not
read on Windows.

On Windows, setup lists Antigravity, Grok Build, OpenCode and Pi as Coming Soon: `agy` runs its
hooks with `cmd` there, and terma's hook command for it has been checked only on macOS and
Linux; grok's hooks and export have been verified on Linux only; and neither OpenCode's plugin
nor Pi's extension has been tried on Windows.

`terma setup` runs the relay as a per-user background service, so it is up before any
agent starts; with `--relay-service off`, hooks start it on demand. `terma update`
rewrites a service an earlier terma wrote. `terma doctor` shows whether it runs and
delivers; `terma teardown` stops it and removes its service.

## Hooks and commit attribution

Terma uses fast, local hooks. Each hook is a guarded one-liner that calls
terma by the full path it was written with; the binary owns the session files,
touched-file manifests, commit trailers, and local event spool. If terma is gone, the
hooks are silent and inert. `TERMA_HOOKS=0` turns the hooks off for one shell or
process. The commit hooks are installed per repository, so git in a repository no agent
has worked in runs nothing of terma's at all.

Commit attribution works like this:

1. Agent hooks announce sessions and record files the agent edits.
2. `prepare-commit-msg` intersects staged files with those manifests and adds one
   `Agent-Session-Id` / `Agent-Tool` trailer pair per matching session.
3. `post-commit` retires the committed files and records the commit event.

Hooks never make a network request. They append to a local queue, and delivery happens
after commits and session ends with retry and backoff. The prepare-commit-msg path is
tested against a sub-50 ms budget.


## Privacy and security

Authentication uses a browser handoff with PKCE and a loopback callback, which accepts the
one-time code in a form POST so it need not appear in a URL, or, with
`TERMA_API_KEY`, a project server key, which terma keeps for that headless profile and sends
only to the auth host it was set up against. Your user sign-in (and any `TERMA_API_KEY`
server key) stays in the system keychain, indexed from your configuration directory
(`~/.config/terma`, or `%APPDATA%\terma` on Windows) with restrictive file permissions. What
terma writes as it runs — routing state (`routing/<profile>.json`), the event
queue, the relay and its local token, the hooks' state, and the record of repositories its
commit hooks are installed in — stays in its state directory (`~/.local/state/terma`, or
`%LOCALAPPDATA%\terma` on Windows), with the same restrictive permissions. The only thing
terma writes inside a repository is its git hooks, under `.git/hooks`, which git neither
tracks nor carries in a commit; nothing reaches the working tree or committed files. What
content leaves is each routed project's collection policy alone, applied on this machine before
anything is sent.

## Architecture

terma is one binary with three roles:

- the **command line** (`internal/cli`), which `cmd/terma` starts;
- the **hooks** that coding agents and git run machine-wide (`terma hook <event>`,
  `internal/hooks`), routed via `internal/routing`;
- a **local relay daemon** (`terma relay run`, `internal/relay`). It forwards an
  agent's own telemetry only for sessions a hook claimed for a routed project.

Each coding agent is a plugin: one package under `internal/agents/<name>`, behind the
interfaces in `internal/agents`, and registered in `internal/agents/builtin`. Nothing
else names an agent, and `internal/boundary` tests that this holds.

## Documentation

- [Agent-facing CLI guide](https://terma.ai/cli/llms.txt)

## License

MIT — see [LICENSE](LICENSE).
