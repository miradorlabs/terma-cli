package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestClaudePromptHookPrintsAnInboxOnceOffline(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go not installed")
	}
	binary := filepath.Join(t.TempDir(), "terma")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	build := exec.CommandContext(ctx, "go", "build", "-o", binary, "./cmd/terma")
	build.Dir = "../.."
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build CLI: %v\n%s", err, out)
	}
	t.Setenv("TERMA_E2E", "1")
	t.Setenv("TERMA_E2E_BINARY", binary)
	t.Setenv("TERMA_ENV", "dev")
	sb := New(t, Isolated)
	const session = "e2e-notify-session"
	prompt := func(text string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, sb.Terma, "hook", "user-prompt-submit")
		cmd.Dir, cmd.Env = sb.Repo, sb.termaEnv()
		payload, _ := json.Marshal(map[string]string{"session_id": session, "cwd": sb.Repo, "hook_event_name": "UserPromptSubmit", "prompt": text})
		cmd.Stdin = bytes.NewReader(payload)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("terma hook user-prompt-submit: %v\n%s", err, out)
		}
		return string(out)
	}
	dir := filepath.Join(sb.TermaConfig, "notifications")
	if out := prompt("hi"); out != "" {
		t.Fatalf("a prompt before opting in printed %q", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "claude~"+session+".sub.json")); !os.IsNotExist(err) {
		t.Fatalf("the prompt hook subscribed the session before opting in: %v", err)
	}
	if out := prompt("terma on"); !strings.Contains(out, `"decision":"block"`) || !strings.Contains(out, "Terma notifications are on (experimental)") {
		t.Fatalf("terma on printed %q", out)
	}
	if out := prompt("hi"); out != "" {
		t.Fatalf("the first prompt printed %q before any inbox", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "claude~"+session+".sub.json")); err != nil {
		t.Fatalf("the prompt hook did not subscribe the session: %v", err)
	}
	at := time.Now().UTC().Add(2 * time.Second).Format(time.RFC3339)
	inbox, _ := json.Marshal(map[string]any{"account": sb.profileLane("default"), "project": sb.ProjectID, "notifications": []map[string]any{
		{"id": "run-score", "type": "session_score", "created_at": at, "harness": "claude", "session_id": session,
			"session_score": map[string]any{"score": 74, "do_next": "Name the file to change", "previous_score": 60}},
		{"id": "run-cards", "type": "session_insights", "created_at": at, "harness": "claude", "session_id": session,
			"session_insights": map[string]any{"cards": []map[string]any{{"id": "c1", "title": "Run the tests", "recommendation": "run them before finishing", "remediation": "Add a rule to run the tests", "remediation_for": "agent", "action_type": "add_rule"}}}},
	}})
	shown, err := filepath.Glob(filepath.Join(dir, "claude~"+session+"~*.shown.json"))
	if err != nil || len(shown) != 1 {
		t.Fatalf("shown files = %v, %v", shown, err)
	}
	if err := os.WriteFile(strings.TrimSuffix(shown[0], ".shown.json")+".inbox.json", inbox, 0o600); err != nil {
		t.Fatal(err)
	}
	credsPath := filepath.Join(sb.TermaConfig, "user-credentials.json")
	original, err := os.ReadFile(credsPath)
	if err != nil {
		t.Fatal(err)
	}
	var creds map[string]map[string]any
	if err := json.Unmarshal(original, &creds); err != nil {
		t.Fatal(err)
	}
	creds["default"]["retired_at"] = time.Now().UTC()
	retired, _ := json.Marshal(creds)
	sb.writeAbs(credsPath, string(retired))
	sub := filepath.Join(dir, "claude~"+session+".sub.json")
	if err := os.Remove(sub); err != nil {
		t.Fatal(err)
	}
	if out := prompt("hi"); out != "" {
		t.Fatalf("retired sign-in received cached feedback: %q", out)
	}
	if _, err := os.Stat(sub); !os.IsNotExist(err) {
		t.Fatalf("retired sign-in renewed its subscription: %v", err)
	}
	sb.writeAbs(credsPath, string(original))
	var got struct {
		HookSpecificOutput struct {
			HookEventName     string `json:"hookEventName"`
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	out := prompt("hi")
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("%v: %q", err, out)
	}
	c := got.HookSpecificOutput.AdditionalContext
	if got.HookSpecificOutput.HookEventName != "UserPromptSubmit" || !strings.Contains(c, "### **∴ Terma**") ||
		!strings.Contains(c, "- [SCORE] Session score 74 (was 60): Name the file to change") ||
		!strings.Contains(c, "- [ASK add_rule] Run the tests: run them before finishing | Proposed change: Add a rule to run the tests") || !strings.Contains(c, "AskUserQuestion") ||
		strings.Contains(out, "systemMessage") {
		t.Errorf("printed %s", out)
	}
	if again := prompt("hi"); again != "" {
		t.Errorf("the next prompt printed the same notifications again: %q", again)
	}
}
