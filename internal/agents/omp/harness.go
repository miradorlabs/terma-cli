package omp

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/harness"
)

type exporter struct {
	dir string
}

const (
	envFileName = ".env"

	envAgentDir  = "PI_CODING_AGENT_DIR"
	envConfigDir = "PI_CONFIG_DIR"

	ompCaptureContentEnv  = "OTEL_INSTRUMENTATION_GENAI_CAPTURE_MESSAGE_CONTENT"
	ompCaptureContentFull = "full"
	envSDKDisabled        = "OTEL_SDK_DISABLED"

	exporterOTLP = "otlp"
	exporterNone = "none"
)

func signalKey(s harness.Signal, suffix string) string {
	return "OTEL_EXPORTER_OTLP_" + strings.ToUpper(string(s)) + "_" + suffix
}

func signalExporterKey(s harness.Signal) string {
	return "OTEL_" + strings.ToUpper(string(s)) + "_EXPORTER"
}

func (exporter) Name() string { return name }

func (exporter) DisplayName() string { return displayName }

func (exporter) Local(string) (harness.Harness, bool) { return nil, false }

func (exporter) Detect(ctx context.Context) harness.Detection {
	return harness.DetectBinary(ctx, "omp", harness.SemverRE)
}

func ompAgentDir() (string, error) {
	if dir := os.Getenv(envAgentDir); dir != "" {
		return filepath.Abs(dir)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	root := os.Getenv(envConfigDir)
	if root == "" {
		root = ".omp"
	}
	return filepath.Join(home, root, "agent"), nil
}

func (exporter) ConfigPath() (string, error) {
	dir, err := ompAgentDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, envFileName), nil
}

func (c exporter) Status() (harness.Status, error) {
	path, err := c.ConfigPath()
	if err != nil {
		return harness.Status{}, err
	}
	f, err := loadEnvFile(path)
	if err != nil {
		return harness.Status{}, err
	}
	values := f.values()
	status := harness.Status{ConfigPath: path, Exists: f.existed}

	misrouted := false
	resolve := func(s harness.Signal) string {
		if per := values[signalKey(s, "ENDPOINT")]; per != "" {
			misrouted = misrouted || !strings.HasSuffix(per, "/v1/"+string(s))
			return strings.TrimSuffix(strings.TrimRight(per, "/"), "/v1/"+string(s))
		}
		return strings.TrimRight(values[harness.EnvOTLPEndpoint], "/")
	}
	status.Endpoint = resolve(harness.SignalTraces)
	split := slices.ContainsFunc(harness.AllSignals, func(s harness.Signal) bool { return resolve(s) != status.Endpoint })
	disabled := strings.EqualFold(strings.TrimSpace(values[envSDKDisabled]), "true")
	for _, s := range harness.AllSignals {
		protocol := values[signalKey(s, "PROTOCOL")]
		if protocol == "" {
			protocol = values[harness.EnvOTLPProtocol]
		}
		if !disabled && exportsOTLP(values[signalExporterKey(s)]) && (protocol == "" || protocol == harness.ProtocolHTTPProtobuf) {
			status.Signals = append(status.Signals, s)
		}
	}
	status.Connected = !split && !misrouted && slices.Contains(status.Signals, harness.SignalTraces) && tokenPath(status.Endpoint)
	status.Conflicts = ompConflicts(harness.Exporter{Endpoint: status.Endpoint})

	j, err := harness.LoadJournal(c.dir, c.Name(), path)
	if err != nil {
		return harness.Status{}, err
	}
	if j != nil {
		for key, installed := range j.Installed {
			if v, ok := values[key]; ok && v == installed {
				status.ManagedKeys++
			}
		}
	}
	return status, nil
}

func (c exporter) ConflictsWith(e harness.Exporter) ([]harness.Conflict, error) {
	return ompConflicts(e), nil
}

