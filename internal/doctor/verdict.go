package doctor

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/repohooks"
)

type CommitHooks int

const (
	CommitHooksOff CommitHooks = iota
	CommitHooksUnadmitted
	CommitHooksOwnPath
	CommitHooksGlobalPath
	CommitHooksLooping
	CommitHooksTaken
	CommitHooksNotYet
	CommitHooksInstalled
	CommitHooksChained
)

func JudgeCommitHooks(gitDir string, policy config.Policy, now time.Time) CommitHooks {
	wanted := stampsCommits(policy, now)
	return judgeCommitHooks(gitDir, wanted, wanted && policy.Admits(config.Repository{Origin: gitx.RepositoryFS(gitDir)}))
}

func stampsCommits(policy config.Policy, now time.Time) bool {
	return policy.Validated() && !policy.Expired(now) && policy.GitHooks
}

func judgeCommitHooks(gitDir string, wanted, admitted bool) CommitHooks {
	admitted = wanted && admitted
	installed, chained := repohooks.Installed(gitDir)
	scope := repohooks.HooksPathScope(gitDir)
	switch {
	case scope == "global" && admitted:
		return CommitHooksGlobalPath
	case scope != "" && admitted:
		return CommitHooksOwnPath
	case scope == "" && repohooks.Looped(gitDir):
		return CommitHooksLooping
	case scope == "" && installed && chained:
		return CommitHooksChained
	case scope == "" && installed:
		return CommitHooksInstalled
	case !wanted:
		return CommitHooksOff
	case !admitted:
		return CommitHooksUnadmitted
	case repohooks.Taken(gitDir):
		return CommitHooksTaken
	}
	return CommitHooksNotYet
}

func commitsClearEdits(env Env, now time.Time) bool {
	pol := env.Config.Policy.InForce(env.Config.OrganizationID, env.Config.AuthURL)
	stamped := stampsCommits(pol, now) && pol.Admits(config.Repository{Origin: gitx.RepositoryFS(env.GitDir)})
	if env.Routing != nil {
		_, project := RoutedRepository(*env.Routing, env.GitDir, env.RepoErr, now)
		stamped = project != nil && project.Policy.GitHooks
	}
	if env.GitDir == "" || !stamped {
		return false
	}
	verdict := judgeCommitHooks(env.GitDir, true, true)
	return verdict == CommitHooksInstalled || verdict == CommitHooksChained
}

type StatusLineCapture int

const (
	StatusLineNotWrapped StatusLineCapture = iota
	StatusLineUnknown
	StatusLineOverridden
	StatusLineBehind
	StatusLineDefault
	StatusLineReplaced
	StatusLineSwitchedOff
)

type StatusLineVerdict struct {
	Capture    StatusLineCapture
	Err        error
	Overrides  []string
	Renderer   string
	Stacked    bool
	ConfigPath string
	ReadOnly   bool
	Agent      string
}

func StatusLineAgents(reg *agents.Registry) []agents.StatusLiner {
	return reg.With[agents.StatusLiner]()
}

func checkedStatusLines(ctx context.Context, reg *agents.Registry, chosen []string) []agents.StatusLiner {
	var out []agents.StatusLiner
	for _, a := range StatusLineAgents(reg) {
		picked := len(chosen) == 0 || slices.ContainsFunc(agents.Selections(a), func(s string) bool { return slices.Contains(chosen, s) })
		if picked && reg.IsSupported(a.Name()) && a.Installed(ctx) {
			out = append(out, a)
		}
	}
	return out
}

func (d *run) statusLine(a agents.StatusLiner) Check {
	repoRoot := ""
	if d.env.RepoErr == nil {
		repoRoot = d.env.Root
	}
	return StatusLineCheck(JudgeStatusLine(a, repoRoot))
}

func JudgeStatusLine(s agents.StatusLiner, repoRoot string) StatusLineVerdict {
	st, err := s.StatusLineState(repoRoot)
	v := ClassifyStatusLine(st, err)
	switch v.Capture {
	case StatusLineSwitchedOff, StatusLineReplaced, StatusLineNotWrapped:
		if config.PathReadOnly(st.ConfigPath) {
			v.ReadOnly = true
			if v.Capture != StatusLineSwitchedOff && agents.DeclarativeTarget(s, st.ConfigPath) {
				v.Agent = s.Name()
			}
		}
	}
	return v
}

func ClassifyStatusLine(st agents.StatusLineState, err error) StatusLineVerdict {
	v := StatusLineVerdict{Err: err, Overrides: st.Overrides, Renderer: st.Renderer, Stacked: st.Stacked, ConfigPath: st.ConfigPath}
	switch {
	case err != nil:
		v.Capture = StatusLineUnknown
	case len(st.Overrides) > 0:
		v.Capture = StatusLineOverridden
	case st.Installed && st.Renderer != "":
		v.Capture = StatusLineBehind
	case st.Installed:
		v.Capture = StatusLineDefault
	case st.Disabled:
		v.Capture = StatusLineSwitchedOff
	case st.Replaced:
		v.Capture = StatusLineReplaced
	default:
		v.Capture = StatusLineNotWrapped
	}
	return v
}

