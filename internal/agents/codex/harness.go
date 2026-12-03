package codex

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/account/serverkey"
	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

type exporter struct {
	dir string
}

const (
	codexLogExporter     = "exporter"
	codexTraceExporter   = "trace_exporter"
	codexMetricsExporter = "metrics_exporter"

	codexLogUserPrompt = "log_user_prompt"

	codexToolResult         = "tool_result"
	codexToolResultMaxBytes = "max_bytes"

	codexSpanAttributes      = "span_attributes"
	codexSpanAttributePrefix = codexSpanAttributes + "/"

	codexAnalyticsTable      = "analytics"
	codexAnalyticsEnabledKey = "enabled"

	codexExporterNone     = "none"
	codexExporterStatsig  = "statsig"
	codexExporterOTLPHTTP = "otlp-http"
	codexExporterOTLPGRPC = "otlp-grpc"

	codexEndpointKey    = "endpoint"
	codexHeadersKey     = "headers"
	codexProtocolKey    = "protocol"
	codexProtocolBinary = "binary"

	codexAuthorizationHeader = "Authorization"

	codexConfigFile    = "config.toml"
	codexProfileSuffix = ".config.toml"

	codexManagedConfigUnix       = "/etc/codex/managed_config.toml"
	codexManagedConfigWindows    = "managed_config.toml"
	codexManagedPreferenceDomain = "com.openai.codex"
	codexManagedPreferenceKey    = "config_toml_base64"
)

var codexEntryTables = []string{codexSpanAttributes, codexToolResult}

var codexSignalKeys = []struct {
	signal harness.Signal
	key    string
}{
	{harness.SignalTraces, codexTraceExporter},
	{harness.SignalLogs, codexLogExporter},
	{harness.SignalMetrics, codexMetricsExporter},
}

func (exporter) Name() string { return name }

func (exporter) DisplayName() string { return displayName }

func (exporter) Detect(ctx context.Context) harness.Detection {
	return harness.DetectBinary(ctx, "codex", harness.SemverRE)
}

func codexHome() (string, error) {
	if dir := strings.TrimSpace(os.Getenv("CODEX_HOME")); dir != "" {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".codex"), nil
}

func (exporter) ConfigPath() (string, error) {
	dir, err := codexHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, codexConfigFile), nil
}

func (c exporter) Status() (harness.Status, error) {
	path, err := c.ConfigPath()
	if err != nil {
		return harness.Status{}, err
	}
	f, err := loadTOML(path)
	if err != nil {
		return harness.Status{}, err
	}

	status := harness.Status{
		ConfigPath: path,
		Exists:     f.Existed,
		ProjectID:  codexSpanAttribute(f.Table, semconv.MiradorProjectIDKey),
	}

	for _, sk := range codexSignalKeys {
		shape := codexExporterOf(f.Table[sk.key])
		if shape.Kind != codexExporterOTLPHTTP && shape.Kind != codexExporterOTLPGRPC {
			continue
		}
		base := codexBaseEndpoint(shape.Endpoint, sk.signal)
		if status.Endpoint == "" {
			status.Endpoint = base
		}
		if codexTermaExporter(f.Table[sk.key], status.Endpoint, sk.signal) {
			status.Signals = append(status.Signals, sk.signal)
			if key := codexKeyFromExporter(f.Table[sk.key]); status.KeyPrefix == "" && serverkey.Is(key) {
				status.KeyPrefix = harness.MaskKey(key)
			}
		}
	}
	status.Connected = status.Endpoint != ""

	status.Conflicts = codexConflicts(f, harness.Exporter{
		Endpoint: status.Endpoint,
		Signals:  status.Signals,
		ResourceAttributes: map[string]string{
			harness.AttrEnduserID:       codexSpanAttribute(f.Table, harness.AttrEnduserID),
			semconv.MiradorProjectIDKey: status.ProjectID,
		},
	})
	if codexAnalyticsDisabled(f.Doc) {
		status.Signals = harness.WithoutSignal(status.Signals, harness.SignalMetrics)
	}

	j, err := harness.LoadJournal(c.dir, c.Name(), path)
	if err != nil {
		return harness.Status{}, err
	}
	if j != nil {
		current, err := canonicalOtel(f.Table)
		if err != nil {
			return harness.Status{}, err
		}
		for key, installed := range j.Installed {
			if current[key] == installed {
				status.ManagedKeys++
			}
		}
	}
	return status, nil
}

