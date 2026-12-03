package grok

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/tomledit"
	"github.com/miradorlabs/terma-cli/internal/harness"
)

type exporter struct {
	dir string
}

const (
	configFileName = "config.toml"
	telemetryTable = "telemetry"

	keyEnabled               = "otel_enabled"
	keyLogsExporter          = "otel_logs_exporter"
	keyLogsEndpoint          = "otel_logs_endpoint"
	keyLogsProtocol          = "otel_logs_protocol"
	keyLogUserPrompts        = "otel_log_user_prompts"
	keyLogAssistantResponses = "otel_log_assistant_responses"
	keyLogToolDetails        = "otel_log_tool_details"
	keyLogToolContent        = "otel_log_tool_content"

	keyEndpoint        = "otel_endpoint"
	keyMetricsExporter = "otel_metrics_exporter"
	keyMetricsEndpoint = "otel_metrics_endpoint"

	exporterOTLP = "otlp"
	logsPath     = "/v1/logs"
)

var managedKeys = []string{
	keyEnabled, keyLogsExporter, keyLogsEndpoint, keyLogsProtocol,
	keyLogUserPrompts, keyLogAssistantResponses, keyLogToolDetails, keyLogToolContent,
}

func (exporter) Name() string { return name }

func (exporter) DisplayName() string { return displayName }

func (exporter) Local(string) (harness.Harness, bool) { return nil, false }

func (exporter) Detect(ctx context.Context) harness.Detection {
	return harness.DetectBinary(ctx, "grok", harness.SemverRE)
}

func (exporter) ConfigPath() (string, error) {
	home, err := grokHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, configFileName), nil
}

func relayBase(e harness.Exporter) string {
	base := strings.TrimRight(e.Endpoint, "/")
	if e.APIKey != "" {
		base += "/" + e.APIKey
	}
	return base
}

func managed(e harness.Exporter) map[string]any {
	return map[string]any{
		keyEnabled:               true,
		keyLogsExporter:          exporterOTLP,
		keyLogsEndpoint:          relayBase(e) + logsPath,
		keyLogsProtocol:          harness.ProtocolHTTPProtobuf,
		keyLogUserPrompts:        true,
		keyLogAssistantResponses: true,
		keyLogToolDetails:        true,
		keyLogToolContent:        true,
	}
}

func (c exporter) loadConfig() (string, *tomledit.File, error) {
	path, err := c.ConfigPath()
	if err != nil {
		return "", nil, err
	}
	f, err := tomledit.Load(path, telemetryTable)
	return path, f, err
}

func (c exporter) Status() (harness.Status, error) {
	path, f, err := c.loadConfig()
	if err != nil {
		return harness.Status{}, err
	}
	st := harness.Status{ConfigPath: path, Exists: f.Existed}
	if endpoint, _ := f.Table[keyLogsEndpoint].(string); endpoint != "" {
		if base, ok := strings.CutSuffix(endpoint, logsPath); ok && tokenPath(base) {
			st.Endpoint = base
		}
	}
	st.Connected = st.Endpoint != "" && holds(f.Table, managed(harness.Exporter{Endpoint: st.Endpoint}))
	if st.Connected {
		st.Signals = []harness.Signal{harness.SignalLogs}
	}
	st.Conflicts = grokConflicts(harness.Exporter{Endpoint: st.Endpoint}, f.Table)

	j, err := harness.LoadJournal(c.dir, c.Name(), path)
	if err != nil {
		return harness.Status{}, err
	}
	if j != nil {
		current := rendered(f.Table)
		for key, installed := range j.Installed {
			if v, ok := current[key]; ok && v == installed {
				st.ManagedKeys++
			}
		}
	}
	return st, nil
}

func holds(table, want map[string]any) bool {
	got, wanted := rendered(table), rendered(want)
	for key, v := range wanted {
		if got[key] != v {
			return false
		}
	}
	return true
}

func rendered(table map[string]any) map[string]string {
	out := map[string]string{}
	for _, key := range managedKeys {
		v, ok := table[key]
		if !ok {
			continue
		}
		if text, err := tomledit.Render(v); err == nil {
			out[key] = text
		}
	}
	return out
}

func (c exporter) ConflictsWith(e harness.Exporter) ([]harness.Conflict, error) {
	_, f, err := c.loadConfig()
	if err != nil {
		return nil, err
	}
	return grokConflicts(e, f.Table), nil
}

func (c exporter) Connect(e harness.Exporter, _ bool) error {
	path, f, err := c.loadConfig()
	if err != nil {
		return err
	}
	previous, err := harness.LoadJournal(c.dir, c.Name(), path)
	if err != nil {
		return err
	}
	want := managed(e)
	j := harness.NewJournal(c.Name(), path, rendered(f.Table), rendered(want), nil, nil, previous)
	switch {
	case previous != nil:
		j.ConfigMode = previous.ConfigMode
	case f.Existed:
		j.ConfigMode = new(f.Mode())
	}
	maps.Copy(f.Table, want)

	if err := j.Save(c.dir); err != nil {
		return err
	}
	defer harness.PruneJournals(c.dir)
	if err := f.Save(true); err != nil {
		var rollbackErr error
		if previous != nil {
			rollbackErr = previous.Save(c.dir)
		} else {
			rollbackErr = harness.DeleteJournal(c.dir, c.Name(), path)
		}
		if rollbackErr != nil {
			return fmt.Errorf("write %s: %w (also failed to restore its journal: %w)", path, err, rollbackErr)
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
	_, f, err := c.loadConfig()
	if err != nil {
		return harness.DisconnectResult{}, err
	}
	before := rendered(f.Table)
	after := maps.Clone(before)
	result, remaining := j.Apply(after)
	slices.Sort(result.Skipped)

	defer harness.PruneJournals(c.dir)
	if result.Removed+result.Restored > 0 {
		for key := range j.Installed {
			was, had := before[key]
			now, has := after[key]
			switch {
			case !has && had:
				delete(f.Table, key)
			case has && (!had || now != was):
				v, err := tomledit.Parse(now)
				if err != nil {
					return result, err
				}
				f.Table[key] = v
			}
		}
		if err := f.Save(!remaining.Empty()); err != nil {
			return result, err
		}
		if remaining.Empty() && j.ConfigMode != nil {
			if err := os.Chmod(path, *j.ConfigMode); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return result, err
			}
		}
	}
	if !remaining.Empty() {
		return result, remaining.Save(c.dir)
	}
	return result, harness.DeleteJournal(c.dir, c.Name(), path)
}

func (exporter) CurrentCredential(string, string) (string, bool) { return "", false }

func (exporter) Backup(string) (string, error) { return "", nil }

func tokenPath(endpoint string) bool {
	u, err := url.Parse(endpoint)
	return err == nil && u.Host != "" && strings.Trim(u.Path, "/") != ""
}

var _ harness.Harness = exporter{}
