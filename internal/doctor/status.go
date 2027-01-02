package doctor

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/harness"
	termaproject "github.com/miradorlabs/terma-cli/internal/project"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

type Row struct{ Label, Value string }

type LocalReport struct {
	Rows   []Row
	Checks []Check
}

func Local(ctx context.Context, env Env) (LocalReport, error) {
	var rep LocalReport
	add := func(label, format string, args ...any) {
		rep.Rows = append(rep.Rows, Row{label, fmt.Sprintf(format, args...)})
	}
	cfg, p := env.Config, env.Probes
	account, authOK := SignIn(cfg, p)
	add("Account", "%s", account)
	rep.Rows = append(rep.Rows, machineRows(cfg, env.Routing != nil)...)
	now := time.Now()
	if env.Routing != nil {
		rep.Rows = append(rep.Rows, ProjectRows(*env.Routing, now)...)
	}

	root, gitDir, reg := env.Root, env.GitDir, env.Agents
	projectID := cmp.Or(cfg.ProjectID, cfg.Policy.ProjectID)
	admission := Check{Status: Pass}
	hooks := Check{Status: Skip}
	pol := cfg.Policy.InForce(cfg.OrganizationID, cfg.AuthURL)
	if env.Routing != nil {
		c, project := RoutedRepository(*env.Routing, gitDir, env.RepoErr, now)
		admission = c
		if env.RepoErr != nil {
			add("Repository", "not inside a git repository")
		} else {
			add("Repository", "%s", admission.Detail)
			if gitDir == "" {
				add("Hooks", "Git hooks skipped (not a Git repository)")
			} else {
				hooks = CommitHooksCheck(judgeCommitHooks(gitDir, project != nil && project.Policy.GitHooks, project != nil))
				hooks.Key = KeyHooks
				add("Hooks", "%s", hooks.Detail)
			}
			if admission.Status == Pass {
				work, err := workRows(env, now)
				if err != nil {
					return LocalReport{}, err
				}
				rep.Rows = append(rep.Rows, work...)
			}
		}
		if project != nil {
			pol = project.Policy
		} else {
			pol = config.Policy{}
		}
		projectID = routedProjectID(*env.Routing, project, now)
	} else if env.RepoErr != nil {
		add("Repository", "not inside a git repository")
	} else {
		admission.Detail = "every session, in global mode: " + GlobalDestination(cfg)
		if !pol.Global() {
			admission = RepositoryCheck(pol, ProjectLabel(cfg), gitDir, nil)
		}
		add("Repository", "%s", admission.Detail)
		if gitDir == "" {
			add("Hooks", "Git hooks skipped (not a Git repository)")
		} else {
			hooks = CommitHooksCheck(JudgeCommitHooks(gitDir, pol, now))
			hooks.Key = KeyHooks
			add("Hooks", "%s", hooks.Detail)
		}
		if admission.Status == Pass {
			work, err := workRows(env, now)
			if err != nil {
				return LocalReport{}, err
			}
			rep.Rows = append(rep.Rows, work...)
		}
	}

	var export Check
	if claim.Enabled(env.StateDir) && p.Relay != nil {
		export = RelayCheck(reg, p.Relay(), p.Keys, projectID, cfg.Environment, cfg.Harnesses, p.signInFix())
		export.Key = KeyHarness
		add("Agents", "%s", export.Detail)
		if export.Fix != "" {
			add("", "→ %s", export.Fix)
		}
	} else {
		var connected []string
		verdicts := JudgeHarnesses(ctx, reg, cfg.OTLPURL, projectID, root)
		for _, v := range verdicts {
			suffix, ok := AgentSummary(v, admission.Status == Pass)
			if ok {
				connected = append(connected, v.DisplayName)
			}
			add("Agent", "%s %s", v.DisplayName, suffix)
			for _, a := range StatusLineAgents(reg) {
				if v.Name == a.Name() && ok {
					add("Status line", "%s", StatusLineSummary(JudgeStatusLine(a, root)))
				}
			}
		}
		if len(connected) == 0 {
			add("Agent", "none connected — run `terma setup`")
		}
		export = HarnessCheck(reg, verdicts, cfg.OTLPURL, projectID, admission.Status == Pass)
	}
	if env.RepoErr == nil {
		rep.Rows = append(rep.Rows, repoPolicyRows(reg, root)...)
	}

	backendOK := false
	if p.Spool != nil {
		if s := p.Spool(); s.Open {
			backendOK = true
			line := fmt.Sprintf("%d event(s) queued", s.Queued)
			if !s.NextAttempt.IsZero() && time.Now().Before(s.NextAttempt) {
				line += fmt.Sprintf(", delivery failing (retry at %s)", s.NextAttempt.Local().Format(time.Kitchen))
				backendOK = false
			} else if next, open := s.Windows[projectID]; open && projectID != "" {
				line += fmt.Sprintf(", delivery failing for this project (retry at %s)", next.Local().Format(time.Kitchen))
				backendOK = false
			}
			if projectID != "" {
				key := keyOf(p.Keys, projectID)
				switch {
				case key != "" && authOK:
					line += heldOrSent(s, key)
				case key != "":
					line += ", waiting for a working sign-in"
					backendOK = false
				default:
					line += ", no sign-in or project key (run `" + p.signInFix() + "`)"
					backendOK = false
				}
			}
			add("Spool", "%s", line)
		}
	}

	rep.Checks = []Check{BinaryCheck(env.Exe, env.HookExecutable, env.BinDirs), unlessCaptureOff(pol, export), {Key: KeyBackend, Status: Skip, Inconclusive: true}}
	if !authOK {
		rep.Checks = append(rep.Checks, Check{Status: Fail, Fix: p.signInFix()})
	}
	if env.Routing != nil {
		if tc := ProjectsCheck(*env.Routing, now); tc.Status != Pass {
			tc.Key = KeyProjects
			rep.Checks = append(rep.Checks, tc)
		}
	}
	if rl := relayFacts(p); rl.lostRecently() {
		oc := OutboxCheck(rl)
		oc.Key = KeyOutbox
		add("Records lost", "%s", oc.Detail)
		rep.Checks = append(rep.Checks, oc)
	}
	if c, ok := AgentHooksCheckIn(ctx, reg, cfg.Harnesses, env.HookExecutable, env.hookEnv()); ok && c.Status != Pass {
		add("Agent hooks", "%s", c.Detail)
		rep.Checks = append(rep.Checks, c)
	}
	if hooks.Status == Warn || hooks.Status == Fail {
		rep.Checks = append(rep.Checks, hooks)
	}
	if admission = unlessCaptureOff(pol, admission); admission.Status != Pass {
		rep.Checks = append(rep.Checks, admission)
	}
	if !backendOK {
		rep.Checks = append(rep.Checks, Check{Status: Warn, Fix: "terma doctor"})
	}
	return rep, nil
}

