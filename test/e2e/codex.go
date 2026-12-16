package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type CodexCreds struct {
	APIKey   string
	AuthFile string
}

func CodexCredentials() CodexCreds {
	c := CodexCreds{APIKey: os.Getenv("OPENAI_API_KEY"), AuthFile: os.Getenv("TERMA_E2E_CODEX_AUTH")}
	if c.AuthFile == "" && os.Getenv("TERMA_E2E_REAL_LOGIN") == "1" {
		home, _ := os.UserHomeDir()
		if p := filepath.Join(home, ".codex", "auth.json"); fileExists(p) {
			c.AuthFile = p
		}
	}
	return c
}

func tomlQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

type CodexRun struct {
	ThreadID string
	Route    Route
	Events   []map[string]any
	Stdout   string
	Stderr   string
}

func (sb *Sandbox) codexEnv(route Route) []string {
	env := append(append(sb.baseEnv(), sb.termaConfigEnv()...), "CODEX_HOME="+sb.CodexHome)
	if route == RouteAPIKey {
		env = append(env, "OPENAI_API_KEY="+CodexCredentials().APIKey)
	}
	return env
}

func (sb *Sandbox) prepareCodex(route Route) {
	t := sb.T
	t.Helper()
	if !sb.codexTrusted[sb.workDir()] {
		if sb.codexTrusted == nil {
			sb.codexTrusted = map[string]bool{}
		}
		sb.codexTrusted[sb.workDir()] = true
		cfg := filepath.Join(sb.CodexHome, "config.toml")
		trust := "[projects." + tomlQuote(sb.workDir()) + "]\ntrust_level = \"trusted\"\n"
		existing, _ := os.ReadFile(cfg)
		if err := os.WriteFile(cfg, append(existing, []byte("\n"+trust)...), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if !sb.cleanRoom {
		sb.directCodex()
	}
	if route == RouteAPIKey {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, sb.Codex.Path, "login", "--with-api-key", "-c", `cli_auth_credentials_store="file"`, "-c", "features.plugins=false", "-c", "features.remote_plugin=false")
		cmd.Dir = sb.Repo
		cmd.Env = sb.codexEnv(route)
		cmd.Stdin = strings.NewReader(CodexCredentials().APIKey + "\n")
		if err := cmd.Run(); err != nil {
			t.Fatalf("codex API-key login in scratch profile: %v", err)
		}
	}
	if route == RouteSubscription {
		src := CodexCredentials().AuthFile
		if src == "" {
			t.Fatal("no Codex login to copy")
		}
		data, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sb.CodexHome, "auth.json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func (sb *Sandbox) directCodex() {
	t := sb.T
	t.Helper()
	if sb.codexDirect || sb.relayed {
		return
	}
	sb.codexDirect = true
	exporter := func(signal string) string {
		return "{ otlp-http = { endpoint = " + tomlQuote(sb.Receiver.URL()+"/v1/"+signal) +
			", headers = { Authorization = " + tomlQuote("Bearer "+liveKey) + " }, protocol = \"binary\" } }"
	}
	otel := "[otel]\nexporter = " + exporter("logs") + "\nlog_user_prompt = true\nmetrics_exporter = " + exporter("metrics") +
		"\nspan_attributes = { \"mirador.project.id\" = " + tomlQuote(sb.ProjectID) + " }\ntrace_exporter = " + exporter("traces") + "\n"
	cfg := filepath.Join(sb.CodexHome, "config.toml")
	existing, _ := os.ReadFile(cfg)
	if err := os.WriteFile(cfg, []byte(withoutTable(string(existing), "[otel]")+"\n"+otel), 0o600); err != nil {
		t.Fatal(err)
	}
}

func withoutTable(config, header string) string {
	var out []string
	dropping := false
	for line := range strings.Lines(config) {
		if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "[") {
			dropping = trimmed == header
		}
		if !dropping {
			out = append(out, line)
		}
	}
	return strings.Join(out, "")
}

func (sb *Sandbox) withdrawCodexHookTrust() {
	t := sb.T
	t.Helper()
	cfg := filepath.Join(sb.CodexHome, "config.toml")
	data, err := os.ReadFile(cfg)
	if err != nil {
		return
	}
	hooks := []string{filepath.Join(sb.CodexHome, "hooks.json") + ":"}
	var out []string
	dropping, dropped := false, 0
	for line := range strings.Lines(string(data)) {
		if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "[") {
			dropping = false
			if q, ok := strings.CutPrefix(trimmed, "[hooks.state."); ok {
				key, _ := strconv.Unquote(strings.TrimSuffix(q, "]"))
				for _, h := range hooks {
					dropping = dropping || strings.HasPrefix(key, h)
				}
				if dropping {
					dropped++
				}
			}
		}
		if !dropping {
			out = append(out, line)
		}
	}
	sb.codexTrustWithdrawn += dropped
	if err := os.WriteFile(cfg, []byte(strings.Join(out, "")), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (sb *Sandbox) CodexExec(route Route, prompt string, extra ...string) *CodexRun {
	t := sb.T
	t.Helper()
	sb.prepareCodex(route)
	if sb.CodexHooksUntrusted {
		sb.withdrawCodexHookTrust()
	}
	args := []string{"exec", "--json", "--skip-git-repo-check"}
	if !sb.CodexHooksUntrusted {
		args = append(args, "--dangerously-bypass-hook-trust")
	}
	args = append(append(args,
		"-C", sb.workDir(), "-c", `cli_auth_credentials_store="file"`,
		"-c", "features.plugins=false", "-c", "features.remote_plugin=false",
		"-c", `model_reasoning_effort="low"`), extra...)
	args = append(args, prompt)
	cmd := exec.Command(sb.Codex.Path, args...)
	cmd.Dir = sb.workDir()
	cmd.Env = sb.codexEnv(route)
	if filter := os.Getenv("TERMA_E2E_CODEX_RUST_LOG"); filter != "" {
		cmd.Env = append(cmd.Env, "RUST_LOG="+filter)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.Stdin = nil
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		blockChecks(t, "The test could not start Codex")
		t.Fatalf("start codex: %v", err)
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			checkFailure(t, "Codex exited with an error during the test turn")
			t.Fatalf("codex exec: %v\n%s\n%s", err, stdout.String(), stderr.String())
		}
	case <-time.After(scenarioTimeout):
		_ = cmd.Process.Kill()
		checkFailure(t, "Codex did not finish the test turn before the timeout")
		t.Fatalf("codex exec did not finish in %v\n%s\n%s", scenarioTimeout, stdout.String(), stderr.String())
	}
	run := &CodexRun{Route: route, Stdout: stdout.String(), Stderr: stderr.String()}
	if os.Getenv("TERMA_E2E_CODEX_RUST_LOG") != "" {
		t.Logf("Codex diagnostics:\n%s", run.Stderr)
	}
	sc := bufio.NewScanner(strings.NewReader(run.Stdout))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var ev map[string]any
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		run.Events = append(run.Events, ev)
		if ev["type"] == "thread.started" {
			run.ThreadID, _ = ev["thread_id"].(string)
		}
	}
	if run.ThreadID == "" {
		checkFailure(t, "Codex did not report starting a thread")
		t.Fatalf("codex exec printed no thread.started:\n%s\n%s", run.Stdout, run.Stderr)
	}
	return run
}

