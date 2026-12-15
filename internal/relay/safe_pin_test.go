package relay

import (
	"maps"
	"slices"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/relay/shape"
)

var pinnedSafeKeys = []string{
	"access_kind", "actual_store", "agent.name", "agent.source", "agent_id", "agent_name", "agent_type",
	"api.path", "app.entrypoint", "app.version", "app_server.api_version", "app_server.client_name",
	"app_server.client_version", "app_server.connection_id", "approval_mode",
	"approval_policy", "attempt", "auth.env_codex_api_key_enabled",
	"auth.env_codex_api_key_present", "auth.env_openai_api_key_present",
	"auth.env_refresh_token_url_override_present", "auth.header_attached",
	"auth.retry_after_unauthorized", "auth_method", "auth_mode", "auth_type", "bash_argv0",
	"bash_command_class", "build_mode", "bundle_shape", "busy_ns", "cache_creation_tokens",
	"cache_read_tokens", "cache_write_token_count", "cached_token_count", "call_id", "cancellation_category",
	"catalog_surface", "client.version", "client_identifier", "client_request_id", "code.file.path", "code.line.number",
	"code.module.name", "codex.op", "codex.request.reasoning_effort", "codex.tool.phase",
	"codex.turn.phase", "codex.turn.reasoning_effort", "command_category", "config.legacy_multi_agent_disabled_sources", "conversation.id",
	"core_tools_enabled", "cost_usd", "cost_usd_micros", "credential_kind", "critical_path_status", "decision",
	"decision_model", "decision_source", "dsh.purpose", "dsh.turn", "duration_ms", "effort",
	"embedding_model", "enabled_via", "encoding", "end_time", "endpoint",
	"enduser.pseudo.id", "env",
	"environment_id", "error.type", "error_category", "error_class", "error_kind", "error_type", "event.kind", "event.name",
	"event.sequence", "event.timestamp", "exception.type", "execution_mode", "extension", "extension_id",
	"extension_ids", "extension_name", "extensions", "fallback_reason", "feature", "file_extension",
	"final_model", "finish_reasons", "first_content_ms", "format", "from_mode", "from_model",
	"function_name", "gen_ai.agent.id", "gen_ai.agent.name", "gen_ai.conversation.compacted", "gen_ai.conversation.id", "gen_ai.main_agent.name", "gen_ai.operation.name",
	"gen_ai.output.type", "gen_ai.prompt.name", "gen_ai.provider.name",
	"gen_ai.request.choice.count", "gen_ai.request.frequency_penalty",
	"gen_ai.request.max_tokens", "gen_ai.request.model", "gen_ai.request.presence_penalty",
	"gen_ai.request.previous_response.id", "gen_ai.request.reasoning.level",
	"gen_ai.request.seed", "gen_ai.response.finish_reason", "gen_ai.response.finish_reasons", "gen_ai.response.id",
	"gen_ai.response.model", "gen_ai.system", "gen_ai.token.modality", "gen_ai.token.type", "gen_ai.tool.call.id",
	"gen_ai.tool.call_id", "gen_ai.tool.name", "gen_ai.tool.type",
	"github.copilot.agent.type", "github.copilot.context.mcp_server_names", "github.copilot.error_code",
	"github.copilot.hook.decision", "github.copilot.hook.invocation_id",
	"github.copilot.hook.tool_names", "github.copilot.hook.type", "github.copilot.initiator",
	"github.copilot.interaction_id", "github.copilot.mcp.server.name",
	"github.copilot.mcp.server.name_hash", "github.copilot.mcp.server.source",
	"github.copilot.mcp.server.state", "github.copilot.model_call.response_id",
	"github.copilot.model_call.span_id", "github.copilot.permission.kind",
	"github.copilot.permission.result", "github.copilot.sandbox.backend",
	"github.copilot.sandbox.control", "github.copilot.sandbox.decision_kind",
	"github.copilot.sandbox.enforcement_point", "github.copilot.sandbox.outcome",
	"github.copilot.sandbox.platform", "github.copilot.service_request_id",
	"github.copilot.session.timing.clientRequestId", "github.copilot.session.timing.creationOrigin",
	"github.copilot.session.timing.interactionId", "github.copilot.session.timing.outcome",
	"github.copilot.session.timing.phase", "github.copilot.session.timing.requestId",
	"github.copilot.session.timing.segment", "github.copilot.session.timing.serviceRequestId",
	"github.copilot.tool.parameters.mcp_server_name", "github.copilot.tool.parameters.mcp_tool_name",
	"github.copilot.turn_count", "github.copilot.turn_id",
	"github.copilot.user.message.interaction_id", "github.copilot.user.message.source",
	"github.copilot.user.message.turn_id", "grok_code.release_line", "grok_code.schema.version", "guardian_context_mode", "handler_type", "hermes.turn_id",
	"hook.command_outcome", "hook.display_order", "hook.event_name", "hook.execution_mode",
	"hook.handler_type", "hook.scope", "hook.source", "hook.timeout_sec", "hook_event",
	"hook_event_name", "hook_matcher", "hook_name", "hook_source", "hook_type", "host.arch",
	"host.name", "http.method", "http.response.status_code", "idle_ns", "input_token_count",
	"input_tokens", "installation.id", "interaction.duration_ms", "interaction.sequence",
	"kind", "language", "level", "llm_request.context", "managed_settings.helper.applied",
	"managed_settings.helper.state", "managed_settings.source_behavior",
	"managed_settings.sources", "managed_settings.trigger", "marketplace.name", "mcp_server", "mcp_server.name",
	"mcp_server_name", "mcp_server_origin", "mcp_servers", "mcp_tool", "mcp_tool.name", "mcp_tools",
	"mcp_tools_count", "message.uuid", "method", "mimetype", "mirador.project.id", "mode",
	"model", "model.provided", "model_reasoning_effort",
	"omp.agent.cost.unavailable_reasons", "omp.agent.coverage.models_used", "omp.agent.coverage.providers_used", "omp.agent.coverage.tools_available", "omp.agent.coverage.tools_invoked", "omp.agent.coverage.tools_unused",
	"omp.gen_ai.agent.id", "omp.gen_ai.agent.name", "omp.gen_ai.agent.tools.available", "omp.gen_ai.agent.tools.invoked", "omp.gen_ai.agent.tools.unused", "omp.gen_ai.gateway.call_id",
	"omp.gen_ai.gateway.endpoint", "omp.gen_ai.gateway.name", "omp.gen_ai.handoff.to_agent.id", "omp.gen_ai.handoff.to_agent.name", "omp.gen_ai.judgment.purpose", "omp.gen_ai.oneshot.kind", "omp.gen_ai.request.available_tools", "omp.gen_ai.request.reasoning.effort", "omp.gen_ai.tool.status", "omp.tool.status",
	"opencode.agent", "opencode.call.id", "opencode.call.kind", "opencode.compaction.reason",
	"opencode.mcp.server", "opencode.mcp.tool",
	"opencode.message.id", "opencode.parent_message.id", "opencode.parent_session.id", "opencode.project.id",
	"opencode.tool.denial", "opencode.tool.status", "opencode.tool.subagent_session.id",
	"opencode.version", "operation", "organization.id",
	"originator", "os", "os.type", "os.version", "os_arch", "os_platform", "os_release",
	"os_version", "outcome", "output_format", "output_token_count", "output_tokens",
	"output_truncated", "parent.source", "permission_mode", "phase", "phases",
	"pi.call.id", "pi.call.kind", "pi.compaction.reason", "pi.entry.id", "pi.mcp.server", "pi.mcp.tool", "pi.mode",
	"pi.parent_session.id", "pi.session.forked_from.id", "pi.thinking_level", "pi.tool.outcome", "pi.turn.id", "pi.version",
	"plugin.name", "plugin.scope",
	"plugin_id_hash", "probe_review", "process.command", "process.executable.name", "process.executable.path",
	"process.exit.code",
	"process.owner", "process.pid", "process.runtime.description", "process.runtime.name",
	"process.runtime.version", "product_sku", "programming_language", "prompt.id",
	"prompt_id", "prompt_length", "provider", "provider_name", "query_source",
	"query_source_safe", "queued_sends", "read_progress", "reasoning_effort",
	"reasoning_summary", "reasoning_token_count", "refresh_strategy", "request_id",
	"response_length", "role", "rollout_item_type", "routing.approval_mode",
	"routing.decision_model", "routing.decision_source", "rpc.method", "rpc.request_id",
	"rpc.system", "rpc.transport", "sandbox", "sandbox_policy", "screen_mode", "secure_error",
	"secure_outcome", "selected_store", "server.address", "server_kind", "server_name",
	"service.instance.id", "service.name", "service.namespace", "service.version", "session.id", "session_source", "slug", "source",
	"span.type", "speed", "stage", "start_time", "start_type", "startup.phase",
	"startup.status", "status", "stop_reason", "storage_phase", "store_mode", "subagent_type",
	"submission.id", "success", "target", "team.id", "telemetry.sdk.language", "telemetry.sdk.name",
	"telemetry.sdk.version", "terma.account.seat.id",
	"terma.agent.id", "terma.agent.is_subagent", "terma.agent.parent.id", "terma.agent.path", "terma.agent.type",
	"terma.compaction.item.id", "terma.compaction.post_tokens", "terma.compaction.pre_tokens", "terma.compaction.threshold", "terma.compaction.trigger",
	"terma.context.breakdown.files_bytes", "terma.context.breakdown.messages_bytes",
	"terma.context.breakdown.summary_bytes", "terma.context.breakdown.system_bytes", "terma.context.breakdown.tools_bytes",
	"terma.context.window_size",
	"terma.evidence.source", "terma.hook.event",
	"terma.model_call.category", "terma.operation.duration_ms", "terma.record.truncated", "terma.relay.attribution",
	"terma.relay.session.id", "terma.session.historical", "terma.session.parent.id",
	"terma.skill.source", "terma.skill.trigger", "terma.step.index", "terma.turn.id", "terma.version", "terminal.type", "thread.id", "thread.name",
	"thread_id", "tmp_mem_enabled", "to_mode", "to_model", "token_type", "tool", "tool_input_size_bytes",
	"tool_name", "tool_name_safe", "tool_namespace", "tool_origin", "tool_result_seq",
	"tool_result_size_bytes", "tool_source", "tool_token_count", "tool_type", "tool_use_id",
	"transport", "transport_type", "trigger", "ttft_ms", "turn.id", "turn_id", "type",
	"unified_exec_process_id", "user.account_id", "user.account_uuid", "user.id",
	"user_prompt_length", "version", "wire_api",
}