func (c exporter) Connect(e harness.Exporter, _ bool) error {
	path, err := c.ConfigPath()
	if err != nil {
		return err
	}
	f, err := loadEnvFile(path)
	if err != nil {
		return err
	}
	previous, err := harness.LoadJournal(c.dir, c.Name(), path)
	if err != nil {
		return err
	}
	current := f.values()
	rollback := previous
	if previous != nil {
		kept := *previous
		kept.Installed, kept.Previous = maps.Clone(previous.Installed), maps.Clone(previous.Previous)
		rollback = &kept
	}
	changes := retireUnwritten(previous, current)
	installing := managed(e, current)
	existing := f.entries()
	if previous != nil {
		for key, installed := range previous.Installed {
			if v, ok := current[key]; ok && v == installed {
				existing[key] = v
			}
		}
	}
	j := harness.NewJournal(c.Name(), path, existing, installing, nil, nil, previous)
	switch {
	case previous != nil:
		j.ConfigMode = previous.ConfigMode
	case f.existed:
		j.ConfigMode = new(f.mode)
	}

	for key, value := range installing {
		changes[key] = new(envLine(key, value))
	}
	if err := f.apply(changes); err != nil {
		return err
	}

	if err := j.Save(c.dir); err != nil {
		return err
	}
	defer harness.PruneJournals(c.dir)
	if err := f.save(nil); err != nil {
		var rollbackErr error
		if rollback != nil {
			rollbackErr = rollback.Save(c.dir)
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
	f, err := loadEnvFile(path)
	if err != nil {
		return harness.DisconnectResult{}, err
	}
	before := f.values()
	after := maps.Clone(before)
	result, remaining := j.Apply(after)
	slices.Sort(result.Skipped)

	defer harness.PruneJournals(c.dir)
	if result.Removed+result.Restored > 0 {
		changes := map[string]*string{}
		for key := range j.Installed {
			was, had := before[key]
			now, has := after[key]
			switch {
			case !has && had:
				changes[key] = nil
			case has && (!had || now != was):
				text, _ := journaledEntry(key, now)
				changes[key] = &text
			}
		}
		if err := f.apply(changes); err != nil {
			return result, err
		}
		mode := j.ConfigMode
		if mode != nil && !remaining.Empty() {
			mode = new(harness.SettingsMode)
		}
		if err := f.save(mode); err != nil {
			return result, err
		}
	}
	if !remaining.Empty() {
		return result, remaining.Save(c.dir)
	}
	return result, harness.DeleteJournal(c.dir, c.Name(), path)
}

func (exporter) CurrentCredential(string, string) (string, bool) { return "", false }

func (exporter) Backup(string) (string, error) { return "", nil }

func managed(e harness.Exporter, current map[string]string) map[string]string {
	base := strings.TrimRight(e.Endpoint, "/") + "/" + e.APIKey
	out := map[string]string{
		harness.EnvOTLPEndpoint: base,
		harness.EnvOTLPProtocol: harness.ProtocolHTTPProtobuf,
		envSDKDisabled:          "false",
	}
	for _, s := range harness.AllSignals {
		out[signalKey(s, "ENDPOINT")] = harness.Exporter{Endpoint: base}.SignalEndpoint(s)
		out[signalKey(s, "PROTOCOL")] = harness.ProtocolHTTPProtobuf
		if v := current[signalExporterKey(s)]; strings.TrimSpace(v) == "" || !exportsOTLP(v) {
			out[signalExporterKey(s)] = exporterOTLP
		}
	}
	return out
}

func retireUnwritten(previous *harness.Journal, current map[string]string) map[string]*string {
	changes := map[string]*string{}
	if previous == nil {
		return changes
	}
	keys := []string{harness.EnvOTLPHeaders, ompCaptureContentEnv}
	for _, s := range harness.AllSignals {
		keys = append(keys, signalKey(s, "HEADERS"))
	}
	for _, key := range keys {
		installed, owned := previous.Installed[key]
		if !owned {
			continue
		}
		if current[key] == installed {
			if prior := previous.Previous[key]; prior != nil {
				text, value := journaledEntry(key, *prior)
				changes[key], current[key] = &text, value
			} else {
				changes[key] = nil
				delete(current, key)
			}
		}
		delete(previous.Installed, key)
		delete(previous.Previous, key)
	}
	return changes
}

func exportsOTLP(list string) bool {
	otlp, named := false, false
	for e := range strings.SplitSeq(list, ",") {
		switch strings.ToLower(strings.TrimSpace(e)) {
		case "":
			continue
		case exporterNone:
			return false
		case exporterOTLP:
			otlp = true
		}
		named = true
	}
	return otlp || !named
}

func tokenPath(endpoint string) bool {
	u, err := url.Parse(endpoint)
	return err == nil && u.Host != "" && strings.Trim(u.Path, "/") != ""
}

var _ harness.Harness = exporter{}
