package gemini

import (
	"context"
	"os/exec"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/relayexport"
)

type Agent struct{ relayexport.Own }

func (Agent) Name() string        { return "gemini" }
func (Agent) DisplayName() string { return "Gemini CLI" }
func (a Agent) Present() bool     { return a.Installed(context.Background()) }
func (Agent) Installed(context.Context) bool {
	_, err := exec.LookPath("gemini")
	return err == nil
}

func (Agent) Events() map[string]agents.Handler {
	return map[string]agents.Handler{
		"gemini-session-start": sessionStart,
		"gemini-prompt":        prompt,
		"gemini-after-tool":    afterTool,
		"gemini-after-agent":   afterAgent,
		"gemini-session-end":   sessionEnd,
	}
}

func (Agent) CoachOnly() {}

func (Agent) FlushAfter() []string { return []string{"gemini-session-end"} }

func (Agent) Coverage() (attribution, telemetry agents.CapabilitySupport) {
	return agents.CapabilitySupport{Level: agents.SupportFull},
		agents.CapabilitySupport{Level: agents.SupportPartial, Note: "native OTLP through the local relay only; no cost"}
}

var (
	_ agents.Covered = Agent{}
	_ agents.Agent   = Agent{}
	_ agents.Present = Agent{}
)
