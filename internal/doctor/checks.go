package doctor

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

func UserHooksCheck(reg *agents.Registry, mine []string) (Check, bool) {
	var parts []string
	c := Check{Status: Pass}
	for _, a := range reg.All() {
		gated, ok := a.(agents.UserHooksTrust)
		if !ok || len(mine) > 0 && !slices.ContainsFunc(agents.Selections(a), func(s string) bool { return slices.Contains(mine, s) }) {
			continue
		}
		present, trusted, err := gated.UserHooksTrusted()
		switch {
		case !present && err == nil:
			continue
		case err != nil:
			parts = append(parts, a.DisplayName()+": could not read its trust record: "+err.Error())
		case !trusted:
			parts = append(parts, a.DisplayName()+" skips some or all of them until you approve them")
			if c.Status != Warn {
				c.Status, c.Fix = Warn, gated.UserHooksTrustStep()
			}
		default:
			parts = append(parts, a.DisplayName()+" trusts them")
		}
	}
	if len(parts) == 0 {
		return Check{}, false
	}
	c.Detail = strings.Join(parts, "; ")
	return c, true
}

func GlobalDestination(cfg *config.Config) string {
	id := cmp.Or(cfg.Policy.DefaultProjectID, cfg.ProjectID)
	switch {
	case id != "" && id == cfg.ProjectID && cfg.ProjectName != "":
		return "its sessions report to " + cfg.ProjectName
	case id != "":
		return "its sessions report to the project chosen at setup (" + id + ")"
	}
	return "its sessions report to the project chosen at setup"
}

func CommitHooksCheck(v CommitHooks) Check {
	switch v {
	case CommitHooksChained:
		return Check{Status: Pass, Detail: "terma's hooks in this repository's .git/hooks, chained with the hooks already there"}
	case CommitHooksInstalled:
		return Check{Status: Pass, Detail: "terma's hooks in this repository's .git/hooks"}
	case CommitHooksOwnPath:
		return Check{Status: Warn,
			Detail: "commits here are not stamped: this repository sets core.hooksPath, so git reads hooks from there and never .git/hooks",
			Fix:    "if nothing else needs it (husky and lefthook set one), unset it where `git config --show-origin core.hooksPath` says it is set (`git config --unset core.hooksPath` here, with `--worktree` if it is this worktree's own), then start an agent session here"}
	case CommitHooksGlobalPath:
		return Check{Status: Warn,
			Detail: "commits here are not stamped: your global git config sets core.hooksPath, so git reads hooks from there in every repository and never .git/hooks",
			Fix:    "if nothing else needs it, `git config --global --unset core.hooksPath`, then start an agent session here"}
	case CommitHooksLooping:
		return Check{Status: Warn,
			Detail: "commits here fail: a hook manager installed over terma's hook runs terma's script, which runs that manager's hook again (pre-commit: \"installed in migration mode\")",
			Fix:    "start an agent session here, which puts terma's hook back in front of the manager's; or reinstall the manager's hook alone (`pre-commit install -f --hook-type prepare-commit-msg`)"}
	case CommitHooksTaken:
		return Check{Status: Warn,
			Detail: "commits here may not be stamped: another tool's hook has replaced terma's in .git/hooks, and terma leaves the hook it set aside there (<hook>.pre-terma)",
			Fix:    "the .pre-terma file in .git/hooks is this repository's own earlier hook: put it back in place of the other tool's if you want it, or delete it if nothing needs it; then start an agent session here"}
	case CommitHooksUnadmitted:
		return Check{Status: Skip, Detail: "this repository is not collected, so no hook is installed here"}
	case CommitHooksNotYet:
		return Check{Status: Skip, Detail: "installed the first time an agent session is claimed here"}
	}
	return Check{Status: Skip, Detail: "your project's policy does not stamp commits"}
}

