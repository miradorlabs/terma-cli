package claude

import (
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/harness"
)

func (c exporter) render(e harness.Exporter) map[string]string {
	env := renderClaude(e)
	if c.helperCommand != "" {
		delete(env, harness.EnvOTLPHeaders)
	}
	if c.root == "" {
		return env
	}
	for key, value := range env {
		if !slices.Contains(claudeLocalKeys, key) || value != exporterNone && value != boolValue(false) {
			delete(env, key)
		}
	}
	return env
}

func renderClaude(e harness.Exporter) map[string]string {
	traces := e.HasSignal(harness.SignalTraces)

	env := map[string]string{
		claudeEnableTelemetry: "1",

		otelTracesExporter:  exporterFor(traces),
		otelLogsExporter:    exporterFor(e.HasSignal(harness.SignalLogs)),
		otelMetricsExporter: exporterFor(e.HasSignal(harness.SignalMetrics)),

		harness.EnvOTLPProtocol: harness.ProtocolHTTPProtobuf,
		harness.EnvOTLPEndpoint: e.Endpoint,

		otelLogUserPrompts:       boolValue(true),
		otelLogAssistantResponse: boolValue(true),
		otelLogToolDetails:       boolValue(true),
		otelLogToolContent:       boolValue(true),
	}

	if traces {
		env[claudeEnhancedTelemetry] = "1"
	}

	if e.APIKey != "" && e.HelperPath == "" {
		env[harness.EnvOTLPHeaders] = "Authorization=Bearer " + e.APIKey
	}
	return env
}

func renderedByTerma(key, value string) bool {
	switch key {
	case otelTracesExporter, otelLogsExporter, otelMetricsExporter:
		return value == exporterFor(true) || value == exporterFor(false)
	case otelLogUserPrompts, otelLogAssistantResponse, otelLogToolDetails, otelLogToolContent:
		return value == boolValue(true) || value == boolValue(false)
	case claudeEnhancedTelemetry:
		return value == "1"
	}
	return false
}

func exporterFor(on bool) string {
	if on {
		return exporterOTLP
	}
	return exporterNone
}

func boolValue(on bool) string {
	if on {
		return "1"
	}
	return "0"
}

func isOn(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}
