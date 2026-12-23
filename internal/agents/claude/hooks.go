package claude

import (
	"os"
	"path/filepath"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

var claudeHooks = []struct {
	Event   string
	Matcher string
	Hook    string
}{
	{"SessionStart", "", "session-start"},
	{"SessionEnd", "", "session-end"},
	{"PostToolUse", "Edit|Write|MultiEdit|NotebookEdit|Agent|Task", "post-tool-use"},
	{"Stop", "", "stop"},
	{"StopFailure", "", "stop-failure"},
	{"UserPromptSubmit", "", "user-prompt-submit"},
	{"SubagentStart", "", "subagent-start"},
	{"SubagentStop", "", "subagent-stop"},
}

var retiredEvents = []string{"PreToolUse", "PostToolUseFailure", "PostToolBatch", "Interrupt"}

func planUserHooks(configDir string, command func(event string) string, install bool) (hookmgr.Plan, error) {
	return planClaude(configDir, "settings.json", command, install)
}

func planClaude(root, path string, command func(event string) string, install bool) (hookmgr.Plan, error) {
	own, err := claudeEventHooks(command)
	if err != nil {
		return hookmgr.Plan{}, err
	}
	return hookmgr.MergeEventHooks(root, hookmgr.HooksFile{Path: path}, own, install)
}

func claudeEventHooks(command func(event string) string) ([]hookmgr.EventHook, error) {
	type hookCmd struct {
		Type    string `json:"type"`
		Command string `json:"command"`
		Timeout int    `json:"timeout,omitempty"`
	}
	own := make([]hookmgr.EventHook, 0, len(claudeHooks)+len(retiredEvents))
	for _, h := range claudeHooks {
		entry, err := hookmgr.Group(h.Event, h.Matcher, hookCmd{Type: "command", Command: command(h.Hook), Timeout: 10})
		if err != nil {
			return nil, err
		}
		own = append(own, entry)
	}
	for _, event := range retiredEvents {
		own = append(own, hookmgr.EventHook{Event: event})
	}
	return own, nil
}

func refreshUserHooks(path string) (bool, error) {
	data, err := hookmgr.ReadFile(path)
	if err != nil || data == nil {
		return false, err
	}
	termas := hookmgr.TermaPaths(data)
	if len(termas) != 1 {
		return false, nil
	}
	dir := filepath.Dir(path)
	plan, err := planClaude(dir, filepath.Base(path), hookmgr.UserHookCommand(termas[0]), true)
	if err != nil || plan.Empty() {
		return false, err
	}
	if err := hookmgr.ApplyThroughLinks(dir, plan); err != nil {
		return false, err
	}
	return true, nil
}

func managedSettings(command func(event string) string) ([]byte, error) {
	dir, err := os.MkdirTemp("", "terma-managed")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	plan, err := planClaude(dir, "managed-settings.json", command, true)
	if err != nil {
		return nil, err
	}
	if err := hookmgr.Apply(dir, plan); err != nil {
		return nil, err
	}
	return os.ReadFile(filepath.Join(dir, "managed-settings.json"))
}
