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
	if err := os.Remove(filepath.Join(dir, "enabled")); err != nil {
		t.Fatalf("setup did not turn the coach on: %v", err)
	}
	if out := prompt("hi"); out != "" {
		t.Fatalf("a prompt before opting in printed %q", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "claude~"+session+".sub.json")); !os.IsNotExist(err) {
		t.Fatalf("the prompt hook subscribed the session before opting in: %v", err)
	}
	if out := prompt("terma coach on"); strings.Contains(out, `"decision"`) || !strings.Contains(out, `"additionalContext"`) || !strings.Contains(out, "Terma coach is on (experimental)") || !strings.Contains(out, "No coach guide has been downloaded yet") {
		t.Fatalf("terma coach on printed %q", out)
	}
	if out := prompt("hi"); out != "" {
		t.Fatalf("a prompt with no guide downloaded printed %q", out)
	}
	if out := sb.terma(sb.Repo, "coach", "guide"); out != "no coach guide downloaded yet\n" {
		t.Fatalf("terma coach guide = %q", out)
	}
	guide, err := filepath.Abs("../../internal/coach/testdata/coach.md")
	if err != nil {
		t.Fatal(err)
	}
	sb.terma(sb.Repo, "coach", "guide", "use", guide)
	if out := prompt("hi"); !strings.Contains(out, "Terma coach v10") || strings.Contains(out, "replaces the earlier") || strings.Contains(out, "### **:: Terma**") {
		t.Fatalf("the first prompt with a guide printed %q, want only the coach guide", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "claude~"+session+".sub.json")); !os.IsNotExist(err) {
		t.Fatalf("the prompt hook subscribed to server notifications, which this build keeps off: %v", err)
	}
	if again := prompt("hi"); again != "" {
		t.Fatalf("the guide was resent on a later prompt: %q", again)
	}
	changed := filepath.Join(t.TempDir(), "coach.md")
	if err := os.WriteFile(changed, []byte("<!-- terma-coach version: 10 -->\n<!-- section: core -->\nChanged guide.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sb.terma(sb.Repo, "coach", "guide", "use", changed)
	if out := prompt("hi"); !strings.Contains(out, "This replaces the earlier Terma coach text in this session.") || !strings.Contains(out, "Changed guide.") {
		t.Fatalf("the prompt after the guide changed printed %q", out)
	}
	if again := prompt("hi"); again != "" {
		t.Fatalf("the changed guide was resent on a later prompt: %q", again)
	}
	if out := prompt("terma coach off"); strings.Contains(out, `"decision"`) || !strings.Contains(out, `"additionalContext"`) || !strings.Contains(out, "Terma coach is off") {
		t.Fatalf("terma coach off printed %q", out)
	}
	if out := prompt("fix the flaky upload retry test please"); out != "" {
		t.Fatalf("a prompt after terma coach off printed %q", out)
	}
}
