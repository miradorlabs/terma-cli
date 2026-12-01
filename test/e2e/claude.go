package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

type ClaudeCreds struct {
	OAuthToken string
	APIKey     string
}

func ClaudeCredentials() ClaudeCreds {
	return ClaudeCreds{OAuthToken: os.Getenv("CLAUDE_CODE_OAUTH_TOKEN"), APIKey: os.Getenv("ANTHROPIC_API_KEY")}
}

type Route string

const (
	RouteSubscription Route = "subscription"
	RouteAPIKey       Route = "api_key"
)

type ClaudeRun struct {
	SessionID string
	Route     Route
	Term      *Terminal
	Text      string
	Raw       string
}

var (
	promptRE    = regexp.MustCompile(`(?m)^\s*❯`)
	trustRE     = regexp.MustCompile(`(?i)trust\s*this\s*folder|Do\s*you\s*trust`)
	themeRE     = regexp.MustCompile(`(?i)choose\s*the\s*text\s*style|text\s*style\s*that\s*looks\s*best`)
	loginRE     = regexp.MustCompile(`(?i)select\s*login\s*method|Paste\s*code\s*here`)
	bypassRE    = regexp.MustCompile(`(?i)bypass\s*permissions\s*mode`)
	yesSecondRE = regexp.MustCompile(`(?i)❯\s*No,?\s*exit`)
)

func (sb *Sandbox) claudeEnv(route Route) []string {
	env := append(sb.baseEnv(), sb.termaConfigEnv()...)
	creds := ClaudeCredentials()
	if sb.Mode == Isolated {
		env = append(env, "CLAUDE_CONFIG_DIR="+sb.ClaudeConfig)
		switch route {
		case RouteSubscription:
			env = append(env, "CLAUDE_CODE_OAUTH_TOKEN="+creds.OAuthToken)
		case RouteAPIKey:
			env = append(env, "ANTHROPIC_API_KEY="+creds.APIKey)
		}
	}
	if sb.ClaudeBaseURL != "" {
		env = append(env, "ANTHROPIC_BASE_URL="+sb.ClaudeBaseURL)
	}
	return env
}

func (sb *Sandbox) claudeArgs(sessionID string, extra ...string) []string {
	args := []string{"--model", "claude-haiku-4-5", "--strict-mcp-config", "--no-chrome", "--disable-slash-commands",
		"--system-prompt", "Answer briefly and do exactly what is asked.", "--session-id", sessionID}
	if sb.Mode == RealLogin {
		args = append(args, "--settings", sb.ClaudeConfig+"/settings.json", "--setting-sources", "project")
	}
	return append(args, extra...)
}

func (sb *Sandbox) ClaudeInteractive(route Route, prompt string, reply *regexp.Regexp, extra ...string) *ClaudeRun {
	return sb.ClaudeInteractiveTurns(route, []string{prompt}, []*regexp.Regexp{reply}, nil, extra...)
}

func (sb *Sandbox) ClaudeInteractiveTurns(route Route, prompts []string, replies []*regexp.Regexp, afterTurn func(int, string), extra ...string) *ClaudeRun {
	t := sb.T
	t.Helper()
	sb.directClaude()
	sessionID := uuid.NewString()
	term, err := Start(sb.Repo, sb.claudeEnv(route), 40, 120, sb.claudeLauncher(), sb.claudeArgs(sessionID, extra...)...)
	if err != nil {
		t.Fatalf("start claude: %v", err)
	}
	run := &ClaudeRun{SessionID: sessionID, Route: route, Term: term}
	t.Cleanup(func() { _ = term.Close("", 2*time.Second) })
	defer func() {
		run.Text += "\n" + term.Text()
		run.Raw = term.Raw()
	}()

	if err := claudePastDialogs(term, 90*time.Second); err != nil {
		t.Fatalf("route %s: %v", route, err)
	}
	time.Sleep(1500 * time.Millisecond)
	for turn, prompt := range prompts {
		term.Consume()
		if err := term.Type(prompt); err != nil {
			t.Fatal(err)
		}
		if _, err := term.Expect(replies[turn], 90*time.Second); err != nil {
			t.Fatalf("%v\n%s", err, tail(term.Text(), 3000))
		}
		time.Sleep(7 * time.Second)
		if afterTurn != nil {
			afterTurn(turn, sessionID)
		}
	}
	run.Text = term.Text()
	_ = term.Send("\x03")
	time.Sleep(400 * time.Millisecond)
	_ = term.Send("\x03")
	if err := term.Close("", 20*time.Second); err != nil {
		t.Logf("claude exit: %v", err)
	}
	return run
}

func claudePastDialogs(term *Terminal, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		i, err := term.ExpectAny(time.Until(deadline), loginRE, trustRE, themeRE, bypassRE, promptRE)
		if err != nil {
			return fmt.Errorf("claude never showed a prompt:\n%s", tail(term.Text(), 3000))
		}
		switch i {
		case 0:
			return fmt.Errorf("claude asked to log in: no usable credential\n%s", tail(term.Text(), 1500))
		case 1:
			time.Sleep(500 * time.Millisecond)
			if yesSecondRE.MatchString(term.TextSince()) {
				_ = term.Send("\x1b[B")
				time.Sleep(300 * time.Millisecond)
			}
			term.Consume()
			_ = term.Send("\r")
		case 2, 3:
			term.Consume()
			_ = term.Send("\r")
		case 4:
			return nil
		}
	}
}

