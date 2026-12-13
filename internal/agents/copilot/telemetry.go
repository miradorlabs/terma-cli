package copilot

import (
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func (Agent) Correlation() shape.Correlation {
	return shape.Correlation{SessionKeys: []shape.SessionKey{shape.GenAIConversationID}}
}

func (Agent) CaptureRules() shape.CaptureRules {
	return shape.CaptureRules{
		ToolContentFields: []string{"github.copilot.tool.parameters.command", "github.copilot.tool.parameters.file_path",
			"github.copilot.git.repository", "github.copilot.github.org", "github.copilot.git.branch", "github.copilot.git.commit_sha",
			"github.copilot.context.skills", "github.copilot.context.custom_agent_names",
			"exception.message", "github.copilot.shutdown_type"},
		PromptDropFields: []string{"exception.message", "github.copilot.shutdown_type"},
		SafeKeys: []string{
			"github.copilot.interaction_id", "github.copilot.turn_id", "github.copilot.turn_count", "github.copilot.initiator",
			"github.copilot.service_request_id", "github.copilot.agent.type", "gen_ai.request.previous_response.id",
			"github.copilot.model_call.response_id", "github.copilot.model_call.span_id",
			semconv.GenAIToolTypeKey, "gen_ai.token.modality", "process.exit.code", "enduser.pseudo.id", "service.instance.id",
			"github.copilot.hook.type", "github.copilot.hook.invocation_id", "github.copilot.hook.decision", "github.copilot.hook.tool_names",
			"github.copilot.user.message.source", "github.copilot.user.message.interaction_id", "github.copilot.user.message.turn_id",
			"github.copilot.context.mcp_server_names", "github.copilot.mcp.server.name", "github.copilot.mcp.server.name_hash",
			"github.copilot.mcp.server.state", "github.copilot.mcp.server.source",
			"github.copilot.sandbox.backend", "github.copilot.sandbox.control", "github.copilot.sandbox.decision_kind",
			"github.copilot.sandbox.enforcement_point", "github.copilot.sandbox.outcome", "github.copilot.sandbox.platform",
			semconv.ErrorTypeKey, "exception.type", "github.copilot.error_code",
			"github.copilot.permission.kind", "github.copilot.permission.result",
			"github.copilot.tool.parameters.mcp_server_name", "github.copilot.tool.parameters.mcp_tool_name",
			"service.namespace",
			semconv.GenAIRequestReasoningLevelKey,
			"github.copilot.session.timing.phase", "github.copilot.session.timing.segment",
			"github.copilot.session.timing.outcome", "github.copilot.session.timing.creationOrigin",
			"github.copilot.session.timing.interactionId", "github.copilot.session.timing.requestId",
			"github.copilot.session.timing.clientRequestId", "github.copilot.session.timing.serviceRequestId",
		},
	}
}

var (
	_ shape.Correlator = Agent{}
	_ shape.Capturer   = Agent{}
)
