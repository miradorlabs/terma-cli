package grok

import (
	"net/url"
	"os"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/relayexport"
	"github.com/miradorlabs/terma-cli/internal/harness"
)

const (
	envLogsEndpoint    = "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT"
	envLogsExporter    = "OTEL_LOGS_EXPORTER"
	envExternalOTel    = "GROK_EXTERNAL_OTEL"
	envLogsProtocol    = "OTEL_EXPORTER_OTLP_LOGS_PROTOCOL"
	envCompression     = "OTEL_EXPORTER_OTLP_COMPRESSION"
	envMetricsExporter = "OTEL_METRICS_EXPORTER"
	envMetricsEndpoint = "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT"
)

var contentSwitches = []string{"OTEL_LOG_USER_PROMPTS", "OTEL_LOG_ASSISTANT_RESPONSES", "OTEL_LOG_TOOL_DETAILS", "OTEL_LOG_TOOL_CONTENT"}

func grokConflicts(e harness.Exporter, table map[string]any) []harness.Conflict {
	var out []harness.Conflict
	env := func(key, reason string, credential bool) {
		value := os.Getenv(key)
		out = append(out, harness.Conflict{Key: key, Value: relayexport.WithoutRelayToken(value, e.Endpoint),
			Reason: reason, Credential: credential, Scope: harness.ScopeEnvironment})
	}
	relayLogs := ""
	if e.Endpoint != "" {
		relayLogs = relayBase(e) + logsPath
	}
	if v := os.Getenv(envLogsEndpoint); v != "" && v != relayLogs {
		env(envLogsEndpoint, "exported in your shell, where grok reads it ahead of its config.toml — its logs, prompts and tool content included, go there, not to Terma", true)
	}
	if v := os.Getenv(envLogsExporter); v != "" && !namesOTLP(v) {
		env(envLogsExporter, "exported in your shell, where it switches grok's log export off", false)
	}
	if off(os.Getenv(envExternalOTel)) {
		env(envExternalOTel, "exported in your shell, where it switches grok's whole export off", false)
	}
	if v := strings.ToLower(strings.TrimSpace(os.Getenv(envLogsProtocol))); v != "" && v != harness.ProtocolHTTPProtobuf {
		env(envLogsProtocol, "exported in your shell, where grok reads it ahead of its config.toml; the relay takes http/protobuf only, so the export fails", false)
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv(envCompression)), "none") {
		env(envCompression, "exported in your shell, where grok rejects it and switches its export off", false)
	}
	if c, ok := metricsToRelay(e, table); ok {
		out = append(out, c)
	}
	for _, key := range contentSwitches {
		if off(os.Getenv(key)) {
			out = append(out, harness.Conflict{Key: key, Value: os.Getenv(key), Scope: harness.ScopeEnvironment, Advisory: true,
				Reason: "exported in your shell, where it turns that content off; your collection policy decides what leaves, so terma asks for all of it"})
		}
	}
	return out
}

func metricsToRelay(e harness.Exporter, table map[string]any) (harness.Conflict, bool) {
	relay, err := url.Parse(e.Endpoint)
	if e.Endpoint == "" || err != nil || relay.Host == "" {
		return harness.Conflict{}, false
	}
	c := harness.Conflict{Key: envMetricsExporter, Value: os.Getenv(envMetricsExporter), Scope: harness.ScopeEnvironment}
	if c.Value == "" {
		c.Key, c.Scope = telemetryTable+"."+keyMetricsExporter, harness.ScopeUserSettings
		c.Value, _ = table[keyMetricsExporter].(string)
	}
	if !namesOTLP(c.Value) {
		return harness.Conflict{}, false
	}
	configured := func(key string) string { s, _ := table[key].(string); return s }
	for _, endpoint := range []struct{ key, value string }{
		{envMetricsEndpoint, os.Getenv(envMetricsEndpoint)},
		{telemetryTable + "." + keyMetricsEndpoint, configured(keyMetricsEndpoint)},
		{harness.EnvOTLPEndpoint, os.Getenv(harness.EnvOTLPEndpoint)},
		{telemetryTable + "." + keyEndpoint, configured(keyEndpoint)},
	} {
		if endpoint.value == "" {
			continue
		}
		if u, err := url.Parse(endpoint.value); err != nil || u.Host != relay.Host {
			return harness.Conflict{}, false
		}
		where := "exported in your shell"
		if c.Scope == harness.ScopeUserSettings {
			where = "set in grok's config.toml"
		}
		c.Reason = where + ", where it switches grok's metric export on, which " + endpoint.key + " (" +
			relayexport.WithoutRelayToken(endpoint.value, e.Endpoint) + ") sends to the relay; grok's metric points carry your email"
		return c, true
	}
	return harness.Conflict{}, false
}

func namesOTLP(list string) bool {
	for e := range strings.SplitSeq(list, ",") {
		if strings.EqualFold(strings.TrimSpace(e), exporterOTLP) {
			return true
		}
	}
	return false
}

func off(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "0", "false", "off", "no":
		return true
	}
	return false
}
