package hermes

import (
	"context"
	"os/exec"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/relayexport"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

type Agent struct{ relayexport.Own }

func (Agent) Name() string        { return "hermes" }
func (Agent) DisplayName() string { return "Hermes" }
func (a Agent) Present() bool     { return a.Installed(context.Background()) }
func (Agent) Installed(context.Context) bool {
	_, err := exec.LookPath("hermes")
	return err == nil
}

func (Agent) Events() map[string]agents.Handler {
	return hookrun.Extension{Tool: "hermes"}.Events("hermes")
}

func (Agent) FlushAfter() []string { return []string{"hermes-session-end"} }

func (Agent) Coverage() (attribution, telemetry agents.CapabilitySupport) {
	return agents.CapabilitySupport{Level: agents.SupportFull},
		agents.CapabilitySupport{Level: agents.SupportPartial, Note: "Hermes has no usable OTLP export; terma's plugin exports tokens, cost and tool calls through the local relay only; auxiliary calls (titles, compression) fire no hook"}
}

func (Agent) RefreshMachine() (string, bool, error) { return refreshPlugin() }

var (
	_ agents.Covered          = Agent{}
	_ agents.Agent            = Agent{}
	_ agents.Present          = Agent{}
	_ agents.MachineRefresher = Agent{}
)
