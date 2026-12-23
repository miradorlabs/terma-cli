package copilot

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

const hooksFile = "terma.json"

const hooksVersion = "1"

var copilotHooks = []struct {
	Event string
	Hook  string
}{
	{"SessionStart", "copilot-session-start"},
	{"UserPromptSubmit", "copilot-prompt"},
	{"PostToolUse", "copilot-post-tool-use"},
	{"Stop", "copilot-stop"},
	{"SessionEnd", "copilot-session-end"},
}

var retiredEvents = []string{"PostToolUseFailure"}

func copilotHome() (string, error) {
	if d := os.Getenv("COPILOT_HOME"); d != "" {
		return d, nil
	}
	home, err := os.UserHomeDir()
	return filepath.Join(home, ".copilot"), err
}

func (Agent) UserHooksPath() (string, error) {
	home, err := copilotHome()
	return filepath.Join(home, "hooks", hooksFile), err
}

func (Agent) PlanUserHooks(dir string, command func(string) string, install bool) (hookmgr.Plan, error) {
	return planUserHooks(dir, command, install)
}

func planUserHooks(dir string, command func(event string) string, install bool) (hookmgr.Plan, error) {
	own, err := ownEntriesFor(command, runtime.GOOS == "windows")
	if err != nil {
		return hookmgr.Plan{}, err
	}
	plan, err := hookmgr.MergeEventHooks(dir, hookmgr.HooksFile{Path: hooksFile, Defaults: hooksDefaults()}, own, install)
	if err != nil || install {
		return plan, err
	}
	for i, c := range plan.Changes {
		var rest map[string]json.RawMessage
		if json.Unmarshal(c.After, &rest) == nil && len(rest) == 1 && string(rest["version"]) == hooksVersion {
			plan.Changes[i].After = nil
		}
	}
	return plan, nil
}

func ownEntriesFor(command func(event string) string, windows bool) ([]hookmgr.EventHook, error) {
	type hookEntry struct {
		Type       string `json:"type"`
		Command    string `json:"command"`
		PowerShell string `json:"powershell,omitempty"`
		TimeoutSec int    `json:"timeoutSec"`
	}
	own := make([]hookmgr.EventHook, 0, len(copilotHooks)+len(retiredEvents))
	for _, h := range copilotHooks {
		value := hookEntry{Type: "command", Command: command(h.Hook), TimeoutSec: 10}
		if windows {
			value.PowerShell, _ = hookmgr.WindowsHookCommand(hookmgr.SystemCmd(), value.Command)
		}
		entry, err := hookmgr.MarshalJSON(value, "", "")
		if err != nil {
			return nil, err
		}
		own = append(own, hookmgr.EventHook{Event: h.Event, Entry: entry})
	}
	for _, event := range retiredEvents {
		own = append(own, hookmgr.EventHook{Event: event})
	}
	return own, nil
}

func hooksDefaults() map[string]json.RawMessage {
	return map[string]json.RawMessage{"version": json.RawMessage(hooksVersion)}
}

var _ agents.UserHooks = Agent{}
