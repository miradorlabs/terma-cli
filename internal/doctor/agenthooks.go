package doctor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
	"github.com/miradorlabs/terma-cli/internal/procinfo"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

func AgentHooksCheck(ctx context.Context, reg *agents.Registry, mine []string, exe string) (Check, bool) {
	return AgentHooksCheckIn(ctx, reg, mine, exe, nil)
}

func AgentHooksCheckIn(ctx context.Context, reg *agents.Registry, mine []string, exe string, env map[string]string) (Check, bool) {
	var chosen []agents.UserHooks
	for _, a := range reg.With[agents.UserHooks]() {
		if _, exports := a.(agents.RelayExporter); !exports && reg.IsSupported(a.Name()) &&
			slices.ContainsFunc(agents.Selections(a), func(s string) bool { return slices.Contains(mine, s) }) {
			chosen = append(chosen, a)
		}
	}
	if len(chosen) == 0 {
		return Check{}, false
	}
	if exe == "" {
		return Check{Key: KeyAgentHooks, Status: Warn, Fix: "terma setup",
			Detail: "could not tell which terma this is, so terma's hooks were not checked for " + names(ctx, chosen)}, true
	}
	var ok, others, missing, onPath []string
	for _, a := range chosen {
		label := name(ctx, a)
		switch verdict, detail := judgeAgentHooks(a, exe, env); verdict {
		case hooksInPlace:
			ok = append(ok, label)
		case hooksOnPath:
			ok = append(ok, label)
			onPath = append(onPath, a.DisplayName())
		case hooksRunOther:
			others = append(others, label+" (they run "+detail+")")
		default:
			missing = append(missing, label+" ("+detail+")")
		}
	}
	switch {
	case len(missing) > 0:
		return Check{Key: KeyAgentHooks, Status: Fail, Fix: "terma setup",
			Detail: "terma's hooks are missing, switched off or out of date for " + strings.Join(missing, ", ")}, true
	case len(others) > 0:
		return Check{Key: KeyAgentHooks, Status: Warn, Fix: "terma setup, to point them at this terma",
			Detail: "terma's hooks run another terma for " + strings.Join(others, ", ")}, true
	}
	detail := "terma's hooks run for " + strings.Join(ok, ", ")
	if len(onPath) > 0 {
		detail += "; the " + strings.Join(onPath, ", ") + " hooks find terma on PATH, so start those agents where terma is on PATH, or set the hooks up with terma's full path"
	}
	return Check{Key: KeyAgentHooks, Status: Pass, Detail: detail}, true
}

func timeAgentHooks(ctx context.Context, env Env, mine []string, timed func(key, name string, fn func() Check)) {
	if c, ok := AgentHooksCheckIn(ctx, env.Agents, mine, env.HookExecutable, env.hookEnv()); ok {
		timed(KeyAgentHooks, "agent hooks in place", func() Check { return c })
	}
}

type hooksVerdict int

const (
	hooksMissing hooksVerdict = iota
	hooksInPlace
	hooksRunOther
	hooksOnPath
)

type AgentConnectedOptions struct {
	Exe         string
	Env         map[string]string
	ManagedRoot string
}

func AgentConnected(a agents.Agent, opts AgentConnectedOptions) bool {
	if m, ok := a.(agents.ManagedHooks); ok {
		switch managedHooksState(m, opts.ManagedRoot) {
		case hookmgr.ManagedHooksDisabled:
			return false
		case hookmgr.ManagedHooksActive:
			return true
		}
	}
	if u, ok := a.(agents.UserHooks); ok {
		v, _ := judgeAgentHooksStatic(u, opts.Exe, opts.Env)
		if v == hooksMissing {
			return false
		}
		if t, ok := a.(agents.UserHooksTrust); ok {
			present, trusted, err := t.UserHooksTrusted()
			if err != nil || !present || !trusted {
				return false
			}
		}
		return true
	}
	if p, ok := a.(agents.HookPlugin); ok {
		return p.HookPluginInstalled()
	}
	return false
}

