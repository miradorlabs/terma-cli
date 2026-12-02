package codex

import (
	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

func (Agent) DeclarativeConfig(req agents.DeclarativeRequest) (agents.DeclarativeConfig, error) {
	own, err := ownGroupsFor(hookmgr.UserHookCommand(req.Terma), false)
	if err != nil {
		return agents.DeclarativeConfig{}, err
	}
	hooks, err := hookmgr.RenderEventHooks(hookmgr.HooksFile{Path: "hooks.json"}, own)
	if err != nil {
		return agents.DeclarativeConfig{}, err
	}
	return agents.DeclarativeConfig{
		Agent: name,
		Files: []agents.DeclarativeFile{{Target: "~/.codex/hooks.json", Format: "json", Merge: true, Content: string(hooks)}},
		Notes: []string{
			"~/.codex/config.toml holds the local relay's token (Codex reads otel.headers_helper only from managed requirements), so leave it writable for terma setup to manage",
			"Codex runs these hooks once you approve them in /hooks, or deploy them machine-wide with terma setup --managed-config",
		},
	}, nil
}

var _ agents.Declarative = Agent{}
