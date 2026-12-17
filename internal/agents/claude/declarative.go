package claude

import (
	"encoding/json"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

func (Agent) DeclarativeConfig(req agents.DeclarativeRequest) (agents.DeclarativeConfig, error) {
	hooks, err := renderClaudeHooks(hookmgr.UserHookCommand(req.Terma))
	if err != nil {
		return agents.DeclarativeConfig{}, err
	}
	doc := map[string]any{}
	if err := json.Unmarshal(hooks, &doc); err != nil {
		return agents.DeclarativeConfig{}, err
	}
	env := exporter{helperCommand: relayAuthHeaderCommand(req.Terma)}.render(harness.Exporter{Endpoint: req.Endpoint, Signals: harness.AllSignals})
	doc[envKey] = env
	doc[claudeOtelHeadersHelper] = relayAuthHeaderCommand(req.Terma)
	doc[claudeStatusLineKey] = map[string]string{"type": "command", "command": statusLineCommand("")}
	out, err := hookmgr.MarshalJSON(doc, "", "  ")
	if err != nil {
		return agents.DeclarativeConfig{}, err
	}
	return agents.DeclarativeConfig{
		Agent: name,
		Files: []agents.DeclarativeFile{{
			Target: "~/.claude/settings.json", Format: "json", Merge: true, Content: string(out) + "\n",
			Note: "merge these keys into your settings; statusLine replaces any status line of your own, so leave it out to keep yours (terma then shows no plan usage windows)",
		}},
		Notes: []string{"otelHeadersHelper and the hooks run through a POSIX shell, so this configuration is for macOS and Linux"},
	}, nil
}

func renderClaudeHooks(command func(event string) string) ([]byte, error) {
	own, err := claudeEventHooks(command, true)
	if err != nil {
		return nil, err
	}
	return hookmgr.RenderEventHooks(hookmgr.HooksFile{Path: "settings.json"}, own)
}

var _ agents.Declarative = Agent{}
