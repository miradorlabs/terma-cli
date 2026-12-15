package omp

import (
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const traceScope = "@oh-my-pi/pi-agent-core"

func (Agent) Correlation() shape.Correlation {
	key := shape.GenAIConversationID
	key.Claimed, key.Scope = true, traceScope
	return shape.Correlation{SessionKeys: []shape.SessionKey{key}}
}

func (Agent) CaptureRules() shape.CaptureRules {
	return shape.CaptureRules{
		PromptDropFields:  []string{"omp.gen_ai.request.messages", "omp.gen_ai.response.text"},
		ToolContentFields: []string{"omp.gen_ai.request.messages", "omp.gen_ai.response.tool_calls"},
		PromptBodyEvents:  []string{"omp.user_prompt"},
		SafeKeys: []string{
			"omp.gen_ai.tool.status", "omp.tool.status", semconv.GenAIToolTypeKey, semconv.ErrorTypeKey, "gen_ai.response.finish_reason", "omp.gen_ai.request.reasoning.effort",
			"omp.gen_ai.oneshot.kind", "omp.gen_ai.judgment.purpose",
			"omp.gen_ai.gateway.name", "omp.gen_ai.gateway.endpoint", "omp.gen_ai.gateway.call_id",
			"gen_ai.agent.id", "omp.gen_ai.agent.id", "omp.gen_ai.agent.name",
			"omp.gen_ai.handoff.to_agent.id", "omp.gen_ai.handoff.to_agent.name",
			"omp.gen_ai.request.available_tools", "omp.gen_ai.agent.tools.available",
			"omp.gen_ai.agent.tools.invoked", "omp.gen_ai.agent.tools.unused",
			"omp.agent.coverage.tools_available", "omp.agent.coverage.tools_invoked", "omp.agent.coverage.tools_unused",
			"omp.agent.coverage.models_used", "omp.agent.coverage.providers_used", "omp.agent.cost.unavailable_reasons",
		},
	}
}

var (
	_ shape.Correlator = Agent{}
	_ shape.Capturer   = Agent{}
)