type Route int

const (
	RouteNone Route = iota
	RouteOtherProject
	RouteGlobal
	RouteRepoDecides
)

type HarnessFacts struct {
	Status                       harness.Status
	Err                          error
	RepoAsks, LocalScope         bool
	EmissionProblem, EmissionFix string
}

type HarnessVerdict struct {
	Name, DisplayName string
	Route             Route
	HarnessFacts
	OtherProject  string
	SendsGlobally bool
}

func (v HarnessVerdict) Reaches(bound bool) bool {
	if v.EmissionProblem != "" {
		return false
	}
	switch v.Route {
	case RouteGlobal:
		return true
	case RouteRepoDecides:
		return !bound || v.RepoAsks
	}
	return false
}

func GatherHarness(reg *agents.Registry, h harness.Harness, projectID, root string) HarnessFacts {
	st, err := h.Status()
	_, scoped := h.Local(root)
	f := HarnessFacts{
		Status:     st,
		Err:        err,
		RepoAsks:   RepoAsks(h, root),
		LocalScope: scoped,
	}
	f.EmissionProblem, f.EmissionFix = emissionProblem(reg, h, root, projectID, &f)
	return f
}

func emissionProblem(reg *agents.Registry, h harness.Harness, root, projectID string, f *HarnessFacts) (string, string) {
	if root == "" {
		return "", ""
	}
	st := f.Status
	if c, ok := reg.Find[agents.EmissionChecker](h.Name()); ok {
		name := h.DisplayName()
		effective, err := c.EmissionStatus(root)
		if err != nil {
			return "could not read effective telemetry settings: " + err.Error(), "repair the " + name + " settings file named above, then restart " + name
		}
		if effective.Endpoint == "" {
			return "", ""
		}
		if !effective.Connected {
			return "telemetry is disabled (" + c.TelemetrySwitch() + "); sessions here send nothing",
				"enable " + c.TelemetrySwitch() + " in " + name + "'s user/repository settings, then restart " + name
		}
		st = effective
		f.RepoAsks = len(effective.Signals) > 0
	} else if scoped, ok := h.Local(root); ok {
		local, err := scoped.Status()
		if err != nil {
			return "could not read repository telemetry settings: " + err.Error(), "repair the repository telemetry settings file"
		}
		if local.HasPolicy {
			st = local
		}
	}
	if len(st.Signals) != 0 {
		return "", ""
	}
	if len(f.Status.Signals) == 0 && !f.RepoAsks {
		if scoped, ok := h.Local(root); ok {
			local, err := scoped.Status()
			if err == nil && !local.HasPolicy && st.ConfigPath == f.Status.ConfigPath {
				return "", ""
			}
		} else {
			return "", ""
		}
	}
	if _, offOnly := h.(harness.LocalOffOnly); offOnly {
		return fmt.Sprintf("no OTLP telemetry signals enabled by %s; sessions here send nothing", st.ConfigPath),
			"run `terma setup` to point " + h.DisplayName() + " at the relay machine-wide (a repository cannot turn its telemetry on), then restart it"
	}
	return fmt.Sprintf("no OTLP telemetry signals enabled by %s; sessions here send nothing", st.ConfigPath),
		"review the export switches in the settings file named above (including the traces beta switch); run `terma setup` to point " + h.DisplayName() + " at the relay machine-wide, then restart it"
}

func JudgeHarness(f HarnessFacts, otlpURL, projectID string) HarnessVerdict {
	v := HarnessVerdict{HarnessFacts: f}
	st := f.Status
	global := f.Err == nil && st.Connected && st.Endpoint == otlpURL
	other := global && projectID != "" && st.ProjectID != "" && st.ProjectID != projectID
	silent := global && len(st.Signals) == 0
	v.SendsGlobally = global && !other && !silent
	switch {
	case other:
		v.Route, v.OtherProject = RouteOtherProject, st.ProjectID
	case global && !silent:
		v.Route = RouteGlobal
	case global:
		v.Route = RouteRepoDecides
	default:
		v.Route = RouteNone
	}
	return v
}

func JudgeHarnesses(ctx context.Context, reg *agents.Registry, otlpURL, projectID, root string) []HarnessVerdict {
	var out []HarnessVerdict
	for _, h := range reg.Harnesses() {
		if !h.Detect(ctx).Found {
			continue
		}
		v := JudgeHarness(GatherHarness(reg, h, projectID, root), otlpURL, projectID)
		v.Name, v.DisplayName = h.Name(), h.DisplayName()
		out = append(out, v)
	}
	return out
}

func RepoAsks(h harness.Harness, root string) bool {
	if root == "" {
		return false
	}
	local, ok := h.Local(root)
	if !ok {
		return false
	}
	st, err := local.Status()
	return err == nil && len(st.Signals) > 0
}
