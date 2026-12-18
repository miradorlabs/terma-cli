package grok

import (
	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

func (Agent) DeclarativeConfig(req agents.DeclarativeRequest) (agents.DeclarativeConfig, error) {
	own, err := grokEventHooks(hookmgr.UserHookCommand(req.Terma), false)
	if err != nil {
		return agents.DeclarativeConfig{}, err
	}
	hooks, err := hookmgr.RenderEventHooks(hookmgr.HooksFile{Path: hooksFileName}, own)
	if err != nil {
		return agents.DeclarativeConfig{}, err
	}
	return agents.DeclarativeConfig{
		Agent: name,
		Files: []agents.DeclarativeFile{{Target: "~/.grok/hooks/" + hooksFileName, Format: "json", Content: string(hooks)}},
		Notes: []string{"~/.grok/config.toml holds the local relay's token, so leave it writable for terma setup to manage"},
	}, nil
}

var _ agents.Declarative = Agent{}
