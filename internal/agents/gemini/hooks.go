package gemini

import (
	"path/filepath"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

func (Agent) UserHooksPath() (string, error) { return settingsPath() }

func (Agent) PlanUserHooks(dir string, command func(string) string, install bool) (hookmgr.Plan, error) {
	if !install {
		data, err := hookmgr.ReadFile(filepath.Join(dir, "settings.json"))
		if err != nil || len(hookmgr.TermaPaths(data)) == 0 {
			return hookmgr.Plan{}, nil
		}
	}
	type hookCmd struct {
		Type    string `json:"type"`
		Command string `json:"command"`
	}
	own := make([]hookmgr.EventHook, 0, len(geminiHookEvents))
	for _, e := range geminiHookEvents {
		matcher := ""
		if e.gemini == "AfterTool" {
			matcher = "*"
		}
		entry, err := hookmgr.Group(e.gemini, matcher, hookCmd{Type: "command", Command: command(e.terma)})
		if err != nil {
			return hookmgr.Plan{}, err
		}
		own = append(own, entry)
	}
	return hookmgr.MergeEventHooks(dir, hookmgr.HooksFile{Path: "settings.json"}, own, install)
}

var (
	_ agents.UserHooks = Agent{}
	_ agents.CoachOnly = Agent{}
)