func StatusLineCheck(v StatusLineVerdict) Check {
	switch v.Capture {
	case StatusLineUnknown:
		return Check{Status: Warn, Detail: v.Err.Error()}
	case StatusLineOverridden:
		return Check{Status: Warn,
			Detail: "overridden by " + strings.Join(v.Overrides, ", ") + "; plan usage is not captured in this repository",
			Fix:    "remove statusLine from that file, or accept that this repository does not report plan usage"}
	case StatusLineBehind:
		return Check{Status: Pass, Detail: "capturing plan usage, your own line still runs"}
	case StatusLineDefault:
		if v.Stacked {
			return Check{Status: Pass, Detail: "capturing plan usage, the agent's own line unchanged"}
		}
		return Check{Status: Pass, Detail: "capturing plan usage (terma's default line)"}
	case StatusLineSwitchedOff:
		return statusLineSetupCheck(v, `switched off ("enabled": false); plan usage is not captured`)
	case StatusLineReplaced:
		return statusLineSetupCheck(v, "replaced by your own status line since terma wrapped it; plan usage is not captured")
	}
	return statusLineSetupCheck(v, "not wrapped; plan usage is not captured")
}

func statusLineSetupCheck(v StatusLineVerdict, detail string) Check {
	if !v.ReadOnly {
		return Check{Status: Warn, Detail: detail, Fix: "terma setup"}
	}
	return Check{Status: Warn, Detail: statusLineReadOnlyDetail(detail, v.ConfigPath),
		Fix: statusLineReadOnlyFix(v, cmp.Or(output.TildePath(v.ConfigPath), "it"))}
}

func statusLineReadOnlyDetail(base, path string) string {
	if path != "" {
		return base + " (" + output.TildePath(path) + " is read-only)"
	}
	return base + " (read-only)"
}

func statusLineReadOnlyFix(v StatusLineVerdict, target string) string {
	writable := ", or make " + target + " (or its directory) writable and run `terma setup`"
	if v.Capture == StatusLineSwitchedOff {
		return `remove "enabled": false (or set "enabled": true) in your config manager` + writable
	}
	if v.Agent != "" {
		return "update statusLine in your config manager (" + agents.PrintConfigHint([]string{v.Agent}, "", "") + " prints it)" + writable
	}
	return "update statusLine in your config manager" + writable
}

func HarnessCheck(reg *agents.Registry, verdicts []HarnessVerdict, otlpURL, projectID string, bound bool) (check Check) {
	defer func() {
		check.Of = len(verdicts)
		for _, v := range verdicts {
			if v.Reaches(bound) {
				check.Ready++
			}
		}
	}()
	var problems, fixes []string
	for _, v := range verdicts {
		if v.EmissionProblem != "" {
			problems = append(problems, v.DisplayName+": "+v.EmissionProblem)
			if !slices.Contains(fixes, v.EmissionFix) {
				fixes = append(fixes, v.EmissionFix)
			}
		}
	}
	if len(problems) > 0 {
		return Check{Status: Fail, Detail: strings.Join(problems, "; "), Fix: strings.Join(fixes, "; ")}
	}
	var connected, installed, repoDecides, silent []string
	for _, v := range verdicts {
		installed = append(installed, v.DisplayName)
		switch v.Route {
		case RouteOtherProject:
			return Check{Status: Fail, Detail: v.DisplayName + " reports to project " + v.OtherProject + ", not " + projectID, Fix: "terma setup"}
		case RouteGlobal:
			connected = append(connected, v.DisplayName)
		case RouteRepoDecides:
			connected = append(connected, v.DisplayName)
			repoDecides = append(repoDecides, v.DisplayName)
			if !v.RepoAsks {
				silent = append(silent, v.DisplayName)
			}
		}
	}
	if len(installed) == 0 {
		return Check{Status: Fail, Detail: "no coding agent found (" + agents.DisplayNames(reg.Supported()) + ")", Fix: "install one, then terma setup"}
	}
	if len(connected) == 0 {
		return Check{Status: Fail, Detail: strings.Join(installed, ", ") + " installed but not exporting to " + otlpURL, Fix: "terma setup"}
	}
	detail := strings.Join(connected, ", ") + " → " + otlpURL
	if len(repoDecides) == 0 {
		return Check{Status: Pass, Detail: detail}
	}
	qualifier := "only where a repository asks"
	if len(repoDecides) < len(connected) {
		qualifier = strings.Join(repoDecides, ", ") + ": " + qualifier
	}
	detail += " (" + qualifier + ")"
	if !bound {
		return Check{Status: Pass, Detail: detail}
	}
	if len(silent) == 0 {
		return Check{Status: Pass, Detail: detail + "; this repository asks"}
	}
	return Check{
		Status: Fail,
		Detail: detail + "; this repository does not route " + strings.Join(silent, ", ") + " to its project, so its sessions send nothing",
		Fix:    "terma setup",
	}
}

