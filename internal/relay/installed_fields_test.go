package relay

import "testing"

func TestFieldsOfTheInstalledAgentsAreSafeOnlyWhereTheirValuesAreKnown(t *testing.T) {
	t.Parallel()
	metric := func(name, key string) FieldQuery { return FieldQuery{Site: SiteMetric, Event: name, Key: key} }
	record := func(key string) FieldQuery { return FieldQuery{Site: SiteRecord, Key: key} }
	for _, c := range []struct {
		q     FieldQuery
		class FieldClass
	}{
		{record("canonical_model"), FieldSafe},
		{metric("claude_code.cost.usage", "canonical_model"), FieldSafe},
		{record("mcp.refresh.gate_id"), FieldSafe},
		{record("mcp.refresh.operation"), FieldSafe},
		{record("preparation_id"), FieldSafe},
		{metric("codex.auth.selection", "operation"), FieldSafe},
		{metric("codex.auth_storage.v2.duration", "operation"), FieldSafe},
		{metric("codex.statsig.update.count", "failure_category"), FieldSafe},
		{metric("codex.remote_models.lookup.outcome", "purpose"), FieldSafe},
		{metric("codex.skills.catalog.entries", "discovery_version"), FieldSafe},
		{metric("codex.tools.v2.registered", "tool_mode"), FieldSafe},
		{metric("codex.shell_snapshot.v2.wait_ms", "state"), FieldSafe},
		{metric("codex.cli.config_override.launch", "sole_daemon_exclusion"), FieldSafe},

		{record("operation"), FieldUnclassified},
		{record("purpose"), FieldUnclassified},
		{record("state"), FieldUnclassified},
		{record("failure_category"), FieldUnclassified},
		{metric("codex.some_other_metric", "operation"), FieldUnclassified},
		{metric("codex.cli.config_override.launch", "command"), FieldUnclassified},
		{metric("codex.cli.config_override.launch", "keys"), FieldUnclassified},
		{record("contributor"), FieldUnclassified},
		{record("anthropic.provider"), FieldUnclassified},
		{record("cache_outcome"), FieldUnclassified},
		{record("cache_ttl"), FieldUnclassified},
	} {
		if got := Classify(testCapturers, []FieldQuery{c.q}); got[0].Class != c.class {
			t.Errorf("Classify(%+v) = %s, want %s", c.q, got[0].Class, c.class)
		}
	}
}
