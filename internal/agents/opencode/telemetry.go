package opencode

import "github.com/miradorlabs/terma-cli/internal/relay/shape"

const scope = "terma-opencode"

func (Agent) Correlation() shape.Correlation {
	key := shape.SessionID
	key.Claimed, key.Scope = true, scope
	return shape.Correlation{SessionKeys: []shape.SessionKey{key}}
}

func (Agent) CaptureRules() shape.CaptureRules {
	return shape.CaptureRules{
		PromptBodyEvents: []string{"opencode.user_prompt", "opencode.session.title", "opencode.session.created"},
		PromptDropFields: []string{"opencode.error.message"},
		ToolContentFields: []string{"opencode.error.message", "opencode.tool.files", "opencode.tool.title",
			"opencode.tool.file_path", "opencode.session.directory"},
		SafeKeys: []string{
			"opencode.version", "opencode.agent",
			"opencode.message.id", "opencode.parent_message.id", "opencode.parent_session.id",
			"opencode.call.id", "opencode.tool.subagent_session.id",
			"opencode.call.kind", "opencode.tool.status", "opencode.tool.denial", "opencode.compaction.reason",
			"opencode.mcp.server", "opencode.mcp.tool",
			"opencode.project.id",
		},
	}
}

var (
	_ shape.Correlator = Agent{}
	_ shape.Capturer   = Agent{}
)