func RelayCheck(reg *agents.Registry, relay Relay, keys Keys, projectID, env string, selected []string, signInFix string) Check {
	addr, running := relay.Addr, relay.Running
	if !running && relay.Squatted {
		return Check{Status: Fail, Detail: "another process is listening on " + addr + " and receives the agents' telemetry",
			Fix: "stop it, or move the relay with `terma setup --relay-addr <host:port>`"}
	}
	if running && relay.Environment != "" && env != "" && relay.Environment != env {
		return Check{Status: Fail,
			Detail: "the local relay on " + addr + " delivers to the " + relay.Environment + " environment, not this profile's " + env + ", so it forwards none of this profile's sessions",
			Fix:    "terma setup"}
	}
	if relay.TokenUnusable {
		return Check{Status: Fail, Detail: "the local relay's token is empty or unreadable, so it refuses what the agents export", Fix: "terma setup"}
	}
	mine := func(e agents.Agent) bool {
		if len(selected) == 0 {
			return reg.IsSupported(e.Name())
		}
		return slices.ContainsFunc(agents.Selections(e), func(s string) bool { return slices.Contains(selected, s) })
	}
	var wrong, why []string
	for _, e := range reg.With[agents.RelayExporter]() {
		if pointed, known := e.RelayPointed(addr); mine(e) && known && !pointed {
			wrong = append(wrong, e.DisplayName())
			if c, ok := e.(agents.RelayChecker); ok {
				if detail, _, problem := c.RelayProblem(addr); problem {
					why = append(why, detail)
				}
			}
		} else if c, ok := e.(agents.RelayTokenChecker); ok && mine(e) && known && relay.Token != "" {
			if matches, known := c.RelayTokenCurrent(relay.Token); known && !matches {
				wrong = append(wrong, e.DisplayName())
				why = append(why, e.DisplayName()+"'s exporter presents a relay token other than the relay's, which refuses it")
			}
		}
	}
	if len(wrong) > 0 {
		detail := strings.Join(wrong, " and ") + " not exporting to the local relay"
		if len(why) > 0 {
			detail += ": " + strings.Join(why, "; ")
		}
		return Check{Status: Fail, Detail: detail, Fix: "terma setup"}
	}
	if !running && relay.LastFailure != "" {
		return Check{Status: Warn, Detail: "the local relay last failed to start: " + relay.LastFailure, Fix: "terma setup"}
	}
	if relay.ServiceInstalled && relay.ServiceUnavailable && (!relay.ServiceCurrent || running && relay.HookStarted) {
		return Check{Status: Warn,
			Detail: "the relay service cannot run here, because systemd is not running; a hook starts the relay when an agent needs it",
			Fix:    "terma setup --relay-service off"}
	}
	if relay.ServiceInstalled && !relay.ServiceCurrent {
		return Check{Status: Warn,
			Detail: "the relay service was written by an earlier terma, or for another binary or environment, so the system may not start this relay",
			Fix:    "terma setup"}
	}
	if relay.ServiceInstalled && running && relay.HookStarted {
		return Check{Status: Warn,
			Detail: "a relay a hook started holds " + addr + ", so the relay service waits behind it and misses what agents export before their first hook",
			Fix:    "terma setup"}
	}
	if running && relay.Earlier {
		return Check{Status: Warn,
			Detail: "the local relay still runs terma " + relay.Version + ", an earlier release; it hands over to this one once it holds nothing, or at the next agent hook",
			Fix:    "terma setup"}
	}
	for _, e := range reg.With[agents.RelayExporter]() {
		if c, ok := e.(agents.RelayChecker); ok && mine(e) {
			if detail, fix, problem := c.RelayProblem(addr); problem {
				return Check{Status: Warn, Detail: detail, Fix: fix}
			}
		}
	}
	state := "starts with the next hook"
	if running {
		state = "running"
	}
	switch {
	case projectID == "":
		return Check{Status: Warn, Detail: "local relay on " + addr + " (" + state + "); no project is chosen, so no session is forwarded", Fix: "terma setup"}
	case !keys.has("", projectID) && !slices.ContainsFunc(reg.With[agents.RelayExporter](), func(e agents.RelayExporter) bool { return keys.has(e.Name(), projectID) }):
		return Check{Status: Warn, Detail: "local relay on " + addr + " (" + state + "); no sign-in or key for this project on this machine, so its sessions wait", Fix: signInFix}
	}
	if !relay.ServiceInstalled && !relay.ServiceUnavailable {
		state += "; with no relay service, what an agent exports before its first hook can be lost (`terma setup --relay-service on` keeps the relay running)"
	}
	return Check{Status: Pass, Detail: "local relay on " + addr + ", " + state}
}

