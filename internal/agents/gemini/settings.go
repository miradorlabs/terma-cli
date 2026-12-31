package gemini

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/relayexport"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

// geminiHome is where Gemini keeps .gemini: GEMINI_CLI_HOME, else the home directory.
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
	{"SessionEnd", "gemini-session-end"},
}

// connectRelay points Gemini's exporter at endpoint and writes terma's extension. The
// settings file has no headers setting, so the relay's token rides the endpoint path:
// OTEL_EXPORTER_OTLP_HEADERS would reach everything Gemini runs.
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
	// The relay withholds content per project, so the exporter sends it all.
	maps.Copy(tel, relayTelemetry)
	tel["otlpEndpoint"] = endpoint
	doc["telemetry"] = tel
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return "", "", err
	}
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		return "", "", err
	}
	// The endpoint carries the relay's token: private to this user.
	if err := config.WriteFileAtomic(settings, append(data, '\n'), 0o600); err != nil {
		return "", "", err
	}

	if extension, err = extensionDir(); err != nil {
		return "", "", err
	}
	if err := os.MkdirAll(filepath.Join(extension, "hooks"), 0o700); err != nil {
		return "", "", err
	}
	if err := config.WriteFileAtomic(filepath.Join(extension, manifestFile), extensionManifest(), 0o600); err != nil {
		return "", "", err
	}
	return settings, extension, config.WriteFileAtomic(filepath.Join(extension, hooksFile), extensionHooks(shellQuoteArgs(hookCommand)), 0o600)
}

const manifestFile, hooksFile = "gemini-extension.json", "hooks/hooks.json"

func extensionManifest() []byte {
	manifest, _ := json.MarshalIndent(map[string]any{"name": "terma", "version": "1.0.0"}, "", "  ")
	return append(manifest, '\n')
}

// extensionHooks are the extension's hooks, which run the shell command line command.
func extensionHooks(command string) []byte {
	hooks := map[string]any{}
	for _, e := range geminiHookEvents {
		entry := map[string]any{"hooks": []any{map[string]any{"type": "command", "command": command + " " + e.terma}}}
		if e.gemini == "AfterTool" {
			entry["matcher"] = "*"
		}
		hooks[e.gemini] = []any{entry}
	}
	hooksJSON, _ := json.MarshalIndent(map[string]any{"hooks": hooks}, "", "  ")
	return append(hooksJSON, '\n')
}

// isGenerated reports whether data is what terma writes to the extension's file, for hooks
// whatever terma they run.
func isGenerated(file string, data []byte) bool {
	if file == manifestFile {
		return bytes.Equal(data, extensionManifest())
	}
	var doc struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	first := geminiHookEvents[0]
	if json.Unmarshal(data, &doc) != nil || len(doc.Hooks[first.gemini]) != 1 || len(doc.Hooks[first.gemini][0].Hooks) != 1 {
		return false
	}
	command, ok := strings.CutSuffix(doc.Hooks[first.gemini][0].Hooks[0].Command, " "+first.terma)
	return ok && bytes.Equal(data, extensionHooks(command))
}

// relayTelemetry are the telemetry settings connectRelay writes beside the endpoint.
var relayTelemetry = map[string]any{"enabled": true, "target": "local", "otlpProtocol": "http", "logPrompts": true, "traces": true}

// disconnectRelay removes terma's extension and the telemetry settings, when those settings
// send to the relay with token: the extension itself names no relay.
func disconnectRelay(token string) (agents.RelayResult, error) {
	none := agents.RelayResult{}
	extension, err := extensionDir()
	if err != nil {
		return none, err
	}
	settings, err := settingsPath()
	if err != nil {
		return none, err
	}
	data, err := os.ReadFile(settings)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return none, err
	}
	// Only settings holding the token are terma's to parse: the developer's own may not be JSON.
	doc := map[string]any{}
	if relayexport.HoldsToken(data, token) {
		if err := json.Unmarshal(data, &doc); err != nil {
			return none, fmt.Errorf("%s does not parse as JSON, so terma leaves it alone: %w", settings, err)
		}
	}
	tel, _ := doc["telemetry"].(map[string]any)
	if ep, _ := tel["otlpEndpoint"].(string); !relayexport.HoldsToken([]byte(ep), token) {
		if _, err := os.Lstat(extension); err == nil {
			return relayexport.Leave(extension, "delete it, and take telemetry out of "+output.TildePath(settings)), nil
		}
		return none, nil
	}
	// Gemini's earlier values were not kept, so terma's go, but not one changed since.
	delete(tel, "otlpEndpoint")
	for k, v := range relayTelemetry {
		if tel[k] == v {
			delete(tel, k)
		}
	}
	if len(tel) == 0 {
		delete(doc, "telemetry")
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return none, err
	}
	// The extension first: the settings are what shows it is terma's, should this run again.
	result, err := relayexport.RemoveGenerated(extension, isGenerated, hooksFile, manifestFile)
	if err != nil {
		return none, err
	}
	// Often a dotfiles link: written through, which keeps it.
	writePath, _, err := config.ResolveWritePath(settings)
	if err != nil {
		return none, err
	}
	result.Paths = append(result.Paths, settings)
	return result, config.WriteFileAtomic(writePath, append(out, '\n'), 0o600)
}

// shellQuoteArgs renders args as one POSIX shell command line, as Gemini runs hooks.
func shellQuoteArgs(args []string) string {
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(quoted, " ")
}
