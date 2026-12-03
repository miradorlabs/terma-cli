package codex

import "github.com/miradorlabs/terma-cli/internal/relay/shape"

// Correlation names a Codex thread by conversation.id, thread.id or thread_id; a numeric
// thread id is an OS thread, never a session.
func (Agent) Correlation() shape.Correlation {
	return shape.Correlation{
		// Claimed: SessionStart claims every thread; Desktop's title and description forks
		// fire no hook, write no rollout, and would each list as a one-turn session.
		SessionKeys: []shape.SessionKey{
			{Attr: "conversation.id", Rank: 20, Claimed: true},
			{Attr: "thread.id", Rank: 40, RejectNumeric: true, Claimed: true},
			{Attr: "thread_id", Rank: 50, RejectNumeric: true, Claimed: true},
		},
		StartEvents: []string{"codex.conversation_starts"},
	}
}

// CaptureRules are where Codex's telemetry carries content, blanked with Codex's own
// marker so the backend sees the shape it already parses.
func (Agent) CaptureRules() shape.CaptureRules {
	return shape.CaptureRules{
		PromptFields:      []string{"prompt"},
		PromptDropFields:  []string{"query_script", "scope"},
		ToolContentFields: []string{"arguments", "output"},
		Marker:            "[REDACTED]",
		MarkerKeys:        []string{"conversation.id", "thread.id"},
		// encoding is only ever rollout_item_json_v1 and rollout_item_type a rollout item's variant name.
		SafeKeys: []string{"codex.request.reasoning_effort", "codex.turn.reasoning_effort", "auth.env_codex_api_key_enabled", "auth.env_codex_api_key_present", "auth.env_openai_api_key_present", "auth.env_refresh_token_url_override_present", "auth.header_attached", "auth.retry_after_unauthorized", "app_server.api_version", "app_server.client_name", "app_server.client_version", "app_server.connection_id", "codex.op", "conversation.id", "thread.id", "thread_id", "turn.id", "call_id", "event.kind", "provider_name", "slug", "reasoning_effort", "reasoning_summary", "model_reasoning_effort", "approval_policy", "sandbox_policy", "sandbox", "auth_mode", "originator", "app.version", "session_source", "mcp_server", "mcp_server_origin", "mcp_servers", "server_kind", "server_name", "agent_name", "tmp_mem_enabled", "token_type", "tool_namespace", "command_category", "tool_result_seq", "output_truncated", "input_token_count", "output_token_count", "cached_token_count", "cache_write_token_count", "reasoning_token_count", "tool_token_count", "busy_ns", "idle_ns", "target", "hook_event_name", "turn_id", "os", "os_version", "env", "wire_api", "hook.command_outcome", "hook.display_order", "hook.event_name", "hook.execution_mode", "hook.handler_type", "hook.scope", "hook.source", "hook.timeout_sec", "unified_exec_process_id", "submission.id", "startup.phase", "startup.status", "refresh_strategy", "tool_origin", "build_mode", "handler_type", "model.provided", "bundle_shape", "catalog_surface", "read_progress", "execution_mode", "api.path", "encoding", "rollout_item_type",
			// 0.162: where its credentials are kept (codex.auth_storage.*), a turn's phase on its
			// spans, and the hosting product. Each a fixed vocabulary in codex-rs
			// (otel/src/auth_storage.rs, bounded_product_sku: "codex" or "other").
			"actual_store", "selected_store", "store_mode", "storage_phase", "credential_kind", "secure_outcome", "secure_error", "fallback_reason",
			"codex.turn.phase", "product_sku",
			// 0.166: a tool dispatch span's phase, only ever "dispatch" (core/src/tools/parallel.rs).
			"codex.tool.phase",
			// 0.173: which sources disable legacy multi-agent ("user,project"), a turn profile's
			// critical path status ("disabled"), and a guardian probe's context mode
			// ("thread_owned") and review ("not_reported"). Its scope ("tool_item") is dropped
			// with prompts.
			"config.legacy_multi_agent_disabled_sources", "critical_path_status", "guardian_context_mode", "probe_review"},
		SafePrefixes: []string{"codex.turn.token_usage.", "codex.usage."},
		// A shell snapshot's state is one of protected, prewarm_pending, prewarm_ready or
		// unavailable (codex-rs core/src/tools/runtimes/unified_exec/snapshot_metrics.rs, from
		// 0.160): safe on its two metrics, a name too generic to make safe anywhere else.
		MetricSafeKeys: map[string][]string{
			"codex.shell_snapshot.command": {"state"},
			"codex.shell_snapshot.wait_ms": {"state"},
			// 0.163's sandbox integrity checks (exec-server/src/sandbox_integrity, whose AGENTS.md
			// says never to emit paths, environment values or error text): its backend (seatbelt,
			// bubblewrap or windows_mxc), checker ("contents") and dependency (codex, seatbelt,
			// sandbox_launcher, bundled_bwrap_candidate, system_bwrap_candidate, glob_scanner,
			// or preparation), each a &'static str. Codex's guardian_v2 metrics carry a backend
			// too, of other values: it stays unclassified there.
			"codex.sandbox_integrity.check":          {"backend", "checker", "dependency"},
			"codex.sandbox_integrity.duration_ms":    {"backend"},
			"codex.sandbox_integrity.preparation_ms": {"backend"},
			// 0.163's tool registrations (core/src/tools/router.rs): a ToolExposure (direct,
			// direct_model_only, deferred, deferred_model_only, code_mode_only, hidden) and a
			// ToolMode (direct, code_mode, code_mode_only).
			"codex.tools.registered": {"exposure", "tool_mode"},
			// 0.166's shell snapshot rollout cohort, "v2", "v1" or "disabled", which exec_command
			// tags its tool call points with and nothing else
			// (core/src/tools/handlers/unified_exec/exec_command.rs).
			"codex.tool.call":             {"shell_snapshot_mode"},
			"codex.tool.call.duration_ms": {"shell_snapshot_mode"},
			// 0.173 tags exec_command's own metrics with the same cohort ("v1"), and a reasoning
			// replay with its report ("unavailable").
			"codex.exec_command.calls":             {"shell_snapshot_mode"},
			"codex.exec_command.duration_total_ms": {"shell_snapshot_mode"},
			"codex.responses.reasoning_replay":     {"report"},
		},
		// The backend keys a Codex seat on the workspace and the login; the email is withheld.
		Principal: shape.Principal{Scope: "user.account_id", Email: "user.email"},
	}
}

var (
	_ shape.Correlator = Agent{}
	_ shape.Capturer   = Agent{}
)
