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

func (env Env) hookEnv() map[string]string {
	return hookmgr.HookEnv(env.ConfigDir, env.StateDir, os.Getenv)
}

func judgeAgentHooks(a agents.UserHooks, exe string, env map[string]string) (hooksVerdict, string) {
	paths, err := agents.UserHooksPaths(a)
	if err != nil {
		return hooksMissing, err.Error()
	}
	verdict, other := hooksInPlace, ""
	var missing []string
	for _, path := range paths {
		switch v, detail := judgeHooksFile(a, path, exe, env); v {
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

func judgeHooksFile(a agents.UserHooks, path, exe string, env map[string]string) (hooksVerdict, string) {
	dir := filepath.Dir(path)
	data, _ := os.ReadFile(path)
	env = hookmgr.PreservedHookEnv(hookmgr.TermaHookEnv(data), env)
	plan, err := a.PlanUserHooks(dir, agents.HookCommand(a, exe, env), true)
	if err != nil {
		return hooksMissing, err.Error()
	}
	termas := hookmgr.TermaPaths(data)
	if plan.Empty() {
		if slices.ContainsFunc(termas, bare) {
			return hooksOnPath, ""
		}
		return hooksInPlace, ""
	}
	for _, other := range termas {
		if other == exe || procinfo.IsNixStorePath(other) {
			continue
		}
		if plan, err := a.PlanUserHooks(dir, agents.HookCommand(a, other, env), true); err != nil || !plan.Empty() {
			continue
		}
		switch {
		case procinfo.SameBinary(other, exe) && bare(other):
			return hooksOnPath, ""
		case procinfo.SameBinary(other, exe):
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