func SignIn(cfg *config.Config, p Probes) (detail string, ok bool) {
	if cfg.APIKey != "" {
		return "server key (TERMA_API_KEY)", true
	}
	if p.Credential == nil {
		return "not signed in — run `terma setup`", false
	}
	cred, err := p.Credential()
	damaged, isDamaged := errors.AsType[*config.DamagedFileError](err)
	switch {
	case err == nil && cred.SignInAfterUpdate:
		return "not signed in — terma was updated and now signs in once per person: run `terma setup`", false
	case err == nil && cred.Retired:
		return "this sign-in is retired — run `" + RetiredFix + "`", false
	case err == nil && cred.Locked:
		return "credentials unreadable: the system keychain is locked or unavailable", false
	case err != nil && cfg.ServerKeySignIn:
		return "not signed in — run `TERMA_API_KEY=<the project's server key> terma setup`", false
	case isDamaged:
		return damaged.Error(), false
	case err != nil:
		return "not signed in — run `terma setup`", false
	case cred.ServerKey == "" && cred.OtherEnvironment:
		return "signed in against a different environment — run `terma setup`", false
	case cred.Interrupted:
		return cmp.Or(cred.Email, "signed in") + ", but the sign-in was interrupted and what is collected waits here — run `terma setup`", false
	case cred.ServerKey != "" && cred.OtherEnvironment:
		return "server key set up against a different auth host — run `TERMA_API_KEY=<the project's server key> terma setup`", false
	case cred.ServerKey != "":
		return "server key " + cred.ServerKey + " in " + cmp.Or(cfg.OrganizationName, cred.OrganizationID), true
	}
	return fmt.Sprintf("%s in %s%s, credentials %s", cmp.Or(cred.Email, "signed in"), cmp.Or(cfg.OrganizationName, cred.OrganizationID), cred.Origin(), cred.Storage()), true
}

