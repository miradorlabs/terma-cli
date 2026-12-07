package antigravity

import (
	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

func (a Agent) DeclarativeConfig(req agents.DeclarativeRequest) (agents.DeclarativeConfig, error) {
	hooks, err := renderAntigravityHooks(hookmgr.UserHookCommand(req.Terma))
	if err != nil {
		return agents.DeclarativeConfig{}, err
	}
	statusLine := map[string]any{"statusLine": map[string]any{
		"command": antigravityStatusLineCommand(""), "stack_with_default": true, "type": "command",
	}}
	settings, err := hookmgr.MarshalJSON(statusLine, "", "  ")
	if err != nil {
		return agents.DeclarativeConfig{}, err
	}
	return agents.DeclarativeConfig{
		Agent: a.Name(),
		Files: []agents.DeclarativeFile{
			{Target: "~/.gemini/config/hooks.json", Format: "json", Merge: true, Content: string(hooks),
				Note: `remove "enabled": false from the terma hook object if present`},
			{Target: "~/.gemini/antigravity-cli/settings.json", Format: "json", Merge: true, Content: string(settings) + "\n",
				Note: "optional: captures plan usage windows in interactive agy sessions"},
		},
		Notes: []string{"terma setup still writes the hooks into each Antigravity client home it finds, where that file is writable"},
	}, nil
}

var _ agents.Declarative = Agent{}
