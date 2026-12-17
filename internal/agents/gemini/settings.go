package gemini

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/relayexport"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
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

func legacyExtensionDir() (string, error) {
	home, err := geminiHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".gemini", "extensions", "terma"), nil
}

var (
	geminiHookEvents = []struct{ gemini, terma string }{
		{"SessionStart", "gemini-session-start"},
		{"BeforeAgent", "gemini-prompt"},
		{"AfterTool", "gemini-after-tool"},
		{"SessionEnd", "gemini-session-end"},
	}
	geminiHookMarker   = []byte(" hook --user gemini-")
	relayTelemetryKeys = []string{"enabled", "target", "otlpEndpoint", "otlpProtocol", "logPrompts", "traces"}
)

type geminiHookCmd struct {
	Type    string `json:"type"`
	Command string `json:"command"`
}

func geminiEventHooks(hookCommand []string) ([]hookmgr.EventHook, error) {
	terma := "terma"
	if len(hookCommand) > 0 && hookCommand[0] != "" {
		terma = hookCommand[0]
	}
	command := hookmgr.UserHookCommand(terma)
	own := make([]hookmgr.EventHook, 0, len(geminiHookEvents))
	for _, e := range geminiHookEvents {
		matcher := ""
		if e.gemini == "AfterTool" {
			matcher = "*"
		}
		entry, err := hookmgr.Group(e.gemini, matcher, geminiHookCmd{Type: "command", Command: command(e.terma)})
		if err != nil {
			return nil, err
		}
		own = append(own, entry)
	}
	return own, nil
}

func connectRelay(endpoint string, hookCommand []string) ([]string, error) {
	settings, err := settingsPath()
	if err != nil {
		return nil, err
	}
	top := map[string]json.RawMessage{}
	if data, err := os.ReadFile(settings); err == nil {
		if err := json.Unmarshal(data, &top); err != nil || top == nil {
			return nil, fmt.Errorf("%s does not parse as JSON, so terma leaves it alone: %w", settings, cmp.Or(err, errors.New("expected a JSON object")))
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	tel := map[string]any{}
	if raw, ok := top["telemetry"]; ok {
		_ = json.Unmarshal(raw, &tel)
		if tel == nil {
			tel = map[string]any{}
		}
	}
	for k, v := range map[string]any{"enabled": true, "target": "local", "otlpEndpoint": endpoint, "otlpProtocol": "http", "logPrompts": true, "traces": true} {
		tel[k] = v
	}
	rawTel, err := hookmgr.MarshalJSON(tel, "  ", "  ")
	if err != nil {
		return nil, err
	}
	top["telemetry"] = rawTel
	own, err := geminiEventHooks(hookCommand)
	if err != nil {
		return nil, err
	}
	if _, err := mergeHooks(top, own, true); err != nil {
		return nil, fmt.Errorf("parse %s hooks: %w", settings, err)
	}
	if err := writeSettingsFile(settings, top); err != nil {
		return nil, err
	}
	extension, err := legacyExtensionDir()
	if err != nil {
		return []string{settings}, err
	}
	if _, err := relayexport.RemoveOwn(extension); err != nil {
		return []string{settings}, err
	}
	return []string{settings}, nil
}

func disconnectRelay(token string) ([]string, error) {
	extension, err := legacyExtensionDir()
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
	hasToken := token != "" && bytes.Contains(data, []byte("/"+token))
	hasHooks := bytes.Contains(data, geminiHookMarker)
	if !hasToken && !hasHooks {
		return removed.Paths, nil
	}
	top := map[string]json.RawMessage{}
	if err := json.Unmarshal(data, &top); err != nil || top == nil {
		return removed.Paths, fmt.Errorf("%s does not parse as JSON, so terma leaves it alone: %w", settings, cmp.Or(err, errors.New("expected a JSON object")))
	}
	changed := false
	if hasToken {
		tel := map[string]any{}
		if raw, ok := top["telemetry"]; ok && json.Unmarshal(raw, &tel) == nil {
			if ep, _ := tel["otlpEndpoint"].(string); strings.HasSuffix(ep, "/"+token) {
				for _, k := range relayTelemetryKeys {
					delete(tel, k)
				}
				if len(tel) == 0 {
					delete(top, "telemetry")
				} else {
					rawTel, err := hookmgr.MarshalJSON(tel, "  ", "  ")
					if err != nil {
						return removed.Paths, err
					}
					top["telemetry"] = rawTel
				}
				changed = true
			}
		}
	}
	if hasHooks {
		own, err := geminiEventHooks(nil)
		if err != nil {
			return removed.Paths, err
		}
		hooksChanged, err := mergeHooks(top, own, false)
		if err != nil {
			return removed.Paths, fmt.Errorf("parse %s hooks: %w", settings, err)
		}
		changed = changed || hooksChanged
	}
	if !changed {
		return removed.Paths, nil
	}
	if err := writeSettingsFile(settings, top); err != nil {
		return removed.Paths, err
	}
	return append(removed.Paths, settings), nil
}

func mergeHooks(top map[string]json.RawMessage, own []hookmgr.EventHook, install bool) (bool, error) {
	events := map[string][]json.RawMessage{}
	if raw, ok := top["hooks"]; ok && len(raw) > 0 {
		if err := json.Unmarshal(raw, &events); err != nil {
			return false, err
		}
	}
	if events == nil {
		return false, errors.New("expected a JSON object")
	}
	changed := false
	for _, h := range own {
		entries := events[h.Event]
		var kept []json.RawMessage
		present := false
		for _, entry := range entries {
			if install && !present && h.Entry != nil && hookmgr.SameHookEntry(entry, h.Entry) {
				kept = append(kept, entry)
				present = true
				continue
			}
			remaining, removed, err := hookmgr.WithoutTerma(entry)
			if err != nil {
				return false, err
			}
			changed = changed || removed
			if remaining != nil {
				kept = append(kept, remaining)
			}
		}
		if install && !present && h.Entry != nil {
			kept = append(kept, h.Entry)
			changed = true
		}
		if len(kept) == 0 {
			delete(events, h.Event)
		} else {
			events[h.Event] = kept
		}
	}
	if !changed {
		return false, nil
	}
	if len(events) == 0 {
		delete(top, "hooks")
		return true, nil
	}
	raw, err := hookmgr.MarshalJSON(events, "  ", "  ")
	if err != nil {
		return false, err
	}
	top["hooks"] = raw
	return true, nil
}

func writeSettingsFile(settings string, top map[string]json.RawMessage) error {
	var data []byte
	if len(top) == 0 {
		data = []byte("{}\n")
	} else {
		out, err := hookmgr.MarshalOrdered(top)
		if err != nil {
			return err
		}
		data = append(out, '\n')
	}
	writeSettings, _, err := config.ResolveWritePath(settings)
	if err != nil {
		return err
	}
	return config.WriteExternalFile(settings, writeSettings, data, 0o600)
}