func heldOrSent(s SpoolState, key string) string {
	const held = "held until the sign-in that recorded them is back"
	switch {
	case s.Held == 0:
		return ", sent with " + key
	case s.Held >= s.Queued:
		return ", " + held
	}
	return fmt.Sprintf(", %d %s, the rest sent with %s", s.Held, held, key)
}

const captureOff = "the collection policy has not been refreshed for over a week"

func machineRows(cfg *config.Config, routed bool) []Row {
	var rows []Row
	if !routed {
		switch {
		case cfg.Policy.Validated() && cfg.Policy.Expired(time.Now()):
			rows = append(rows, Row{"Capture", "off: " + captureOff + " — run `terma setup`"})
		case cfg.Policy.Validated():
			rows = append(rows, Row{"Collecting", PolicySummary(cfg.Policy)})
		}
	}
	switch {
	case cfg.Environment != config.EnvProd:
		rows = append(rows, Row{"Environment", fmt.Sprintf("%s (%s)", cfg.Environment, cfg.AuthURL)})
	case cfg.AuthURL != config.DefaultAuthURL:
		rows = append(rows, Row{"Endpoints", fmt.Sprintf("custom, from profile %s (%s)", cfg.ProfileName, cfg.AuthURL)})
	}
	return rows
}

func workRows(env Env, now time.Time) ([]Row, error) {
	storeDir, err := termaproject.StoreDir(env.StateDir, env.Root, env.GitDir)
	if err != nil {
		return nil, err
	}
	var rows []Row
	store := session.Open(storeDir)
	if active, fresh := store.Active(now, 4*time.Hour); active != nil && fresh {
		rows = append(rows, Row{"Session", cmp.Or(active.ToolLabel(), "an agent") + " session active"})
	}
	if manifests, _ := store.Manifests(); len(manifests) > 0 {
		pending, sessions := 0, 0
		for _, m := range manifests {
			if len(m.Files) > 0 {
				pending += len(m.Files)
				sessions++
			}
		}
		if pending > 0 && commitsClearEdits(env, now) {
			rows = append(rows, Row{"Uncommitted", fmt.Sprintf("%d %s edited by agents in %d %s", pending, pick(pending == 1, "file", "files"), sessions, pick(sessions == 1, "session", "sessions"))})
		}
	}
	return rows, nil
}

func repoPolicyRows(reg *agents.Registry, root string) []Row {
	var rows []Row
	for _, h := range reg.Harnesses() {
		local, ok := h.Local(root)
		if !ok {
			continue
		}
		st, err := local.Status()
		if err != nil || st.ManagedKeys == 0 || isUserConfig(h, st.ConfigPath) {
			continue
		}
		rows = append(rows, Row{"Local", fmt.Sprintf("%s ships %s from this repository (%s)", h.DisplayName(), shipment(st), gitx.Relativize(root, st.ConfigPath))})
	}
	return rows
}

