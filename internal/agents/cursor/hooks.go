package cursor

import (
	"encoding/json"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

const cursorHooksVersion = "1"

var cursorHooks = []struct {
	Event string
	Hook  string
}{
	{"sessionStart", "cursor-session-start"},
	{"sessionEnd", "cursor-session-end"},
	{"afterFileEdit", "cursor-file-edit"},
	{"postToolUse", "cursor-post-tool-use"},
	{"postToolUseFailure", "cursor-post-tool-use-failure"},
	{"beforeSubmitPrompt", "cursor-before-submit-prompt"},
	{"afterAgentResponse", "cursor-after-agent-response"},
	{"stop", "cursor-stop"},
	{"preCompact", "cursor-pre-compact"},
	{"subagentStop", "cursor-subagent-stop"},
}

func planUserHooks(dir string, command func(event string) string, install bool) (hookmgr.Plan, error) {
	type hookEntry struct {
		Command   string          `json:"command"`
		Timeout   int             `json:"timeout,omitempty"`
		LoopLimit json.RawMessage `json:"loop_limit,omitempty"`
	}
	own := make([]hookmgr.EventHook, 0, len(cursorHooks))
	for _, h := range cursorHooks {
		value := hookEntry{Command: command(h.Hook), Timeout: 10}
		if h.Event == "stop" || h.Event == "subagentStop" {
			value.LoopLimit = json.RawMessage("null")
		}
		entry, err := hookmgr.MarshalJSON(value, "", "")
		if err != nil {
			return hookmgr.Plan{}, err
		}
		own = append(own, hookmgr.EventHook{Event: h.Event, Entry: entry})
	}
	return hookmgr.MergeEventHooks(dir, hookmgr.HooksFile{
		Path:     "hooks.json",
		Defaults: map[string]json.RawMessage{"version": json.RawMessage(cursorHooksVersion)},
	}, own, install)
}