func managedHooksState(m agents.ManagedHooks, root string) hookmgr.ManagedHooksState {
	if root == "" {
		return hookmgr.ManagedHooksNone
	}
	active := false
	for _, f := range m.ManagedHookFiles(root) {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		switch hookmgr.InspectManagedHooks(f, data) {
		case hookmgr.ManagedHooksDisabled:
			return hookmgr.ManagedHooksDisabled
		case hookmgr.ManagedHooksActive:
			active = true
		}
	}
	if active {
		return hookmgr.ManagedHooksActive
	}
	return hookmgr.ManagedHooksNone
}

func (env Env) hookEnv() map[string]string {
	return hookmgr.HookEnv(env.ConfigDir, env.StateDir, os.Getenv)
}

func judgeAgentHooks(a agents.UserHooks, exe string, env map[string]string) (hooksVerdict, string) {
	return judgeAgentHooksWith(a, exe, env, agents.UserHooksPaths, a.PlanUserHooks)
}

func judgeAgentHooksStatic(a agents.UserHooks, exe string, env map[string]string) (hooksVerdict, string) {
	return judgeAgentHooksWith(a, exe, env, agents.StaticUserHooksPaths, func(dir string, command func(string) string, install bool) (hookmgr.Plan, error) {
		return agents.PlanUserHooksStatic(a, dir, command, install)
	})
}

func judgeAgentHooksWith(a agents.UserHooks, exe string, env map[string]string, pathsFn func(agents.UserHooks) ([]string, error), planFn func(string, func(string) string, bool) (hookmgr.Plan, error)) (hooksVerdict, string) {
	paths, err := pathsFn(a)
	if err != nil {
		return hooksMissing, err.Error()
	}
	if len(paths) == 0 {
		return hooksMissing, "no hooks path"
	}
	verdict, other := hooksInPlace, ""
	var missing []string
	for _, path := range paths {
		switch v, detail := judgeHooksFileWith(a, path, exe, env, planFn); v {
		case hooksMissing:
			missing = append(missing, detail)
		case hooksRunOther:
			if verdict != hooksRunOther {
				verdict, other = hooksRunOther, detail
			}
		case hooksOnPath:
			if verdict == hooksInPlace {
				verdict = hooksOnPath
			}
		}
	}
	if len(missing) > 0 {
		return hooksMissing, strings.Join(missing, ", ")
	}
	return verdict, other
}

func judgeHooksFileWith(a agents.UserHooks, path, exe string, env map[string]string, planFn func(string, func(string) string, bool) (hookmgr.Plan, error)) (hooksVerdict, string) {
	dir := filepath.Dir(path)
	data, _ := os.ReadFile(path)
	termas := hookmgr.TermaPaths(data)
	if exe != "" {
		plan, err := planFn(dir, agents.HookCommand(a, exe, env), true)
		if err != nil {
			return hooksMissing, err.Error()
		}
		if plan.Empty() {
			if slices.ContainsFunc(termas, bare) {
				return hooksOnPath, ""
			}
			return hooksInPlace, ""
		}
	}
	for _, other := range termas {
		if other == exe || procinfo.IsNixStorePath(other) {
			continue
		}
		if plan, err := planFn(dir, agents.HookCommand(a, other, env), true); err != nil || !plan.Empty() {
			continue
		}
		switch {
		case exe != "" && procinfo.SameBinary(other, exe) && bare(other):
			return hooksOnPath, ""
		case exe != "" && procinfo.SameBinary(other, exe):
			return hooksInPlace, ""
		case procinfo.Runnable(other) && bare(other):
			found, _ := exec.LookPath(other)
			return hooksRunOther, output.TildePath(found)
		case procinfo.Runnable(other):
			return hooksRunOther, output.TildePath(other)
		}
	}
	return hooksMissing, output.TildePath(path)
}

func bare(p string) bool { return !strings.ContainsAny(p, `/\`) }

func name(ctx context.Context, a agents.UserHooks) string {
	if v, ok := a.(agents.VersionReporter); ok {
		if version := v.DetectedVersion(ctx); version != "" {
			return a.DisplayName() + " " + version
		}
		return a.DisplayName() + " (version unknown)"
	}
	return a.DisplayName()
}

func names(ctx context.Context, as []agents.UserHooks) string {
	out := make([]string, 0, len(as))
	for _, a := range as {
		out = append(out, name(ctx, a))
	}
	return strings.Join(out, ", ")
}
