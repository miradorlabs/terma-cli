package opencode

import (
	"context"
	"os/exec"
	"slices"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

const (
	name        = "opencode"
	displayName = "OpenCode"
)

const (
	eventPrompt     = "opencode-prompt"
	eventIdle       = "opencode-idle"
	eventSessionEnd = "opencode-session-end"
)

type Agent struct {
	ConfigDir string
}

func (Agent) Name() string { return name }

func (Agent) DisplayName() string { return displayName }

func (Agent) Present() bool {
	_, err := exec.LookPath("opencode")
	return err == nil
}

func (Agent) Installed(ctx context.Context) bool {
	if _, old := tooOld(ctx); old {
		return false
	}
	return exporter{}.Detect(ctx).Found
}

func (Agent) DetectedVersion(ctx context.Context) string { return exporter{}.Detect(ctx).Version }

func (a Agent) Surfaces() []agents.Surface {
	return []agents.Surface{{Name: name, DisplayName: displayName + " (beta)", Installed: a.Installed}}
}

func (Agent) Events() map[string]agents.Handler {
	ext := hookrun.Extension{Tool: name}
	events := ext.Events(name)
	events[eventPrompt] = ext.VerifyPrompt
	events[eventIdle] = hookrun.TurnStart
	events[eventNotify] = notify
	events[eventCoachTool] = coachTool
	events[eventCoachStop] = coachStop
	events[eventCoachInterrupt] = coachInterrupt
	events[eventCoachCompact] = coachCompact
	return events
}

func (Agent) FlushAfter() []string { return []string{eventIdle, eventSessionEnd} }

func (a Agent) Harness() harness.Harness { return exporter{dir: a.ConfigDir} }

func (Agent) RefreshMachine() (string, bool, error) { return exporter{}.RefreshPlugin() }

func (Agent) Coverage() (attribution, telemetry agents.CapabilitySupport) {
	return agents.CapabilitySupport{Level: agents.SupportFull, Note: "files its write, edit and patch tools change; a file a shell command writes is not recorded"},
		agents.CapabilitySupport{Level: agents.SupportFull, Note: "model calls with tokens and OpenCode's own cost, replies, tool calls, MCP calls, subagents, prompts and titles ride terma's plugin to the local relay; its hooks claim sessions and report edits. On OpenCode 1 the call that writes a session's title has no tokens or cost"}
}

func (Agent) ContentConsented(c hookrun.Consent) bool {
	return c.Global || slices.Contains(c.Agents, name)
}

var (
	_ agents.Agent                 = Agent{}
	_ agents.Present               = Agent{}
	_ agents.ContentConsent        = Agent{}
	_ agents.HistorySource         = Agent{}
	_ agents.HistorySessionStatter = Agent{}
	_ agents.Covered               = Agent{}
	_ agents.MachineRefresher      = Agent{}
	_ agents.Exporting             = Agent{}
	_ agents.Surfaced              = Agent{}
	_ agents.VersionReporter       = Agent{}
)
