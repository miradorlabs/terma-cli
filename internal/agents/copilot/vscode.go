package copilot

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tailscale/hujson"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/harness"
)

const (
	hostEnabled  = "chat.agentHost.otel.enabled"
	hostExporter = "chat.agentHost.otel.exporterType"
	hostEndpoint = "chat.agentHost.otel.otlpEndpoint"
	hostContent  = "chat.agentHost.otel.captureContent"
	otlpHTTP     = "otlp-http"
	syncIgnored  = "settingsSync.ignoredSettings"
)

var exporterKeys = []string{hostEnabled, hostExporter, hostEndpoint, hostContent}

var vscodeFlavors = []string{"Code", "Code - Insiders"}

const copilotStorage = "github.copilot-chat"

func vscodeUserDirs(all bool) []string {
	base := os.Getenv("VSCODE_APPDATA")
	if base == "" {
		var err error
		if base, err = os.UserConfigDir(); err != nil {
			return nil
		}
	}
	var dirs []string
	for _, flavor := range vscodeFlavors {
		dir := filepath.Join(base, flavor, "User")
		probe := filepath.Join(dir, "globalStorage", copilotStorage)
		if all {
			probe = dir
		}
		if info, err := os.Stat(probe); err == nil && info.IsDir() {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

func (a Agent) undoPaths() []string {
	var paths []string
	for _, dir := range vscodeUserDirs(true) {
		paths = append(paths, filepath.Join(dir, "settings.json"))
	}
	records, _ := filepath.Glob(filepath.Join(a.ConfigDir, config.SetupDir, name+"-*.json"))
	for _, record := range records {
		var j struct {
			ConfigPath string `json:"config_path"`
		}
		if data, err := os.ReadFile(record); err == nil && json.Unmarshal(data, &j) == nil && j.ConfigPath != "" && !slices.Contains(paths, j.ConfigPath) {
			paths = append(paths, j.ConfigPath)
		}
	}
	return paths
}

var shellEndpoints = []string{harness.EnvOTLPEndpoint, "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "COPILOT_OTEL_ENDPOINT"}

const shellExporterType = "COPILOT_OTEL_EXPORTER_TYPE"

var shellProtocols = []string{harness.EnvOTLPProtocol, "OTEL_EXPORTER_OTLP_TRACES_PROTOCOL", "COPILOT_OTEL_PROTOCOL"}

var tlsVariables = []string{
	"OTEL_EXPORTER_OTLP_CERTIFICATE", "OTEL_EXPORTER_OTLP_TRACES_CERTIFICATE", "OTEL_EXPORTER_OTLP_METRICS_CERTIFICATE",
	"OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE", "OTEL_EXPORTER_OTLP_TRACES_CLIENT_CERTIFICATE", "OTEL_EXPORTER_OTLP_METRICS_CLIENT_CERTIFICATE",
	"OTEL_EXPORTER_OTLP_CLIENT_KEY", "OTEL_EXPORTER_OTLP_TRACES_CLIENT_KEY", "OTEL_EXPORTER_OTLP_METRICS_CLIENT_KEY",
}

func shellTLS() string {
	var set []string
	for _, name := range tlsVariables {
		if os.Getenv(name) != "" {
			set = append(set, name)
		}
	}
	return strings.Join(set, " ")
}

func shellEndpoint(addr string) (string, bool) {
	for _, name := range shellEndpoints {
		if v := os.Getenv(name); v != "" && !relayURL(v, addr) {
			return name, true
		}
	}
	if v := strings.ToLower(strings.TrimSpace(os.Getenv(shellExporterType))); v != "" && v != otlpHTTP {
		return shellExporterType, true
	}
	for _, name := range shellProtocols {
		if strings.Contains(strings.ToLower(os.Getenv(name)), "grpc") {
			return name, true
		}
	}
	return "", false
}

func relayURL(raw, addr string) bool {
	u, err := url.Parse(strings.Trim(raw, `"'`))
	return err == nil && addr != "" && u.Scheme == "http" && u.Host == addr
}

func exporterSettings(cfg agents.RelayConfig) map[string]string {
	return map[string]string{
		hostEnabled:  "true",
		hostExporter: string(hujson.String(otlpHTTP)),
		hostEndpoint: string(hujson.String(cfg.Endpoint + "/" + cfg.Token + "/v1/traces")),
		hostContent:  "true",
	}
}

func (a Agent) connectVSCode(dir string, cfg agents.RelayConfig) (path string, changed bool, note string, err error) {
	path = filepath.Join(dir, "settings.json")
	if a.ConfigDir == "" {
		return path, false, "", errors.New("no config directory to record VS Code's earlier settings in")
	}
	writePath, _, err := config.ResolveWritePath(path)
	if err != nil {
		return path, false, "", err
	}
	data, err := os.ReadFile(writePath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return path, false, "", err
	}
	doc, err := parseSettings(data)
	if err != nil {
		return path, false, "", fmt.Errorf("it does not parse as JSON with comments: %w", err)
	}
	installing := exporterSettings(cfg)
	existing := map[string]string{}
	for key := range installing {
		if raw, ok := doc.raw(key); ok {
			existing[key] = raw
		}
	}
	previous, err := harness.LoadJournal(a.ConfigDir, name, path)
	if err != nil {
		return path, false, "", err
	}
	endpoint, _ := doc.text(hostEndpoint)
	own := previous == nil && strings.HasPrefix(endpoint, cfg.Endpoint+"/")
	if own {
		clear(existing)
	}
	for _, key := range exporterKeys {
		if err := doc.set(key, installing[key]); err != nil {
			return path, false, "", err
		}
	}
	switch added, ok := doc.ignoreNames(exporterKeys); {
	case !ok:
		note = "Could not add terma's settings to " + syncIgnored + " in " + path + ", which is not a list of names: with Settings Sync on, add " + strings.Join(exporterKeys, ", ") + " to it yourself, or they follow you to your other machines."
	case own:
		installing[syncIgnored] = rawList(exporterKeys)
	case len(added) > 0:
		if previous != nil {
			for _, name := range listOf(previous.Installed[syncIgnored]) {
				if !slices.Contains(added, name) {
					added = append(added, name)
				}
			}
		}
		installing[syncIgnored] = rawList(added)
	}
	if err := harness.NewJournal(name, path, existing, installing, nil, nil, previous).Save(a.ConfigDir); err != nil {
		return path, false, "", fmt.Errorf("%w: %w", config.ErrStateWrite, err)
	}
	out := doc.pack()
	if err := config.WriteExternalFile(path, writePath, out, harness.SettingsMode); err != nil {
		var restoreErr error
		if previous != nil {
			restoreErr = previous.Save(a.ConfigDir)
		} else {
			restoreErr = harness.DeleteJournal(a.ConfigDir, name, path)
		}
		if restoreErr != nil {
			return path, false, "", errors.Join(err, fmt.Errorf("%w: restore the journal of %s: %w", config.ErrStateWrite, path, restoreErr))
		}
		return path, false, "", err
	}
	return path, !bytes.Equal(out, data), note, nil
}

func (a Agent) disconnectVSCode(path, token string) (changed bool, skipped []string, err error) {
	j, err := harness.LoadJournal(a.ConfigDir, name, path)
	if err != nil {
		return false, nil, err
	}
	writePath, _, err := config.ResolveWritePath(path)
	var data []byte
	if err == nil {
		data, err = os.ReadFile(writePath)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil, harness.DeleteJournal(a.ConfigDir, name, path)
	}
	if j == nil && (err != nil || token == "" || !bytes.Contains(data, []byte("/"+token))) {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, err
	}
	doc, err := parseSettings(data)
	if err != nil {
		return false, nil, fmt.Errorf("%s does not parse as JSON with comments, so terma leaves it alone: %w", path, err)
	}
	if j == nil {
		j = doc.unrecorded(path, token)
	}
	doc.unignoreNames(listOf(j.Installed[syncIgnored]))
	delete(j.Installed, syncIgnored)
	delete(j.Previous, syncIgnored)
	current := map[string]string{}
	for key := range j.Installed {
		if raw, ok := doc.raw(key); ok {
			current[key] = raw
		} else {
			delete(j.Installed, key)
			delete(j.Previous, key)
		}
	}
	result, remaining := j.Apply(current)
	for key := range j.Installed {
		if raw, ok := current[key]; ok {
			err = doc.set(key, raw)
		} else {
			doc.remove(key)
		}
		if err != nil {
			return false, nil, err
		}
	}
	slices.Sort(result.Skipped)
	out := doc.pack()
	if changed = !bytes.Equal(out, data); changed {
		mode := harness.SettingsMode
		if info, err := os.Stat(writePath); err == nil {
			mode = info.Mode().Perm()
		}
		if err := config.WriteExternalFile(path, writePath, out, mode); err != nil {
			return false, nil, err
		}
	}
	if remaining.Empty() {
		return changed, result.Skipped, harness.DeleteJournal(a.ConfigDir, name, path)
	}
	return changed, result.Skipped, remaining.Save(a.ConfigDir)
}

func vscodePointed(path, addr string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	doc, err := parseSettings(data)
	if err != nil {
		return false
	}
	enabled, _ := doc.raw(hostEnabled)
	endpoint, _ := doc.text(hostEndpoint)
	exporter, set := doc.text(hostExporter)
	return enabled == "true" && (!set || exporter == otlpHTTP) && strings.HasPrefix(endpoint, "http://"+addr+"/")
}

func (d *settingsDoc) unrecorded(path, token string) *harness.Journal {
	installed := map[string]string{}
	if endpoint, _ := d.text(hostEndpoint); strings.Contains(endpoint, "/"+token) {
		for _, key := range exporterKeys {
			if raw, ok := d.raw(key); ok && (key == hostEndpoint || raw == "true" || raw == string(hujson.String(otlpHTTP))) {
				installed[key] = raw
			}
		}
		installed[syncIgnored] = rawList(exporterKeys)
	}
	return harness.NewJournal(name, path, nil, installed, nil, nil, nil)
}
