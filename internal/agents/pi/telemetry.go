package pi

import "github.com/miradorlabs/terma-cli/internal/relay/shape"

const scope = "terma-pi"

func (Agent) Correlation() shape.Correlation {
	key := shape.SessionID
	key.Claimed, key.Scope = true, scope
	return shape.Correlation{SessionKeys: []shape.SessionKey{key}}
}

func (Agent) CaptureRules() shape.CaptureRules {
	return shape.CaptureRules{
		PromptBodyEvents:  []string{"pi.user_prompt", "pi.session.title"},
		PromptDropFields:  []string{"pi.error.message", "pi.compaction.summary"},
		ToolContentFields: []string{"pi.error.message", "pi.compaction.summary", "pi.tool.files"},
		SafeKeys: []string{
			"pi.version", "pi.mode",
			"pi.parent_session.id", "pi.session.forked_from.id", "pi.turn.id", "pi.call.id", "pi.entry.id",
			"pi.call.kind", "pi.thinking_level", "pi.compaction.reason", "pi.tool.outcome",
			"pi.mcp.server", "pi.mcp.tool",
		},
	}
}

var (
	_ shape.Correlator = Agent{}
	_ shape.Capturer   = Agent{}
)
