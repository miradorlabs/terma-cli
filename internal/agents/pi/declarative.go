package pi

import (
	"github.com/miradorlabs/terma-cli/internal/agents"
)

func (Agent) DeclarativeConfig(req agents.DeclarativeRequest) (agents.DeclarativeConfig, error) {
	text, err := renderExtension(relayExtension(agents.RelayConfig{Endpoint: req.Endpoint, HookCommand: []string{req.Terma, "hook"}}))
	if err != nil {
		return agents.DeclarativeConfig{}, err
	}
	return agents.DeclarativeConfig{
		Agent: name,
		Files: []agents.DeclarativeFile{{Target: "~/.pi/agent/extensions/terma.ts", Format: "ts", Content: text}},
	}, nil
}

var _ agents.Declarative = Agent{}
