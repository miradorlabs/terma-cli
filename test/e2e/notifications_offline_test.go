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

func TestClaudePromptHookCoachesOfflineWithoutServerNotes(t *testing.T) {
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
	if out := prompt("terma coach on"); strings.Contains(out, `"decision"`) || !strings.Contains(out, `"additionalContext"`) || !strings.Contains(out, "Terma coach is on (experimental)") {
		t.Fatalf("terma coach on printed %q", out)
	}
	if out := prompt("hi"); out != "" {
		t.Fatalf("a prompt without a guide printed %q", out)
	}
	guide, err := filepath.Abs("../../internal/coach/testdata/coach.md")
	if err != nil {
		t.Fatal(err)
	}
	sb.terma(sb.Repo, "coach", "guide", "use", guide)
	if out := prompt("hi"); !strings.Contains(out, "Terma coach v") || strings.Contains(out, "### **:: Terma**") {
		t.Fatalf("the first prompt with an override printed %q, want only the coach rules", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "claude~"+session+".sub.json")); !os.IsNotExist(err) {
		t.Fatalf("the prompt hook subscribed to server notifications, which this build keeps off: %v", err)
	}
	if again := prompt("hi"); !strings.Contains(again, "Terma coach: still on") || strings.Contains(again, "Terma coach v") || strings.Contains(again, "### **:: Terma**") {
		t.Fatalf("at the default Guide me level the next prompt did not send only the one-line refresh: %q", again)
	}
	if out := prompt("terma coach off"); strings.Contains(out, `"decision"`) || !strings.Contains(out, `"additionalContext"`) || !strings.Contains(out, "Terma coach is off") {
		t.Fatalf("terma coach off printed %q", out)
	}
	if out := prompt("fix the flaky upload retry test please"); out != "" {
		t.Fatalf("a prompt after terma coach off printed %q", out)
	}
}