func (c exporter) Connect(e harness.Exporter, clearConflicts bool) error {
	rendered := c.render(e)

	path, err := c.ConfigPath()
	if err != nil {
		return err
	}
	f, err := loadTOML(path)
	if err != nil {
		return err
	}
	previousJournal, err := harness.LoadJournal(c.dir, c.Name(), path)
	if err != nil {
		return err
	}
	current, err := canonicalOtel(f.Table)
	if err != nil {
		return err
	}

	cleared := map[string]string{}
	if clearConflicts {
		for _, conflict := range codexConflicts(f, e) {
			if !conflict.Clearable {
				continue
			}
			key := strings.TrimPrefix(conflict.Key, otelTable+".")
			if _, overwritten := rendered[key]; overwritten {
				continue
			}
			if value, ok := current[key]; ok {
				cleared[key] = value
			}
			delete(current, key)
		}
	}

	carried := previousJournal
	if previousJournal != nil {
		copied := *previousJournal
		copied.Installed = maps.Clone(previousJournal.Installed)
		copied.Previous = maps.Clone(previousJournal.Previous)
		for key, installed := range previousJournal.Installed {
			if _, writes := rendered[key]; writes {
				continue
			}
			if current[key] != installed {
				continue
			}
			if prior := previousJournal.Previous[key]; prior != nil {
				current[key] = *prior
			} else {
				delete(current, key)
			}
			delete(copied.Installed, key)
			delete(copied.Previous, key)
		}
		carried = &copied
	}

	j := harness.NewJournal(c.Name(), path, current, rendered, cleared, nil, carried)

	maps.Copy(current, rendered)
	f.Table, err = otelFromCanonical(current)
	if err != nil {
		return err
	}

	if err := j.Save(c.dir); err != nil {
		return err
	}
	defer harness.PruneJournals(c.dir)
	if err := f.Save(e.APIKey != ""); err != nil {
		var rollbackErr error
		if previousJournal != nil {
			rollbackErr = previousJournal.Save(c.dir)
		} else {
			rollbackErr = harness.DeleteJournal(c.dir, c.Name(), path)
		}
		if rollbackErr != nil {
			return fmt.Errorf("write config: %w (also failed to restore telemetry journal: %w)", err, rollbackErr)
		}
		return err
	}
	return nil
}

func (c exporter) Disconnect() (harness.DisconnectResult, error) {
	path, err := c.ConfigPath()
	if err != nil {
		return harness.DisconnectResult{}, err
	}
	j, err := harness.LoadJournal(c.dir, c.Name(), path)
	if err != nil || j == nil {
		return harness.DisconnectResult{}, err
	}
	f, err := loadTOML(path)
	if err != nil {
		return harness.DisconnectResult{}, err
	}
	current, err := canonicalOtel(f.Table)
	if err != nil {
		return harness.DisconnectResult{}, err
	}
	result, remaining := j.Apply(current)
	slices.Sort(result.Skipped)

	defer harness.PruneJournals(c.dir)
	if result.Removed > 0 || result.Restored > 0 {
		f.Table, err = otelFromCanonical(current)
		if err != nil {
			return result, err
		}
		if err := f.Save(false); err != nil {
			return result, err
		}
	}

	if remaining != nil && !remaining.Empty() {
		return result, remaining.Save(c.dir)
	}
	return result, harness.DeleteJournal(c.dir, c.Name(), path)
}

func (c exporter) Backup(endpoint string) (string, error) {
	path, err := c.ConfigPath()
	if err != nil {
		return "", err
	}
	f, err := loadTOML(path)
	if err != nil {
		return "", err
	}
	j, err := harness.LoadJournal(c.dir, c.Name(), path)
	if err != nil {
		return "", err
	}
	if j != nil {
		return f.Backup(false)
	}
	pointsAtTerma := false
	for _, sk := range codexSignalKeys {
		if codexTermaExporter(f.Table[sk.key], endpoint, sk.signal) {
			pointsAtTerma = true
		}
	}
	return f.Backup(!pointsAtTerma)
}

func (c exporter) CurrentCredential(endpoint, projectID string) (string, bool) {
	path, err := c.ConfigPath()
	if err != nil {
		return "", false
	}
	f, err := loadTOML(path)
	if err != nil {
		return "", false
	}
	if codexSpanAttribute(f.Table, semconv.MiradorProjectIDKey) != projectID {
		return "", false
	}
	for _, sk := range codexSignalKeys {
		if !codexTermaExporter(f.Table[sk.key], endpoint, sk.signal) {
			continue
		}
		if key := codexKeyFromExporter(f.Table[sk.key]); serverkey.Is(key) {
			return key, true
		}
	}
	return "", false
}

func (exporter) Local(string) (harness.Harness, bool) { return nil, false }

var (
	_ harness.Harness = exporter{}
)
