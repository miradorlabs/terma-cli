package codex

import "github.com/miradorlabs/terma-cli/internal/relay/shape"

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
			"config.legacy_multi_agent_disabled_sources", "critical_path_status", "guardian_context_mode", "probe_review",
			"mcp.refresh.gate_id", "mcp.refresh.operation", "preparation_id"},
		SafePrefixes: []string{"codex.turn.token_usage.", "codex.usage."},
		MetricSafeKeys: map[string][]string{
			"codex.shell_snapshot.command":                          {"state"},
			"codex.shell_snapshot.wait_ms":                          {"state"},
			"codex.sandbox_integrity.check":                         {"backend", "checker", "dependency"},
			"codex.sandbox_integrity.duration_ms":                   {"backend"},
			"codex.sandbox_integrity.preparation_ms":                {"backend"},
			"codex.tools.registered":                                {"exposure", "tool_mode"},
			"codex.tool.call":                                       {"shell_snapshot_mode"},
			"codex.tool.call.duration_ms":                           {"shell_snapshot_mode"},
			"codex.exec_command.calls":                              {"shell_snapshot_mode"},
			"codex.exec_command.duration_total_ms":                  {"shell_snapshot_mode"},
			"codex.responses.reasoning_replay":                      {"report"},
			"codex.shell_snapshot.v2.wait_ms":                       {"state"},
			"codex.tools.v2.registered":                             {"exposure", "tool_mode"},
			"codex.tool.call.v2.duration_ms":                        {"shell_snapshot_mode"},
			"codex.exec_command.initial_output_collection_calls":    {"shell_snapshot_mode"},
			"codex.exec_command.initial_output_collection_total_ms": {"shell_snapshot_mode"},
			"codex.skills.catalog.entries":                          {"discovery_version"},
			"codex.skills.catalog.v2.entries":                       {"discovery_version"},
			"codex.remote_models.lookup.outcome":                    {"purpose"},
			"codex.cli.config_override.key":                         {"sole_daemon_exclusion"},
			"codex.cli.config_override.launch":                      {"sole_daemon_exclusion"},
			"codex.auth.selection":                                  {"operation"},
			"codex.auth.selection.duration":                         {"operation"},
			"codex.auth.selection.v2.duration":                      {"operation"},
			"codex.auth_storage.operation":                          {"operation"},
			"codex.auth_storage.duration":                           {"operation"},
			"codex.auth_storage.v2.duration":                        {"operation"},
			"codex.statsig.snapshot.configs":                        {"failure_category", "operation"},
			"codex.statsig.snapshot.gates":                          {"failure_category", "operation"},
			"codex.statsig.snapshot.v2.configs":                     {"failure_category", "operation"},
			"codex.statsig.snapshot.v2.gates":                       {"failure_category", "operation"},
			"codex.statsig.update.count":                            {"failure_category", "operation"},
			"codex.statsig.update.duration":                         {"failure_category", "operation"},
			"codex.statsig.update.v2.duration":                      {"failure_category", "operation"},
		},
		Principal: shape.Principal{Scope: "user.account_id", Email: "user.email"},
	}
}

var (
	_ shape.Correlator = Agent{}
	_ shape.Capturer   = Agent{}
)
