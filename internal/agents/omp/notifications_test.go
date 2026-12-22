package omp

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

var ompNotify = Agent{}.Events()["omp-notify"]

func ompPromptEnv(t *testing.T, notify bool) (hookrun.Env, string, *bytes.Buffer) {
	t.Helper()
	now := time.Now().UTC()
	root, stateDir := hookruntest.InitRepo(t), t.TempDir()
	st := hookruntest.NotifyingState(t, stateDir, root, now)
	out := &bytes.Buffer{}
	return hookrun.Env{StateDir: stateDir, Cwd: t.TempDir(), Account: hookruntest.NotifyAccount, Routing: hookrun.NewRouting("default", &st), Getenv: hookruntest.Getenv(notify), Now: now, Stdout: out}, root, out
}

func sendOmpNotify(t *testing.T, env hookrun.Env, root string) {
	t.Helper()
	payload, _ := json.Marshal(map[string]string{"session_id": "sess-1", "cwd": root})
	env.Stdin = bytes.NewReader(payload)
	if err := ompNotify(context.Background(), env); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyOmpPromptLeavesFeedbackForTheUpdatedExtension(t *testing.T) {
	env, root, out := ompPromptEnv(t, true)
	hookruntest.SeedInbox(t, env.StateDir, "omp", "sess-1", env.Account, env.Now)
	payload, _ := json.Marshal(map[string]string{"session_id": "sess-1", "cwd": root})
	env.Stdin = bytes.NewReader(payload)
	if err := (Agent{}).Events()["omp-prompt"](t.Context(), env); err != nil || out.Len() != 0 {
		t.Fatalf("legacy prompt: %v, %q", err, out)
	}
	sendOmpNotify(t, env, root)
	if !strings.Contains(out.String(), "Session score 71") || !strings.Contains(out.String(), "[ASK add_rule]") {
		t.Errorf("updated extension lost feedback: %q", out)
	}
}

func TestOmpPromptShowsNotificationsOnce(t *testing.T) {
	env, root, out := ompPromptEnv(t, true)
	hookruntest.SeedInbox(t, env.StateDir, "omp", "sess-1", env.Account, env.Now)
	sendOmpNotify(t, env, root)
	got := out.String()
	intro := notifications.Intro(notifications.InstructionFiles, notifications.AskWithTool("ask"))
	if !strings.HasPrefix(got, intro+"\n\n<terma_data>\nTerma items:\n") || !strings.Contains(got, "with the ask tool") || strings.Contains(got, "AskUserQuestion") ||
		!strings.Contains(got, "- [SCORE] Session score 71 (was 55): State the goal first\n- [ASK add_rule] Run the tests: run go test before finishing | Proposed change: Add a rule to run go test before finishing") {
		t.Errorf("stdout = %q", got)
	}
	if json.Valid(out.Bytes()) {
		t.Errorf("printed JSON, want plain text: %q", got)
	}
	out.Reset()
	sendOmpNotify(t, env, root)
	if out.Len() != 0 {
		t.Errorf("printed again: %q", out.String())
	}
}

func TestOmpPromptPrintsNothingWithoutNotifications(t *testing.T) {
	for _, c := range []struct {
		name   string
		notify bool
		seed   string
	}{
		{"empty inbox", true, ""},
		{"another account's inbox", true, "2222222222222222"},
		{"muted by TERMA_NOTIFICATIONS", false, hookruntest.NotifyAccount},
	} {
		t.Run(c.name, func(t *testing.T) {
			env, root, out := ompPromptEnv(t, c.notify)
			if c.seed != "" {
				hookruntest.SeedInbox(t, env.StateDir, "omp", "sess-1", c.seed, env.Now)
			}
			sendOmpNotify(t, env, root)
			sendOmpNotify(t, env, root)
			if out.Len() != 0 {
				t.Errorf("printed %q", out.String())
			}
		})
	}
}

func TestExtensionInjectsPromptNotifications(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	if out, err := exec.Command(node, "-p", "process.features.typescript").Output(); err != nil || !slices.Contains([]string{"strip", "transform"}, strings.TrimSpace(string(out))) {
		t.Skip("node does not run TypeScript")
	}
	for name, c := range map[string]struct {
		body string
		want string
	}{
		"notifications":   {"printf '  Terma items:\\n- [TIP] T: b\\n'", `{"message":{"customType":"terma","content":"Terma items:\n- [TIP] T: b","display":false}}`},
		"nothing printed": {"true", "undefined"},
		"hook failed":     {"echo partial; exit 1", "undefined"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			calls := filepath.Join(dir, "calls")
			hook := filepath.Join(dir, "hook.sh")
			script := "#!/bin/sh\necho \"$1 $(cat)\" >> " + calls + "\n[ \"$1\" = omp-notify ] || exit 0\n" + c.body + "\n"
			if err := os.WriteFile(hook, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			ext := filepath.Join(dir, "terma-ext.ts")
			if _, err := writeExtension(ext, []string{hook}, relayConfig().Endpoint); err != nil {
				t.Fatal(err)
			}
			drive := `const mod = await import(process.argv[1]); const h = {}; await mod.default({ on: (n, fn) => { h[n] = fn } })
const ctx = { agent: { kind: "main" }, cwd: "/work", sessionManager: { getSessionId: () => "s1" } }
const r = await h.before_agent_start({ prompt: "/skill:lint go" }, ctx)
console.log(r === undefined ? "undefined" : JSON.stringify(r))`
			out, err := exec.Command(node, "--input-type=module", "-e", drive, ext).CombinedOutput()
			if err != nil {
				t.Fatalf("node: %v\n%s", err, out)
			}
			if got := strings.TrimSpace(string(out)); got != c.want {
				t.Errorf("before_agent_start returned %s, want %s", got, c.want)
			}
			deadline := time.Now().Add(5 * time.Second)
			for !strings.Contains(read(t, calls), "omp-skill") && time.Now().Before(deadline) {
				time.Sleep(20 * time.Millisecond)
			}
			if got := read(t, calls); !strings.Contains(got, `omp-notify {"session_id":"s1","cwd":"/work","prompt":"/skill:lint go"}`) || !strings.Contains(got, "omp-skill") {
				t.Errorf("hook calls = %q, want the prompt and the fire-and-forget skill", got)
			}
		})
	}
}
