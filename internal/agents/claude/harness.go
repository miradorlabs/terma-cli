package claude

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/harness"
)

type exporter struct {
	root          string
	dir           string
	helperCommand string
	goos          string
}

func (c exporter) targetGOOS() string {
	if c.goos != "" {
		return c.goos
	}
	return runtime.GOOS
}

const claudeProjectSettings = ".claude/settings.json"

const claudeProjectLocalSettings = ".claude/settings.local.json"

func (c exporter) Local(root string) (harness.Harness, bool) {
	return exporter{root: root, dir: c.dir, goos: c.goos}, true
}

const (
	claudeEnableTelemetry   = "CLAUDE_CODE_ENABLE_TELEMETRY"
	claudeEnhancedTelemetry = "CLAUDE_CODE_ENHANCED_TELEMETRY_BETA"

	otelTracesExporter  = "OTEL_TRACES_EXPORTER"
	otelLogsExporter    = "OTEL_LOGS_EXPORTER"
	otelMetricsExporter = "OTEL_METRICS_EXPORTER"

	otelLogUserPrompts       = "OTEL_LOG_USER_PROMPTS"
	otelLogAssistantResponse = "OTEL_LOG_ASSISTANT_RESPONSES"
	otelLogToolDetails       = "OTEL_LOG_TOOL_DETAILS"
	otelLogToolContent       = "OTEL_LOG_TOOL_CONTENT"

	exporterOTLP = "otlp"
	exporterNone = "none"

	claudeBetaTracingDetailed = "ENABLE_BETA_TRACING_DETAILED"
	claudeBetaTracingEndpoint = "BETA_TRACING_ENDPOINT"

	claudeOtelHeadersHelper = "otelHeadersHelper"
)

var perSignalOverrides = []struct {
	endpoint, protocol, headers string
	signal                      harness.Signal
}{
	{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_PROTOCOL", "OTEL_EXPORTER_OTLP_TRACES_HEADERS", harness.SignalTraces},
	{"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT", "OTEL_EXPORTER_OTLP_LOGS_PROTOCOL", "OTEL_EXPORTER_OTLP_LOGS_HEADERS", harness.SignalLogs},
	{"OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "OTEL_EXPORTER_OTLP_METRICS_PROTOCOL", "OTEL_EXPORTER_OTLP_METRICS_HEADERS", harness.SignalMetrics},
}

var claudeManagedKeys = []string{
	claudeEnableTelemetry,
	claudeEnhancedTelemetry,
	otelTracesExporter,
	otelLogsExporter,
	otelMetricsExporter,
	harness.EnvOTLPProtocol,
	harness.EnvOTLPEndpoint,
	harness.EnvOTLPHeaders,
	otelLogUserPrompts,
	otelLogAssistantResponse,
	otelLogToolDetails,
	otelLogToolContent,
}

var claudeLocalKeys = []string{
	claudeEnhancedTelemetry,
	otelTracesExporter,
	otelLogsExporter,
	otelMetricsExporter,
	otelLogUserPrompts,
	otelLogAssistantResponse,
	otelLogToolDetails,
	otelLogToolContent,
}

func (c exporter) managedKeys() []string {
	if c.root != "" {
		return claudeLocalKeys
	}
	return claudeManagedKeys
}

func (exporter) Name() string { return name }

func (exporter) DisplayName() string { return displayName }

func (exporter) Detect(ctx context.Context) harness.Detection {
	return harness.DetectBinary(ctx, "claude", harness.SemverRE)
}

func (c exporter) ConfigPath() (string, error) {
	if c.root != "" {
		return filepath.Join(c.root, filepath.FromSlash(claudeProjectSettings)), nil
	}
	if dir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); dir != "" {
		return filepath.Join(dir, "settings.json"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".claude", "settings.json"), nil
}

func (c exporter) Status() (harness.Status, error) {
	path, err := c.ConfigPath()
	if err != nil {
		return harness.Status{}, err
	}
	s, err := loadSettings(path)
	if err != nil {
		return harness.Status{}, err
	}

	status := harness.Status{
		ConfigPath: path,
		Exists:     s.existed,
		Endpoint:   s.env[harness.EnvOTLPEndpoint],
	}

	status.Connected = isOn(s.env[claudeEnableTelemetry]) && status.Endpoint != ""

	status.Signals = claudeSignals(s.env)
	if c.root != "" {
		status.Signals = nil
		keys := map[harness.Signal]string{harness.SignalTraces: otelTracesExporter, harness.SignalLogs: otelLogsExporter, harness.SignalMetrics: otelMetricsExporter}
		for _, sig := range harness.AllSignals {
			if s.env[keys[sig]] != exporterNone {
				status.Signals = append(status.Signals, sig)
			}
		}
		for _, key := range claudeLocalKeys {
			switch v := s.env[key]; {
			case slices.Contains(captureKeys, key) && v == boolValue(false):
				status.StaleContent = true
			case v == exporterNone || v == boolValue(false):
				status.HasPolicy = true
			}
		}
	}

	status.KeyPrefix = maskKeyFromHeaders(s.env[harness.EnvOTLPHeaders])
	if status.KeyPrefix == "" {
		if helper := stringSetting(s.root, claudeOtelHeadersHelper); helper != "" && harness.IsOwnHelper(c.dir, helper) {
			status.KeyPrefix = harness.MaskKey(harness.KeyFromHelper(helper))
		}
	}
	j, err := harness.LoadJournal(c.dir, c.Name(), path)
	if err != nil {
		return harness.Status{}, err
	}
	status.ProjectID = projectIDOf(j)
	if j != nil {
		for key, installed := range j.Installed {
			if current, ok := s.env[key]; ok && current == installed {
				status.ManagedKeys++
			}
		}
		for key, installed := range j.InstalledSettings {
			if stringSetting(s.root, key) == installed {
				status.ManagedKeys++
			}
		}
	} else if c.root != "" {
		for _, key := range c.managedKeys() {
			if _, ok := s.env[key]; ok {
				status.ManagedKeys++
			}
		}
	}

	status.Conflicts = claudeConflicts(c.dir, c.targetGOOS(), s.env, s.root, harness.Exporter{
		Endpoint: status.Endpoint,
		Signals:  status.Signals,
	}, c.layer())
	return status, nil
}

func (c exporter) Backup(endpoint string) (string, error) {
	path, err := c.ConfigPath()
	if err != nil {
		return "", err
	}
	s, err := loadSettings(path)
	if err != nil {
		return "", err
	}

	j, err := harness.LoadJournal(c.dir, c.Name(), path)
	if err != nil {
		return "", err
	}
	if j != nil {
		return s.backup(false)
	}
	return s.backup(s.env[harness.EnvOTLPEndpoint] != endpoint)
}

func (c exporter) ManagedKeys() []string { return c.managedKeys() }

func (exporter) LocalOffOnly() {}

var (
	_ harness.Harness      = exporter{}
	_ harness.LocalOffOnly = exporter{}
)
