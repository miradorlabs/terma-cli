package codex

import (
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func (Agent) Correlation() shape.Correlation {
	return shape.Correlation{
		SessionKeys: []shape.SessionKey{
			{Attr: "conversation.id", Rank: 20, Claimed: true},
			{Attr: "thread.id", Rank: 40, RejectNumeric: true, Claimed: true},
			{Attr: "thread_id", Rank: 50, RejectNumeric: true, Claimed: true},
		},
		StartEvents: []string{"codex.conversation_starts"},
	}
}

func (Agent) CaptureRules() shape.CaptureRules {
	return shape.CaptureRules{
		PromptFields:      []string{"prompt"},
		PromptDropFields:  []string{"query_script", "scope"},
		ToolContentFields: []string{"arguments", "output"},
		Marker:            "[REDACTED]",
		MarkerKeys:        []string{"conversation.id", "thread.id"},
		SafeKeys: []string{"codex.request.reasoning_effort", "codex.turn.reasoning_effort", "auth.env_codex_api_key_enabled", "auth.env_codex_api_key_present", "auth.env_openai_api_key_present", "auth.env_refresh_token_url_override_present", "auth.header_attached", "auth.retry_after_unauthorized", "app_server.api_version", "app_server.client_name", "app_server.client_version", "app_server.connection_id", "codex.op", "conversation.id", "thread.id", "thread_id", "turn.id", "call_id", "event.kind", "provider_name", "slug", "reasoning_effort", "reasoning_summary", "model_reasoning_effort", "approval_policy", "sandbox_policy", "sandbox", "auth_mode", "originator", "app.version", "session_source", "mcp_server", "mcp_server_origin", "mcp_servers", "server_kind", "server_name", "agent_name", "tmp_mem_enabled", "token_type", "tool_namespace", "command_category", "tool_result_seq", "output_truncated", "input_token_count", "output_token_count", "cached_token_count", "cache_write_token_count", "reasoning_token_count", "tool_token_count", "busy_ns", "idle_ns", "target", "hook_event_name", "turn_id", "os", "os_version", "env", "wire_api", "hook.command_outcome", "hook.display_order", "hook.event_name", "hook.execution_mode", "hook.handler_type", "hook.scope", "hook.source", "hook.timeout_sec", "unified_exec_process_id", "submission.id", "startup.phase", "startup.status", "refresh_strategy", "tool_origin", "build_mode", "handler_type", "model.provided", "bundle_shape", "catalog_surface", "read_progress", "execution_mode", "api.path", "encoding", "rollout_item_type",
			"actual_store", "selected_store", "store_mode", "storage_phase", "credential_kind", "secure_outcome", "secure_error", "fallback_reason",
			"codex.turn.phase", "product_sku",
			"codex.tool.phase",
			"config.legacy_multi_agent_disabled_sources", "critical_path_status", "guardian_context_mode", "probe_review"},
		SafePrefixes: []string{"codex.turn.token_usage.", "codex.usage."},
		MetricSafeKeys: map[string][]string{
			"codex.shell_snapshot.command":           {"state"},
			"codex.shell_snapshot.wait_ms":           {"state"},
			"codex.sandbox_integrity.check":          {"backend", "checker", "dependency"},
			"codex.sandbox_integrity.duration_ms":    {"backend"},
			"codex.sandbox_integrity.preparation_ms": {"backend"},
			"codex.tools.registered":                 {"exposure", "tool_mode"},
			"codex.tool.call":                        {"shell_snapshot_mode"},
			"codex.tool.call.duration_ms":            {"shell_snapshot_mode"},
			"codex.exec_command.calls":               {"shell_snapshot_mode"},
			"codex.exec_command.duration_total_ms":   {"shell_snapshot_mode"},
			"codex.responses.reasoning_replay":       {"report"},
		},
		Principal: shape.Principal{Scope: "user.account_id", Email: semconv.UserEmailKey},
	}
}

var (
	_ shape.Correlator = Agent{}
	_ shape.Capturer   = Agent{}
)