const NoRepositoriesStep = "List repositories, or collect every session, for the project in the Terma web app; until then, nothing is collected."

const NoPolicyStep = "Set up your project's collection policy in the Terma web app; until then, nothing is collected."

func ProjectLabel(cfg *config.Config) string {
	id := cfg.Policy.Project()
	if id == "" {
		return "your project"
	}
	label := "project " + id
	if cfg.ProjectName != "" && cfg.Project == id {
		label = "project " + strconv.Quote(cfg.ProjectName) + " (" + id[:min(len(id), 8)] + ")"
	}
	if org := cmp.Or(cfg.OrganizationName, cfg.OrganizationID); org != "" {
		label += " in " + org
	}
	if cfg.Environment != "" && cfg.Environment != config.EnvProd {
		label += " (" + cfg.Environment + ")"
	}
	return label
}

func NothingCollectedStep(p config.Policy) string {
	if p.Unset {
		return NoPolicyStep
	}
	return NoRepositoriesStep
}

func RepositoryCheck(policy config.Policy, project, gitDir string, repoErr error) Check {
	switch {
	case repoErr != nil:
		return Check{Status: Fail, Detail: repoErr.Error()}
	case !policy.Validated():
		return Check{Status: Warn, Detail: "no project collection policy on this machine, so nothing is collected", Fix: "terma setup"}
	case policy.Unset:
		return Check{Status: Warn, Detail: cmp.Or(project, "your project") + " has no collection policy", Fix: NoPolicyStep}
	case policy.AdmitsNone():
		return Check{Status: Warn, Detail: "your project lists no repositories", Fix: NoRepositoriesStep}
	case gitDir == "":
		return Check{Status: Warn, Detail: "not a git repository, so nothing here is collected"}
	}
	id := config.Repository{Origin: gitx.RepositoryFS(gitDir)}
	switch {
	case id.Origin == "":
		return Check{Status: Warn, Detail: "no origin a project could list (none, or a local path), so nothing here is collected"}
	case policy.Admits(id):
		return Check{Status: Pass, Detail: id.Origin + " is in the project's repositories"}
	}
	if host, path, _ := strings.Cut(id.Origin, "/"); !strings.Contains(host, ".") && !strings.EqualFold(host, "localhost") {
		return Check{Status: Warn,
			Detail: "origin's host " + host + " is not a domain, most likely an SSH host alias from ~/.ssh/config; terma matches the host in the URL, so nothing here is collected",
			Fix: "point origin at the real host, the HostName for " + host + " in ~/.ssh/config, and keep your key: " +
				"git remote set-url origin 'git@<real host>:" + strings.ReplaceAll(path, "'", `'\''`) + ".git' && " +
				`git config core.sshCommand "ssh -i ~/.ssh/<your key> -o IdentitiesOnly=yes"`}
	}
	return Check{Status: Warn, Detail: id.Origin + " is not in the project's repositories, so nothing here is collected",
		Fix: "add " + id.Origin + " to the project in the Terma web app"}
}