func isUserConfig(h harness.Harness, path string) bool {
	user, err := h.ConfigPath()
	if err != nil {
		return false
	}
	a, aerr := os.Stat(user)
	b, berr := os.Stat(path)
	return aerr == nil && berr == nil && os.SameFile(a, b)
}

func keyOf(keys Keys, projectID string) string {
	if keys == nil {
		return ""
	}
	return keys("", projectID)
}

func AgentSummary(v HarnessVerdict, bound bool) (string, bool) {
	return agentLine(v, bound), v.Reaches(bound)
}

func agentLine(v HarnessVerdict, bound bool) string {
	if v.EmissionProblem != "" {
		return "→ " + v.EmissionProblem + " — " + v.EmissionFix
	}
	switch v.Route {
	case RouteGlobal:
		return "→ connected"
	case RouteOtherProject:
		return "→ reporting to project " + v.OtherProject + ", not this one — run `terma setup`"
	case RouteRepoDecides:
		if bound && !v.RepoAsks {
			return "→ no telemetry: sessions here send nothing (run `terma setup`)"
		}
		return "→ connected; repositories decide what is sent"
	}
	if v.Err != nil {
		return "(error)"
	}
	return "→ not connected"
}

func StatusLineSummary(v StatusLineVerdict) string {
	switch v.Capture {
	case StatusLineUnknown:
		return "unknown (" + v.Err.Error() + ")"
	case StatusLineOverridden:
		return "overridden here by " + strings.Join(v.Overrides, ", ") + " — plan usage is not captured in this repository"
	case StatusLineBehind:
		return "capturing plan usage; your own (" + output.SanitizeTerminal(v.Renderer) + ") runs behind it"
	case StatusLineDefault:
		if v.Stacked {
			return "capturing plan usage; the agent's own line is unchanged"
		}
		return "capturing plan usage (terma's default line)"
	case StatusLineSwitchedOff:
		return statusLineSummaryLine(`switched off ("enabled": false) — plan usage is NOT captured`, v)
	case StatusLineReplaced:
		return statusLineSummaryLine("replaced by your own since terma wrapped it — plan usage is NOT captured", v)
	}
	return statusLineSummaryLine("not wrapped — plan usage is NOT captured", v)
}

func statusLineSummaryLine(prefix string, v StatusLineVerdict) string {
	if !v.ReadOnly {
		return prefix + " (run `terma setup`)"
	}
	where := "config"
	if v.ConfigPath != "" {
		where = output.TildePath(v.ConfigPath)
	}
	return prefix + "; " + where + " is read-only: " + statusLineReadOnlyFix(v, "it")
}

func shipment(st harness.Status) string {
	signals := "nothing"
	if len(st.Signals) > 0 {
		parts := make([]string, 0, len(st.Signals))
		for _, s := range st.Signals {
			parts = append(parts, string(s))
		}
		slices.Sort(parts)
		signals = strings.Join(parts, ",")
	}
	return signals
}

func PolicySummary(p config.Policy) string {
	entries := make([]string, len(p.Repositories))
	for i, raw := range p.Repositories {
		entries[i] = entryLabel(p, raw)
	}
	scope := "sessions in the project's repositories (" + strings.Join(entries, ", ") + ")"
	switch {
	case p.Global():
		scope = "every session on this machine"
	case p.Unset:
		return "nothing yet: your project has no collection policy"
	case p.AdmitsNone():
		return "nothing yet: your project lists no repositories"
	}
	switch {
	case p.IncludePrompts && p.IncludeToolContent:
		return scope + ", with prompts and tool content"
	case p.IncludePrompts:
		return scope + ", with prompts, without tool content"
	case p.IncludeToolContent:
		return scope + ", with tool content, without prompts"
	}
	return scope + ", without prompts or tool content"
}

func entryLabel(p config.Policy, raw string) string {
	if e, ok := config.ParseEntry(raw, p.Wildcards); ok && e.Wildcard() {
		return "every repository under " + strings.TrimSuffix(strings.TrimSpace(raw), "/*")
	}
	return raw
}
