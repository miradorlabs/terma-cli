package muse

import (
	"slices"
	"strconv"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

func contentConsented(c hookrun.Consent) bool {
	return c.Global || slices.Contains(c.Agents, museTool)
}

func liveRule(env hookrun.Env, r *hookrun.Repo) contentRule {
	prompts, tools := env.PolicyFor(r).Content()
	if !contentConsented(env.Consent(r)) {
		prompts, tools = false, false
	}
	routes := func(gitDir, origin string) bool { return env.RoutesWith(r, gitDir, origin) }
	return contentRule{prompts: prompts, tools: tools, admit: cachedAdmit(func(cwd, target string, isDir bool) bool {
		return hookrun.AdmitTarget(cwd, target, isDir, routes)
	})}
}

func cachedAdmit(admit func(cwd, target string, isDir bool) bool) func(cwd, target string, isDir bool) bool {
	if admit == nil {
		return nil
	}
	seen := map[string]bool{}
	return func(cwd, target string, isDir bool) bool {
		key := cwd + "\x00" + target + "\x00" + strconv.FormatBool(isDir)
		if ok, hit := seen[key]; hit {
			return ok
		}
		ok := admit(cwd, target, isDir)
		seen[key] = ok
		return ok
	}
}