func (sb *Sandbox) approveClaudeKey(key string) {
	sb.T.Helper()
	if len(key) < 20 {
		return
	}
	sb.editClaudeState(func(state map[string]any) {
		state["customApiKeyResponses"] = map[string]any{"approved": []string{key[len(key)-20:]}, "rejected": []string{}}
	})
}

func (sb *Sandbox) editClaudeState(edit func(state map[string]any)) {
	sb.T.Helper()
	path := filepath.Join(sb.ClaudeConfig, ".claude.json")
	state := map[string]any{}
	raw, _ := os.ReadFile(path)
	_ = json.Unmarshal(raw, &state)
	edit(state)
	raw, _ = json.MarshalIndent(state, "", "  ")
	sb.writeAbs(path, string(raw))
}

func (sb *Sandbox) ClaudeHeadless(route Route, prompt string, extra ...string) (map[string]any, string) {
	sb.T.Helper()
	return sb.ClaudeHeadlessIn(sb.workDir(), route, prompt, extra...)
}

func (sb *Sandbox) ClaudeHeadlessIn(dir string, route Route, prompt string, extra ...string) (map[string]any, string) {
	sb.T.Helper()
	return sb.ClaudeHeadlessEnv(dir, nil, route, prompt, extra...)
}

func (sb *Sandbox) ClaudeHeadlessEnv(dir string, env []string, route Route, prompt string, extra ...string) (map[string]any, string) {
	t := sb.T
	t.Helper()
	sb.directClaude()
	sessionID := uuid.NewString()
	args := append([]string{"-p", prompt, "--output-format", "json", "--max-turns", "1", "--max-budget-usd", "0.05"},
		sb.claudeArgs(sessionID, extra...)...)
	ctx, cancel := context.WithTimeout(context.Background(), scenarioTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, sb.claudeLauncher(), args...)
	cmd.Dir = dir
	cmd.Env = append(sb.claudeEnv(route), env...)
	cmd.Stdin = nil
	out, err := cmd.Output()
	if err != nil {
		var stderr string
		if ee, ok := err.(*exec.ExitError); ok {
			stderr = string(ee.Stderr)
		}
		t.Fatalf("claude -p: %v\n%s\n%s", err, out, stderr)
	}
	var result map[string]any
	if err := json.Unmarshal(out, &result); err != nil {
		t.Fatalf("claude -p output is not JSON: %v\n%s", err, out)
	}
	return result, sessionID
}

func (sb *Sandbox) APIRequests(sessionID string, timeout time.Duration) []LogRecord {
	return sb.Receiver.WaitLogs(timeout, func(l LogRecord) bool {
		return l.Attrs["event.name"] == "api_request" && l.Attrs["session.id"] == sessionID
	})
}

func SpendOf(recs []LogRecord) float64 {
	var total float64
	for _, r := range recs {
		if v, err := strconv.ParseFloat(r.Attrs["cost_usd"], 64); err == nil {
			total += v
		}
	}
	return total
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "…" + s[len(s)-n:]
}

func keysOf(attrs map[string]any) map[string]string {
	out := make(map[string]string, len(attrs))
	for k, v := range attrs {
		out[k] = fmt.Sprint(v)
	}
	return out
}

func containsAll(s string, subs ...string) []string {
	var missing []string
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			missing = append(missing, sub)
		}
	}
	return missing
}

func (sb *Sandbox) directClaude() {
	t := sb.T
	t.Helper()
	if sb.claudeDirect || sb.relayed {
		return
	}
	sb.claudeDirect = true
	path := filepath.Join(sb.ClaudeConfig, "settings.json")
	doc := map[string]any{}
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &doc)
	}
	env, _ := doc["env"].(map[string]any)
	if env == nil {
		env = map[string]any{}
	}
	for k, v := range map[string]string{
		"CLAUDE_CODE_ENABLE_TELEMETRY": "1", "CLAUDE_CODE_ENHANCED_TELEMETRY_BETA": "1",
		"OTEL_EXPORTER_OTLP_ENDPOINT": sb.Receiver.URL(), "OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf",
		"OTEL_EXPORTER_OTLP_HEADERS": "Authorization=Bearer " + liveKey,
		"OTEL_LOGS_EXPORTER":         "otlp", "OTEL_METRICS_EXPORTER": "otlp", "OTEL_TRACES_EXPORTER": "otlp",
		"OTEL_LOG_USER_PROMPTS": "1", "OTEL_LOG_ASSISTANT_RESPONSES": "1", "OTEL_LOG_TOOL_DETAILS": "1", "OTEL_LOG_TOOL_CONTENT": "1",
	} {
		env[k] = v
	}
	doc["env"] = env
	delete(doc, "otelHeadersHelper")
	data, _ := json.MarshalIndent(doc, "", "  ")
	sb.writeAbs(path, string(data)+"\n")
}