func (sb *Sandbox) CodexLogs(threadID string, timeout time.Duration) (starts, completed []LogRecord) {
	all := sb.Receiver.WaitLogs(timeout, func(l LogRecord) bool {
		_, input := l.Attrs["input_token_count"]
		_, output := l.Attrs["output_token_count"]
		_, cached := l.Attrs["cached_token_count"]
		_, timing := l.Attrs["duration_ms"]
		return (!timing || input || output || cached) && l.Attrs["conversation.id"] == threadID && l.Attrs["event.name"] == "codex.sse_event" && l.Attrs["event.kind"] == "response.completed"
	})
	completed = all
	for _, l := range sb.Receiver.Logs() {
		if l.Attrs["conversation.id"] == threadID && l.Attrs["event.name"] == "codex.conversation_starts" {
			starts = append(starts, l)
		}
	}
	return starts, completed
}

func fixtureCodexArgs(url string) []string {
	return []string{"-c", `model_provider="telemetry_fixture"`, "-c", `model_providers.telemetry_fixture.name="Telemetry fixture"`, "-c", "model_providers.telemetry_fixture.base_url=" + tomlQuote(url), "-c", `model_providers.telemetry_fixture.wire_api="responses"`, "-c", `model_providers.telemetry_fixture.requires_openai_auth=false`, "-s", "workspace-write"}
}
