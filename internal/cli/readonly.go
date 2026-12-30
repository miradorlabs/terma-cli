package cli

import (
	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

func readOnlySetupHint(path string) string {
	return "left " + output.TildePath(path) + " as it is: it is read-only. Update it in your config manager, or make it writable and rerun `terma setup`."
}

func foreignFileHint(path string) string {
	return "not connected: terma's plugin goes to " + output.TildePath(path) + ", and what is there is not terma's. Move or rename it, then rerun `terma setup`."
}

func (app *App) readOnlyAgentHint(a agents.Agent, path, addr string) string {
	if _, ok := a.(agents.Declarative); !ok {
		return readOnlySetupHint(path)
	}
	if !agents.DeclarativeTarget(a, path) {
		return "left " + output.TildePath(path) + " as it is: it is read-only, and terma keeps the local relay's token there. Make it writable and rerun `terma setup`."
	}
	if addr == "" && app.stateDir != "" {
		addr = daemon.Addr(claim.Dir(app.stateDir))
	}
	exe, _ := app.hookExecutable()
	return "left " + output.TildePath(path) + " as it is: it is read-only. Put terma's settings in your config manager: " +
		printConfigHint(a.Name(), exe, addr) + " prints them."
}

func readOnlyRemoveHint(path string, teardown bool) string {
	rerun := "rerun `terma setup`"
	if teardown {
		rerun = "rerun `terma teardown`"
	}
	return "left " + output.TildePath(path) + " as it is: it is read-only. Remove terma's settings from it in your config manager, or make it writable and " + rerun + "."
}

func nonEmpty(paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func tildePaths(paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		out = append(out, output.TildePath(p))
	}
	return out
}
