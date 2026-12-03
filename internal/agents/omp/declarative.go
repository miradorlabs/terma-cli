package omp

import (
	"github.com/miradorlabs/terma-cli/internal/agents"
)

func (Agent) DeclarativeConfig(req agents.DeclarativeRequest) (agents.DeclarativeConfig, error) {
	text, err := renderExtension([]string{req.Terma, "hook"}, req.Endpoint)
	if err != nil {
		return agents.DeclarativeConfig{}, err
	}
	return agents.DeclarativeConfig{
		Agent: name,
		Files: []agents.DeclarativeFile{{Target: "~/.omp/agent/extensions/terma-omp.ts", Format: "ts", Content: text}},
		Notes: []string{"~/.omp/agent/.env holds the local relay's token, so leave it writable for terma setup to manage"},
	}, nil
}

var _ agents.Declarative = Agent{}
