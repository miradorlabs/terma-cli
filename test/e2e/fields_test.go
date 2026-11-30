package e2e

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sync/atomic"
	"testing"
	"time"
)

func TestClaudeInteractiveFields(t *testing.T) {
	forEachClaude(t, func(t *testing.T, b Binary, _ bool) {
		track(t)
		TakesCensus(t, b)
		const key = "synthetic-telemetry-key"
		t.Setenv("ANTHROPIC_API_KEY", key)
		sb := New(t, Isolated, WithClaude(b))
		state := map[string]any{}
		raw, _ := os.ReadFile(filepath.Join(sb.ClaudeConfig, ".claude.json"))
		_ = json.Unmarshal(raw, &state)
		state["customApiKeyResponses"] = map[string]any{"approved": []string{key[len(key)-20:]}, "rejected": []string{}}
		raw, _ = json.MarshalIndent(state, "", "  ")
		sb.writeAbs(filepath.Join(sb.ClaudeConfig, ".claude.json"), string(raw))
		var calls atomic.Int32
		provider := httptest.NewServer(claudeScriptedProvider(&calls, []map[string]any{{"name": "Bash", "input": map[string]any{"command": "printf ok"}}}))
		defer provider.Close()
		sb.ClaudeBaseURL = provider.URL
		run := sb.ClaudeInteractive(RouteAPIKey, "turn one", regexp.MustCompile(`TERMA_TELEMETRY_REPLY`), "--tools", "Bash", "--allowedTools", "Bash")
		time.Sleep(6 * time.Second)
		ObserveFields(b, sb.Receiver.Requests())
		changed := false
		for _, r := range sb.Receiver.Logs() {
			if r.Attrs["event.name"] != "permission_mode_changed" || r.Attrs["session.id"] != run.SessionID {
				continue
			}
			changed = true
			for _, k := range []string{"from_mode", "to_mode", "trigger"} {
				if r.Attrs[k] == "" {
					t.Errorf("permission_mode_changed without %s: %v", k, r.Attrs)
				}
			}
		}
		if !changed {
			Note(t.Name(), "no permission_mode_changed this session")
		}
	})
}