var pinnedSafePrefixes = []string{"codex.turn.token_usage.", "codex.usage.", "gen_ai.usage."}

func TestComposedSafeKeysArePinned(t *testing.T) {
	t.Parallel()
	if got := slices.Sorted(maps.Keys(testRules.safeKeys)); !slices.Equal(got, pinnedSafeKeys) {
		added, removed := setDiff(got, pinnedSafeKeys), setDiff(pinnedSafeKeys, got)
		t.Errorf("the composed safe keys changed: added %q, removed %q", added, removed)
	}
	if got := slices.Sorted(slices.Values(testRules.safePrefixes)); !slices.Equal(got, pinnedSafePrefixes) {
		t.Errorf("the composed safe prefixes are %q, pinned %q", got, pinnedSafePrefixes)
	}
	for _, k := range pinnedSafeKeys {
		if !testRules.safeKey(k) {
			t.Errorf("pinned %q does not classify as safe: an agent declares it as content", k)
		}
	}
}

func setDiff(a, b []string) []string {
	return slices.DeleteFunc(slices.Clone(a), func(s string) bool { return slices.Contains(b, s) })
}

type capturer shape.CaptureRules

func (c capturer) CaptureRules() shape.CaptureRules { return shape.CaptureRules(c) }

func TestContentOutranksSafeAcrossAgents(t *testing.T) {
	t.Parallel()
	safe := capturer{SafeKeys: []string{"x.detail"}, SafePrefixes: []string{"y."}}
	content := capturer{ToolContentFields: []string{"x.detail"}, PromptDropFields: []string{"y.prompt"}}
	for _, order := range [][]shape.Capturer{{safe, content}, {content, safe}} {
		ru := compose(nil, order)
		for key, want := range map[string]bool{"x.detail": false, "y.prompt": false, "y.count": true} {
			if got := ru.safeKey(key); got != want {
				t.Errorf("safeKey(%q) = %v, want %v", key, got, want)
			}
		}
	}
}
