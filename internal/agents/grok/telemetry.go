package grok

import "github.com/miradorlabs/terma-cli/internal/relay/shape"

const logScope = "ai.xai.grok_code"

func (Agent) Correlation() shape.Correlation {
	key := shape.SessionID
	key.Claimed, key.Scope = true, logScope
	return shape.Correlation{SessionKeys: []shape.SessionKey{key}}
}

func (Agent) CaptureRules() shape.CaptureRules {
	return shape.CaptureRules{
		ToolContentFields:  []string{"tool_output", "error_message"},
		HomeRelativeScopes: []string{logScope},
		SafeKeys: []string{
			"from_model", "to_model",
			"access_kind", "error_category", "cancellation_category", "screen_mode",
			"client_identifier", "transport_type", "auth_method",
			"file_extension",
			"mcp_tool.name", "mcp_server.name",
			"team.id",
			"client.version", "service.instance.id", "app.entrypoint", "grok_code.schema.version", "grok_code.release_line",
		},
	}
}

var (
	_ shape.Correlator = Agent{}
	_ shape.Capturer   = Agent{}
)
