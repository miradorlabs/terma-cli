package claude

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func TestAuthKind(t *testing.T) {
	newFundingEnv(t)
	for _, tc := range []struct {
		name       string
		env        string
		helper     bool
		unreadable bool
		backend    string
		want       string
	}{
		{"bedrock", `{}`, false, false, semconv.TermaServingBackendAwsBedrock, semconv.TermaAuthKindCloud},
		{"vertex", `{}`, false, false, semconv.TermaServingBackendGoogleVertex, semconv.TermaAuthKindCloud},
		{"foundry", `{}`, false, false, semconv.TermaServingBackendAzureFoundry, semconv.TermaAuthKindCloud},
		{"Claude Platform on AWS", `{}`, false, false, semconv.TermaServingBackendAnthropicAws, semconv.TermaAuthKindCloud},
		{"Claude Platform on Google Cloud", `{}`, false, false, semconv.TermaServingBackendAnthropicGoogleCloud, semconv.TermaAuthKindCloud},
		{"api key", `{"ANTHROPIC_API_KEY":"k"}`, false, false, semconv.TermaServingBackendAnthropic, semconv.TermaAuthKindApiKey},
		{"apiKeyHelper", `{}`, true, false, semconv.TermaServingBackendAnthropic, semconv.TermaAuthKindApiKey},
		{"apiKeyHelper beside an auth token", `{"ANTHROPIC_AUTH_TOKEN":"t"}`, true, false, semconv.TermaServingBackendAnthropic, ""},
		{"api key beside an OAuth token", `{"ANTHROPIC_API_KEY":"k","CLAUDE_CODE_OAUTH_TOKEN":"t"}`, false, false, semconv.TermaServingBackendAnthropic, ""},
		{"stored login", `{}`, false, false, semconv.TermaServingBackendAnthropic, ""},
		{"api key behind a private endpoint", `{"ANTHROPIC_API_KEY":"k"}`, false, false, semconv.TermaServingBackendPrivate, ""},
		{"unknown route", `{"ANTHROPIC_API_KEY":"k"}`, true, false, "", ""},
		{"unreadable settings", `{}`, false, true, semconv.TermaServingBackendAwsBedrock, ""},
	} {
		var env map[string]json.RawMessage
		if err := json.Unmarshal([]byte(tc.env), &env); err != nil {
			t.Fatal(err)
		}
		f := claudeFunding{route: claudeRoute{envs: []map[string]json.RawMessage{env}, helper: tc.helper, unreadable: tc.unreadable}}
		if got := f.authKind(tc.backend); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func writeManagedSettings(t *testing.T, content string) {
	t.Helper()
	prev := claudeManagedSettingsRoot
	claudeManagedSettingsRoot = t.TempDir()
	t.Cleanup(func() { claudeManagedSettingsRoot = prev })
	path := claudeManagedSettingsPath()
	hookruntest.WriteFile(t, filepath.Dir(path), filepath.Base(path), content)
}

func routeOf(t *testing.T, root string) map[string]any {
	t.Helper()
	attrs := map[string]any{}
	readFunding(root).routeAttrs(attrs)
	return attrs
}

func TestManagedSettingsRoute(t *testing.T) {
	env := newFundingEnv(t)
	projectDir := filepath.Join(env.Cwd, ".claude")
	hookruntest.WriteFile(t, projectDir, "settings.local.json", `{"env":{"ANTHROPIC_BASE_URL":"https://api.anthropic.com","ANTHROPIC_API_KEY":"k"}}`)
	if got := routeOf(t, env.Cwd); got[semconv.TermaServingBackendKey] != semconv.TermaServingBackendAnthropic || got[semconv.TermaAuthKindKey] != semconv.TermaAuthKindApiKey {
		t.Fatalf("local settings: %v", got)
	}
	writeManagedSettings(t, `{"env":{"CLAUDE_CODE_USE_BEDROCK":"1"}}`)
	if got := routeOf(t, env.Cwd); got[semconv.TermaServingBackendKey] != semconv.TermaServingBackendAwsBedrock || got[semconv.TermaAuthKindKey] != semconv.TermaAuthKindCloud {
		t.Fatalf("managed cloud switch: %v", got)
	}
	writeManagedSettings(t, `{"env":{"ANTHROPIC_BASE_URL":"https://llm.corp.example"}}`)
	if got := routeOf(t, env.Cwd); got[semconv.TermaServingBackendKey] != semconv.TermaServingBackendPrivate || got[semconv.TermaAuthKindKey] != nil {
		t.Fatalf("managed base URL over local settings: %v", got)
	}
	hookruntest.WriteFile(t, projectDir, "settings.local.json", `{}`)
	writeRealClaudeAccount(t)
	writeManagedSettings(t, `{"apiKeyHelper":"/usr/local/bin/get-key"}`)
	if got := routeOf(t, env.Cwd); got[semconv.TermaServingBackendKey] != semconv.TermaServingBackendAnthropic || got[semconv.TermaAuthKindKey] != semconv.TermaAuthKindApiKey {
		t.Fatalf("managed apiKeyHelper: %v", got)
	}
	if _, _, ok := readFunding(env.Cwd).oauthAccount(); ok {
		t.Fatal("a managed apiKeyHelper is the session's credential, not the cached login")
	}
	writeManagedSettings(t, `{`)
	if got := routeOf(t, env.Cwd); len(got) != 0 {
		t.Fatalf("malformed managed settings: %v, want nothing", got)
	}
	t.Setenv("CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST", "1")
	if got := routeOf(t, env.Cwd); got[semconv.TermaServingBackendKey] != semconv.TermaServingBackendAnthropic {
		t.Fatalf("host-managed provider skips the managed file: %v", got)
	}
}

func accountEvents(t *testing.T, env hookrun.Env) []spool.Event {
	t.Helper()
	var out []spool.Event
	for _, e := range hookruntest.Spooled(t, env.Spool) {
		if e.Name == semconv.TermaSessionAccountEvent {
			out = append(out, e)
		}
	}
	return out
}

func TestSessionAccountCarriesRouteWithoutLoginOrConsent(t *testing.T) {
	env := newFundingEnv(t)
	t.Setenv("CLAUDE_CODE_USE_BEDROCK", "1")
	path := transcript(t, t.TempDir(), assistantRecord("req_a", "2026-10-28T03:31:45Z", 76))
	runClaudeHook(t, env, sessionStart, map[string]any{"transcript_path": path, "hook_event_name": "SessionStart", "source": "startup"})
	stopClaude(t, env, path)
	evs := hookruntest.Spooled(t, env.Spool)
	var account []spool.Event
	for _, e := range evs {
		switch e.Name {
		case semconv.TermaSessionAccountEvent:
			account = append(account, e)
		case semconv.TermaModelCallResponseEvent:
			t.Fatalf("a call response without title consent: %+v", e)
		}
	}
	if len(account) != 1 || account[0].Attrs[semconv.TermaEvidenceStatusKey] != "missing" ||
		account[0].Attrs[semconv.TermaServingBackendKey] != semconv.TermaServingBackendAwsBedrock || account[0].Attrs[semconv.TermaAuthKindKey] != semconv.TermaAuthKindCloud {
		t.Fatalf("bedrock without a login: %+v", account)
	}
}

func TestSessionAccountRouteSurvivesPinRestore(t *testing.T) {
	env := newFundingEnv(t)
	ctx := context.Background()
	configDir := os.Getenv("CLAUDE_CONFIG_DIR")
	hookruntest.WriteFile(t, configDir, ".claude.json", `{"oauthAccount":{"accountUuid":"account-a"}}`)
	env.Stdin = strings.NewReader(hookPayload(env, "SessionStart"))
	_ = sessionStart(ctx, env)
	if evs := accountEvents(t, env); len(evs) != 1 || evs[0].Attrs[semconv.TermaServingBackendKey] != semconv.TermaServingBackendAnthropic || evs[0].Attrs[semconv.TermaAuthKindKey] != nil {
		t.Fatalf("subscription login: %+v", evs)
	}
	hookruntest.WriteFile(t, configDir, ".claude.json", `{"oauthAccount":{"accountUuid":"account-b"}}`)
	hookruntest.WriteFile(t, configDir, "settings.json", `{"env":{"CLAUDE_CODE_USE_VERTEX":"1"}}`)
	env.Now = env.Now.Add(2 * time.Minute)
	env.Stdin = strings.NewReader(hookPayload(env, "Stop"))
	_ = stop(ctx, env)
	evs := accountEvents(t, env)
	if len(evs) != 1 || evs[0].Attrs[semconv.TermaAccountIDKey] != "account-a" ||
		evs[0].Attrs[semconv.TermaServingBackendKey] != semconv.TermaServingBackendGoogleVertex || evs[0].Attrs[semconv.TermaAuthKindKey] != semconv.TermaAuthKindCloud {
		t.Fatalf("restored pin with the current route: %+v", evs)
	}
	pins, err := os.ReadDir(filepath.Join(env.StateDir, claudeAccountStateDir))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pins {
		b, _ := os.ReadFile(filepath.Join(env.StateDir, claudeAccountStateDir, p.Name()))
		if strings.Contains(string(b), semconv.TermaServingBackendKey) || strings.Contains(string(b), semconv.TermaAuthKindKey) {
			t.Fatalf("the route was pinned: %s", b)
		}
	}
}

func TestLimitAccountCarriesRoute(t *testing.T) {
	env := newFundingEnv(t)
	t.Setenv("ANTHROPIC_API_KEY", "k")
	runClaudeHook(t, env, stopFailure, map[string]any{"hook_event_name": "StopFailure", "error": "rate_limit"})
	evs := accountEvents(t, env)
	if len(evs) != 1 || evs[0].Attrs[semconv.TermaServingBackendKey] != semconv.TermaServingBackendAnthropic || evs[0].Attrs[semconv.TermaAuthKindKey] != semconv.TermaAuthKindApiKey {
		t.Fatalf("limit account snapshot: %+v", evs)
	}
}

func TestRejectedAPIKeyLeavesTheLogin(t *testing.T) {
	env := newFundingEnv(t)
	key := "sk-ant-api03-never-export-rejected-0123456789"
	t.Setenv("ANTHROPIC_API_KEY", key)
	configDir := os.Getenv("CLAUDE_CONFIG_DIR")
	login := `"oauthAccount":{"accountUuid":"account-a","emailAddress":"me@example.test"}`
	hookruntest.WriteFile(t, configDir, ".claude.json", `{`+login+`,"customApiKeyResponses":{"approved":[],"rejected":["`+key[len(key)-20:]+`"]}}`)
	f := readFunding(env.Cwd)
	if got := routeOf(t, env.Cwd); got[semconv.TermaServingBackendKey] != semconv.TermaServingBackendAnthropic || got[semconv.TermaAuthKindKey] != nil || !f.oauthEffective {
		t.Fatalf("rejected key: %v, oauth effective %v", got, f.oauthEffective)
	}
	for _, responses := range []string{`{"approved":["` + key[len(key)-20:] + `"],"rejected":[]}`, `{"approved":[],"rejected":["another-key-suffix-0"]}`, `null`} {
		hookruntest.WriteFile(t, configDir, ".claude.json", `{`+login+`,"customApiKeyResponses":`+responses+`}`)
		if got := routeOf(t, env.Cwd); got[semconv.TermaAuthKindKey] != semconv.TermaAuthKindApiKey {
			t.Fatalf("key not rejected (%s): %v", responses, got)
		}
	}
}

func TestSettingsHelperAndEnvFailClosed(t *testing.T) {
	env := newFundingEnv(t)
	userDir := os.Getenv("CLAUDE_CONFIG_DIR")
	projectDir := filepath.Join(env.Cwd, ".claude")
	writeRealClaudeAccount(t)
	hookruntest.WriteFile(t, userDir, "settings.json", `{"apiKeyHelper":"/usr/local/bin/get-key"}`)
	if got := routeOf(t, env.Cwd); got[semconv.TermaAuthKindKey] != semconv.TermaAuthKindApiKey {
		t.Fatalf("user helper: %v", got)
	}
	hookruntest.WriteFile(t, projectDir, "settings.json", `{"apiKeyHelper":""}`)
	if got := routeOf(t, env.Cwd); got[semconv.TermaServingBackendKey] != semconv.TermaServingBackendAnthropic || got[semconv.TermaAuthKindKey] != nil {
		t.Fatalf("helper cleared above the user's: %v", got)
	}
	if _, _, ok := readFunding(env.Cwd).oauthAccount(); !ok {
		t.Fatal("a cleared helper leaves the cached login as the credential")
	}
	hookruntest.WriteFile(t, projectDir, "settings.json", `{"apiKeyHelper":false}`)
	if got := routeOf(t, env.Cwd); len(got) != 0 {
		t.Fatalf("non-string helper: %v, want nothing", got)
	}
	hookruntest.WriteFile(t, projectDir, "settings.json", `{"env":[]}`)
	if got := routeOf(t, env.Cwd); len(got) != 0 {
		t.Fatalf("malformed env: %v, want nothing", got)
	}
}

func TestTrustedSettingsFollowSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	env := newFundingEnv(t)
	userDir := os.Getenv("CLAUDE_CONFIG_DIR")
	store := t.TempDir()
	hookruntest.WriteFile(t, store, "settings.json", `{"env":{"CLAUDE_CODE_USE_VERTEX":"1"}}`)
	if err := os.Symlink(filepath.Join(store, "settings.json"), filepath.Join(userDir, "settings.json")); err != nil {
		t.Fatal(err)
	}
	if got := routeOf(t, env.Cwd); got[semconv.TermaServingBackendKey] != semconv.TermaServingBackendGoogleVertex || got[semconv.TermaAuthKindKey] != semconv.TermaAuthKindCloud {
		t.Fatalf("symlinked user settings: %v", got)
	}
	if err := os.MkdirAll(filepath.Join(env.Cwd, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(store, "settings.json"), filepath.Join(env.Cwd, ".claude", "settings.json")); err != nil {
		t.Fatal(err)
	}
	if got := routeOf(t, env.Cwd); len(got) != 0 {
		t.Fatalf("symlinked repository settings: %v, want nothing", got)
	}
	if err := os.Remove(filepath.Join(env.Cwd, ".claude", "settings.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(store, "settings.json")); err != nil {
		t.Fatal(err)
	}
	if got := routeOf(t, env.Cwd); len(got) != 0 {
		t.Fatalf("dangling user settings link: %v, want no route", got)
	}
}

func TestRestoredPinDoesNotSupplyTheBackend(t *testing.T) {
	env := newFundingEnv(t)
	ctx := context.Background()
	configDir := os.Getenv("CLAUDE_CONFIG_DIR")
	hookruntest.WriteFile(t, configDir, ".claude.json", `{"oauthAccount":{"accountUuid":"account-a"}}`)
	env.Stdin = strings.NewReader(hookPayload(env, "SessionStart"))
	_ = sessionStart(ctx, env)
	hookruntest.WriteFile(t, configDir, ".claude.json", `{}`)
	env.Now = env.Now.Add(2 * time.Minute)
	env.Stdin = strings.NewReader(hookPayload(env, "Stop"))
	_ = stop(ctx, env)
	evs := accountEvents(t, env)
	if len(evs) != 2 || evs[1].Attrs[semconv.TermaAccountIDKey] != "account-a" || evs[1].Attrs[semconv.TermaServingBackendKey] != nil {
		t.Fatalf("signed out elsewhere: %+v", evs)
	}
}

func TestUncheckedKeyResponsesWithholdAPIKey(t *testing.T) {
	env := newFundingEnv(t)
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-never-export-unchecked-0123")
	configDir := os.Getenv("CLAUDE_CONFIG_DIR")
	for _, doc := range []string{`{`, `{"customApiKeyResponses":{"rejected":"not-a-list"}}`} {
		hookruntest.WriteFile(t, configDir, ".claude.json", doc)
		if got := routeOf(t, env.Cwd); got[semconv.TermaServingBackendKey] != semconv.TermaServingBackendAnthropic || got[semconv.TermaAuthKindKey] != nil {
			t.Fatalf("key responses unreadable (%s): %v", doc, got)
		}
	}
	hookruntest.WriteFile(t, filepath.Join(env.Cwd, ".claude"), "settings.json", `{"apiKeyHelper":"/usr/local/bin/get-key"}`)
	if got := routeOf(t, env.Cwd); got[semconv.TermaAuthKindKey] != semconv.TermaAuthKindApiKey {
		t.Fatalf("helper with unreadable key responses: %v", got)
	}
}

func TestHomeAsRepositoryReadsUserSettingsOnce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	env := newFundingEnv(t)
	userDir := filepath.Join(env.Cwd, ".claude")
	t.Setenv("CLAUDE_CONFIG_DIR", userDir)
	store := t.TempDir()
	hookruntest.WriteFile(t, store, "settings.json", `{"env":{"CLAUDE_CODE_USE_BEDROCK":"1"}}`)
	if err := os.MkdirAll(userDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(store, "settings.json"), filepath.Join(userDir, "settings.json")); err != nil {
		t.Fatal(err)
	}
	if got := routeOf(t, env.Cwd); got[semconv.TermaServingBackendKey] != semconv.TermaServingBackendAwsBedrock || got[semconv.TermaAuthKindKey] != semconv.TermaAuthKindCloud {
		t.Fatalf("symlinked user settings in a repository at home: %v", got)
	}
}
