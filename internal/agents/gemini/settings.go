package gemini

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/relayexport"
	"github.com/miradorlabs/terma-cli/internal/config"
)

func geminiHome() (string, error) {
	if d := os.Getenv("GEMINI_CLI_HOME"); d != "" {
		return d, nil
	}
	return os.UserHomeDir()
}

func settingsPath() (string, error) {
	home, err := geminiHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".gemini", "settings.json"), nil
}

func extensionDir() (string, error) {
	home, err := geminiHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".gemini", "extensions", "terma"), nil
}

var geminiHookEvents = []struct{ gemini, terma string }{
	{"SessionStart", "gemini-session-start"},
	{"BeforeAgent", "gemini-prompt"},
	{"AfterTool", "gemini-after-tool"},
	{"AfterAgent", "gemini-after-agent"},
	{"SessionEnd", "gemini-session-end"},
}

func connectRelay(endpoint string, hookCommand []string) (settings, extension string, err error) {
	if settings, err = settingsPath(); err != nil {
		return "", "", err
	}
	doc := map[string]any{}
	if data, err := os.ReadFile(settings); err == nil {
		if err := json.Unmarshal(data, &doc); err != nil {
			return "", "", fmt.Errorf("%s does not parse as JSON, so terma leaves it alone: %w", settings, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", "", err
	}
	tel, _ := doc["telemetry"].(map[string]any)
	if tel == nil {
		tel = map[string]any{}
	}
	for k, v := range map[string]any{"enabled": true, "target": "local", "otlpEndpoint": endpoint, "otlpProtocol": "http", "logPrompts": true, "traces": true} {
		tel[k] = v
	}
	doc["telemetry"] = tel
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return "", "", err
	}
	writeSettings, _, err := config.ResolveWritePath(settings)
	if err != nil {
		return "", "", err
	}
	if err := config.WriteExternalFile(settings, writeSettings, append(data, '\n'), 0o600); err != nil {
		return "", "", err
	}

	if extension, err = extensionDir(); err != nil {
		return "", "", err
	}
	hooks := map[string]any{}
	command := shellQuoteArgs(hookCommand)
	for _, e := range geminiHookEvents {
		entry := map[string]any{"hooks": []any{map[string]any{"type": "command", "command": command + " " + e.terma}}}
		if e.gemini == "AfterTool" {
			entry["matcher"] = "*"
		}
		hooks[e.gemini] = []any{entry}
	}
	hooksJSON, _ := json.MarshalIndent(map[string]any{"hooks": hooks}, "", "  ")
	manifest, _ := json.MarshalIndent(map[string]any{"name": "terma", "version": "1.0.0"}, "", "  ")
	if err := os.MkdirAll(filepath.Join(extension, "hooks"), 0o700); err != nil {
		return "", "", err
	}
	if err := config.WriteFileAtomic(filepath.Join(extension, "gemini-extension.json"), append(manifest, '\n'), 0o600); err != nil {
		return "", "", err
	}
	return settings, extension, config.WriteFileAtomic(filepath.Join(extension, "hooks", "hooks.json"), append(hooksJSON, '\n'), 0o600)
}

var relayTelemetryKeys = []string{"enabled", "target", "otlpEndpoint", "otlpProtocol", "logPrompts", "traces"}

func disconnectRelay(token string) ([]string, error) {
	extension, err := extensionDir()
	if err != nil {
		return nil, err
	}
	removed, err := relayexport.RemoveOwn(extension)
	if err != nil {
		return nil, err
	}
	settings, err := settingsPath()
	if err != nil {
		return removed.Paths, err
	}
	data, _ := os.ReadFile(settings)
	if token == "" || !bytes.Contains(data, []byte("/"+token)) {
		return removed.Paths, nil
	}
	doc := map[string]any{}
	if err := json.Unmarshal(data, &doc); err != nil {
		return removed.Paths, fmt.Errorf("%s does not parse as JSON, so terma leaves it alone: %w", settings, err)
	}
	tel, _ := doc["telemetry"].(map[string]any)
	if ep, _ := tel["otlpEndpoint"].(string); !strings.HasSuffix(ep, "/"+token) {
		return removed.Paths, nil
	}
	for _, k := range relayTelemetryKeys {
		delete(tel, k)
	}
	if len(tel) == 0 {
		delete(doc, "telemetry")
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return removed.Paths, err
	}
	writeSettings, _, err := config.ResolveWritePath(settings)
	if err != nil {
		return removed.Paths, err
	}
	if err := config.WriteExternalFile(settings, writeSettings, append(out, '\n'), 0o600); err != nil {
		return removed.Paths, err
	}
	return append(removed.Paths, settings), nil
}

func shellQuoteArgs(args []string) string {
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(quoted, " ")
}
