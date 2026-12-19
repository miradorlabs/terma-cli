package cursor

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

type Agent struct{}

func (Agent) Name() string        { return "cursor" }
func (Agent) DisplayName() string { return "Cursor" }

func (a Agent) Present() bool { return a.Installed(context.Background()) }

func (Agent) Installed(context.Context) bool {
	for _, name := range []string{"cursor-agent", "cursor"} {
		if _, err := exec.LookPath(name); err == nil {
			return true
		}
	}
	return false
}

func (Agent) Events() map[string]agents.Handler {
	return map[string]agents.Handler{
		"cursor-session-start":         sessionStart,
		"cursor-session-end":           sessionEnd,
		"cursor-file-edit":             fileEdit,
		"cursor-post-tool-use":         postToolUse,
		"cursor-post-tool-use-failure": postToolUseFailure,
		"cursor-before-submit-prompt":  beforeSubmitPrompt,
		"cursor-after-agent-response":  afterAgentResponse,
		"cursor-stop":                  stop,
		"cursor-pre-compact":           preCompact,
		"cursor-subagent-stop":         subagentStop,
	}
}

func (Agent) CoachOnly() {}

func (Agent) FlushAfter() []string {
	return []string{"cursor-session-end", "cursor-after-agent-response", "cursor-stop"}
}

func (Agent) UserHooksPath() (string, error) {
	home, err := os.UserHomeDir()
	return filepath.Join(home, ".cursor", "hooks.json"), err
}
func (Agent) PlanUserHooks(dir string, command func(string) string, install bool) (hookmgr.Plan, error) {
	return planUserHooks(dir, command, install)
}

func (Agent) PayloadSession(payload []byte) (hookrun.PayloadSession, bool) {
	var in struct {
		ConversationID string `json:"conversation_id"`
		Cwd            string `json:"cwd"`
	}
	if json.Unmarshal(payload, &in) != nil || in.ConversationID == "" {
		return hookrun.PayloadSession{}, false
	}
	return hookrun.PayloadSession{ID: in.ConversationID, Cwd: in.Cwd}, true
}

func (Agent) Coverage() (attribution, telemetry agents.CapabilitySupport) {
	return agents.CapabilitySupport{Level: agents.SupportFull},
		agents.CapabilitySupport{Level: agents.SupportPartial, Note: "ordered hook observations, every tool call and optional token snapshots; plan, quota and billed cost unavailable; backend mapping of tool calls pending"}
}

var (
	_ agents.Covered       = Agent{}
	_ agents.StateKeeper   = Agent{}
	_ agents.PayloadReader = Agent{}
	_ agents.Agent         = Agent{}
	_ agents.Present       = Agent{}
	_ agents.UserHooks     = Agent{}
)

func (Agent) StateDirs() []string { return []string{cursorObservationDir} }
