package doctor

import (
	"context"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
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
	var ok, others, missing, onPath, printAgents []string
	roCount, writable, cleanEnvRO := 0, false, false
	for _, a := range chosen {
		label := name(ctx, a)
		verdict, issues := judgeAgentHooks(a, exe, env)
		if len(issues) == 0 {
			ok = append(ok, label)
			if verdict == hooksOnPath {
				onPath = append(onPath, a.DisplayName())
			}
			continue
		}
		var aMissing, aOthers []string
		for _, iss := range issues {
			ro := !iss.planErr && config.PathReadOnly(iss.path)
			switch {
			case ro:
				roCount++
				if agents.DeclarativeTarget(a, iss.path) && !slices.Contains(printAgents, a.Name()) {
					printAgents = append(printAgents, a.Name())
				}
				if _, clean := a.(agents.CleanHookEnv); clean && len(env) > 0 {
					cleanEnvRO = true
				}
			case !iss.planErr:
				writable = true
			}
			switch {
			case iss.verdict == hooksMissing && ro:
				aMissing = append(aMissing, iss.detail+": read-only")
			case iss.verdict == hooksMissing:
				aMissing = append(aMissing, iss.detail)
			case ro:
				aOthers = append(aOthers, output.TildePath(iss.path)+": read-only, runs "+iss.detail)
			case !slices.Contains(aOthers, "they run "+iss.detail):
				aOthers = append(aOthers, "they run "+iss.detail)
			}
		}
		if len(aMissing) > 0 {
			missing = append(missing, label+" ("+strings.Join(aMissing, ", ")+")")
		}
		if len(aOthers) > 0 {
			others = append(others, label+" ("+strings.Join(aOthers, ", ")+")")
		}
	}
	envKeys := cleanEnvKeys(cleanEnvRO, env)
	switch {
	case len(missing) > 0:
		detail := "terma's hooks are missing, switched off or out of date for " + strings.Join(missing, ", ")
		if len(others) > 0 {
			detail += "; terma's hooks run another terma for " + strings.Join(others, ", ")
		}
		return Check{Key: KeyAgentHooks, Status: Fail, Detail: detail,
			Fix: agentHooksFix(writable, roCount, printAgents, exe, envKeys, "terma setup")}, true
	case len(others) > 0:
		return Check{Key: KeyAgentHooks, Status: Warn, Detail: "terma's hooks run another terma for " + strings.Join(others, ", "),
			Fix: agentHooksFix(writable, roCount, printAgents, exe, envKeys, "terma setup, to point them at this terma")}, true
	}
	detail := "terma's hooks run for " + strings.Join(ok, ", ")
	if len(onPath) > 0 {
		detail += "; the " + strings.Join(onPath, ", ") + " hooks find terma on PATH, so start those agents where terma is on PATH, or set the hooks up with terma's full path"
	}
	return Check{Key: KeyAgentHooks, Status: Pass, Detail: detail}, true
}

func cleanEnvKeys(cleanEnvRO bool, env map[string]string) []string {
	if !cleanEnvRO || len(env) == 0 {
		return nil
	}
	return slices.Sorted(maps.Keys(env))
}

func agentHooksFix(writable bool, roCount int, printAgents []string, exe string, envKeys []string, defaultFix string) string {
	if roCount == 0 {
		return defaultFix
	}
	printHint := ""
	if len(printAgents) > 0 {
		envNote := ""
		if len(envKeys) > 0 {
			envNote = "; add " + strings.Join(envKeys, ", ") + " to each hook command"
		}
		printHint = " (" + agents.PrintConfigHint(printAgents, exe, "") + " prints them" + envNote + ")"
	}
	switch {
	case writable:
		return "run `terma setup` for writable hook files; update read-only ones in your config manager" + printHint + ", or make them (or their directories) writable first"
	case roCount > 1:
		return "update the read-only hook files in your config manager" + printHint + ", or make them (or their directories) writable and run `terma setup`"
	}
	return "update the read-only hook file in your config manager" + printHint + ", or make it (or its directory) writable and run `terma setup`"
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
	return hookmgr.InspectManagedHookFiles(m.ManagedHookFiles(root))
}

func (env Env) hookEnv() map[string]string {
	return hookmgr.HookEnv(env.ConfigDir, env.StateDir, os.Getenv)
}

type hookIssue struct {
	verdict hooksVerdict
	path    string
	detail  string
	planErr bool
}

func judgeAgentHooks(a agents.UserHooks, exe string, env map[string]string) (hooksVerdict, []hookIssue) {
	return judgeAgentHooksWith(a, exe, env, agents.UserHooksPaths, a.PlanUserHooks)
}

func judgeAgentHooksStatic(a agents.UserHooks, exe string, env map[string]string) (hooksVerdict, []hookIssue) {
	return judgeAgentHooksWith(a, exe, env, agents.StaticUserHooksPaths, func(dir string, command func(string) string, install bool) (hookmgr.Plan, error) {
		return agents.PlanUserHooksStatic(a, dir, command, install)
	})
}

func judgeAgentHooksWith(a agents.UserHooks, exe string, env map[string]string, pathsFn func(agents.UserHooks) ([]string, error), planFn func(string, func(string) string, bool) (hookmgr.Plan, error)) (hooksVerdict, []hookIssue) {
	paths, err := pathsFn(a)
	if err != nil {
		return hooksMissing, []hookIssue{{verdict: hooksMissing, detail: err.Error(), planErr: true}}
	}
	if len(paths) == 0 {
		return hooksMissing, []hookIssue{{verdict: hooksMissing, detail: "no hooks path", planErr: true}}
	}
	verdict := hooksInPlace
	var issues []hookIssue
	for _, path := range paths {
		v, iss := judgeHooksFileWith(a, path, exe, env, planFn)
		switch v {
		case hooksMissing, hooksRunOther:
			issues = append(issues, iss)
		case hooksOnPath:
			if verdict == hooksInPlace {
				verdict = hooksOnPath
			}
		}
	}
	switch {
	case slices.ContainsFunc(issues, func(i hookIssue) bool { return i.verdict == hooksMissing }):
		return hooksMissing, issues
	case len(issues) > 0:
		return hooksRunOther, issues
	}
	return verdict, nil
}

func judgeHooksFileWith(a agents.UserHooks, path, exe string, env map[string]string, planFn func(string, func(string) string, bool) (hookmgr.Plan, error)) (hooksVerdict, hookIssue) {
	dir := filepath.Dir(path)
	data, _ := os.ReadFile(path)
	termas := hookmgr.TermaPaths(data)
	if exe != "" {
		plan, err := planFn(dir, agents.HookCommand(a, exe, env), true)
		if err != nil {
			return hooksMissing, hookIssue{verdict: hooksMissing, path: path, detail: err.Error(), planErr: true}
		}
		if plan.Empty() {
			if slices.ContainsFunc(termas, bare) {
				return hooksOnPath, hookIssue{}
			}
			return hooksInPlace, hookIssue{}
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
			return hooksOnPath, hookIssue{}
		case exe != "" && procinfo.SameBinary(other, exe):
			return hooksInPlace, hookIssue{}
		case procinfo.Runnable(other) && bare(other):
			found, _ := exec.LookPath(other)
			return hooksRunOther, hookIssue{verdict: hooksRunOther, path: path, detail: output.TildePath(found)}
		case procinfo.Runnable(other):
			return hooksRunOther, hookIssue{verdict: hooksRunOther, path: path, detail: output.TildePath(other)}
		}
	}
	return hooksMissing, hookIssue{verdict: hooksMissing, path: path, detail: output.TildePath(path)}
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
