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

func TestRouteBackend(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		env    map[string]string
		stored bool
		want   string
	}{
		{"bedrock", map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1"}, false, semconv.TermaServingBackendAwsBedrock},
		{"vertex", map[string]string{"CLAUDE_CODE_USE_VERTEX": "true"}, false, semconv.TermaServingBackendGoogleVertex},
		{"foundry", map[string]string{"CLAUDE_CODE_USE_FOUNDRY": "yes"}, false, semconv.TermaServingBackendAzureFoundry},
		{"bedrock before vertex", map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "CLAUDE_CODE_USE_VERTEX": "1"}, false, semconv.TermaServingBackendAwsBedrock},
		{"foundry before vertex", map[string]string{"CLAUDE_CODE_USE_VERTEX": "1", "CLAUDE_CODE_USE_FOUNDRY": "1"}, false, semconv.TermaServingBackendAzureFoundry},
		{"mantle", map[string]string{"CLAUDE_CODE_USE_MANTLE": "1"}, true, semconv.TermaServingBackendAwsBedrock},
		{"mantle before vertex", map[string]string{"CLAUDE_CODE_USE_MANTLE": "1", "CLAUDE_CODE_USE_VERTEX": "1"}, false, semconv.TermaServingBackendAwsBedrock},
		{"mantle through a gateway", map[string]string{"CLAUDE_CODE_USE_MANTLE": "1", "ANTHROPIC_BEDROCK_MANTLE_BASE_URL": "https://litellm.corp.example"}, false, semconv.TermaServingBackendPrivate},
		{"mantle at its own endpoint", map[string]string{"CLAUDE_CODE_USE_MANTLE": "1", "ANTHROPIC_BEDROCK_MANTLE_BASE_URL": "https://bedrock-mantle.us-east-1.api.aws/anthropic"}, false, semconv.TermaServingBackendAwsBedrock},
		{"cloud switch over a gateway base URL", map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "ANTHROPIC_BASE_URL": "https://llm.corp.example"}, false, semconv.TermaServingBackendAwsBedrock},
		{"bedrock through a gateway", map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "ANTHROPIC_BEDROCK_BASE_URL": "https://litellm.corp.example/bedrock"}, false, semconv.TermaServingBackendPrivate},
		{"vertex through a gateway", map[string]string{"CLAUDE_CODE_USE_VERTEX": "1", "ANTHROPIC_VERTEX_BASE_URL": "http://localhost:4000/vertex_ai/v1"}, false, semconv.TermaServingBackendPrivate},
		{"foundry through a gateway", map[string]string{"CLAUDE_CODE_USE_FOUNDRY": "1", "ANTHROPIC_FOUNDRY_BASE_URL": "https://apim.azure-api.net/anthropic"}, false, semconv.TermaServingBackendPrivate},
		{"bedrock through its VPC endpoint", map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "ANTHROPIC_BEDROCK_BASE_URL": "https://vpce-0abc.bedrock-runtime.us-east-1.vpce.amazonaws.com"}, false, semconv.TermaServingBackendAwsBedrock},
		{"bedrock beside the AWS SDK's endpoint", map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_ENDPOINT_URL": "http://localhost:4566"}, false, semconv.TermaServingBackendAwsBedrock},
		{"bedrock and mantle: mantle's endpoint", map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "CLAUDE_CODE_USE_MANTLE": "1", "ANTHROPIC_BEDROCK_MANTLE_BASE_URL": "https://litellm.corp.example"}, false, semconv.TermaServingBackendPrivate},
		{"gateway switch over a cloud switch", map[string]string{"CLAUDE_CODE_USE_GATEWAY": "1", "CLAUDE_CODE_USE_VERTEX": "1", "ANTHROPIC_BASE_URL": "https://llm.corp.example"}, false, semconv.TermaServingBackendPrivate},
		{"gateway switch without a base URL", map[string]string{"CLAUDE_CODE_USE_GATEWAY": "1", "CLAUDE_CODE_USE_VERTEX": "1"}, false, semconv.TermaServingBackendGoogleVertex},
		{"bedrock pointed at Vertex's host", map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "ANTHROPIC_BEDROCK_BASE_URL": "https://aiplatform.googleapis.com"}, false, semconv.TermaServingBackendPrivate},
		{"Claude Platform on AWS", map[string]string{"CLAUDE_CODE_USE_ANTHROPIC_AWS": "1"}, true, semconv.TermaServingBackendAnthropicAws},
		{"Claude Platform on AWS at its own endpoint", map[string]string{"CLAUDE_CODE_USE_ANTHROPIC_AWS": "1", "ANTHROPIC_AWS_BASE_URL": "https://aws-external-anthropic.eu-west-1.api.aws"}, false, semconv.TermaServingBackendAnthropicAws},
		{"Claude Platform on AWS through a gateway", map[string]string{"CLAUDE_CODE_USE_ANTHROPIC_AWS": "1", "ANTHROPIC_AWS_BASE_URL": "https://llm.corp.example"}, true, semconv.TermaServingBackendPrivate},
		{"Claude Platform on AWS pointed at Bedrock", map[string]string{"CLAUDE_CODE_USE_ANTHROPIC_AWS": "1", "ANTHROPIC_AWS_BASE_URL": "https://bedrock-runtime.us-east-1.amazonaws.com"}, false, semconv.TermaServingBackendPrivate},
		{"Claude Platform on AWS before mantle", map[string]string{"CLAUDE_CODE_USE_ANTHROPIC_AWS": "1", "CLAUDE_CODE_USE_MANTLE": "1"}, false, semconv.TermaServingBackendAnthropicAws},
		{"Claude Platform on Google Cloud before vertex", map[string]string{"CLAUDE_CODE_USE_ANTHROPIC_GOOGLE_CLOUD": "1", "CLAUDE_CODE_USE_VERTEX": "1"}, true, semconv.TermaServingBackendAnthropicGoogleCloud},
		{"Claude Platform on Google Cloud through Private Service Connect", map[string]string{"CLAUDE_CODE_USE_ANTHROPIC_GOOGLE_CLOUD": "1", "ANTHROPIC_GOOGLE_CLOUD_BASE_URL": "https://my-psc.p.googleapis.com"}, false, semconv.TermaServingBackendAnthropicGoogleCloud},
		{"Claude Platform on Google Cloud pointed at Vertex", map[string]string{"CLAUDE_CODE_USE_ANTHROPIC_GOOGLE_CLOUD": "1", "ANTHROPIC_GOOGLE_CLOUD_BASE_URL": "https://aiplatform.googleapis.com"}, false, semconv.TermaServingBackendPrivate},
		{"vertex through Private Service Connect", map[string]string{"CLAUDE_CODE_USE_VERTEX": "1", "ANTHROPIC_VERTEX_BASE_URL": "https://my-psc.p.googleapis.com"}, false, semconv.TermaServingBackendGoogleVertex},
		{"Foundry before Claude Platform on AWS", map[string]string{"CLAUDE_CODE_USE_FOUNDRY": "1", "CLAUDE_CODE_USE_ANTHROPIC_AWS": "1"}, false, semconv.TermaServingBackendAzureFoundry},
		{"switch spelled on", map[string]string{"CLAUDE_CODE_USE_BEDROCK": "on"}, true, semconv.TermaServingBackendAwsBedrock},
		{"bedrock at its own regional endpoint", map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "ANTHROPIC_BEDROCK_BASE_URL": "https://bedrock-runtime.eu-west-1.amazonaws.com"}, false, semconv.TermaServingBackendAwsBedrock},
		{"another provider's base URL", map[string]string{"CLAUDE_CODE_USE_VERTEX": "1", "ANTHROPIC_BEDROCK_BASE_URL": "https://litellm.corp.example"}, false, semconv.TermaServingBackendGoogleVertex},
		{"cloud switch over a stored login", map[string]string{"CLAUDE_CODE_USE_VERTEX": "1"}, true, semconv.TermaServingBackendGoogleVertex},
		{"switch off", map[string]string{"CLAUDE_CODE_USE_BEDROCK": "0", "ANTHROPIC_API_KEY": "k"}, false, semconv.TermaServingBackendAnthropic},
		{"anthropic base URL", map[string]string{"ANTHROPIC_BASE_URL": "https://api.anthropic.com"}, false, semconv.TermaServingBackendAnthropic},
		{"bedrock base URL", map[string]string{"ANTHROPIC_BASE_URL": "https://bedrock-runtime.us-east-1.amazonaws.com"}, false, semconv.TermaServingBackendAwsBedrock},
		{"gateway base URL with a key", map[string]string{"ANTHROPIC_BASE_URL": "https://llm.corp.example", "ANTHROPIC_API_KEY": "k"}, false, semconv.TermaServingBackendPrivate},
		{"local base URL with a stored login", map[string]string{"ANTHROPIC_BASE_URL": "http://localhost:4000"}, true, semconv.TermaServingBackendPrivate},
		{"gateway base URL without a credential", map[string]string{"ANTHROPIC_BASE_URL": "https://llm.corp.example"}, false, semconv.TermaServingBackendPrivate},
		{"base URL with no host", map[string]string{"ANTHROPIC_BASE_URL": "api.anthropic.com", "ANTHROPIC_API_KEY": "k"}, false, ""},
		{"api key", map[string]string{"ANTHROPIC_API_KEY": "k"}, false, semconv.TermaServingBackendAnthropic},
		{"auth token", map[string]string{"ANTHROPIC_AUTH_TOKEN": "t"}, false, semconv.TermaServingBackendAnthropic},
		{"oauth token", map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "t"}, false, semconv.TermaServingBackendAnthropic},
		{"stored login or apiKeyHelper", nil, true, semconv.TermaServingBackendAnthropic},
		{"no visible credential", nil, false, ""},
	} {
		lookup := func(key string) string { return tc.env[key] }
		if got := routeBackend(lookup, tc.stored); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestBaseURLBackend(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"https://api.anthropic.com":                                      semconv.TermaServingBackendAnthropic,
		"https://API.Anthropic.com.:443/v1":                              semconv.TermaServingBackendAnthropic,
		"https://bedrock-runtime.eu-west-1.amazonaws.com":                semconv.TermaServingBackendAwsBedrock,
		"https://bedrock-runtime-fips.us-gov-west-1.amazonaws.com":       semconv.TermaServingBackendAwsBedrock,
		"https://bedrock-runtime.cn-north-1.amazonaws.com.cn":            semconv.TermaServingBackendAwsBedrock,
		"https://bedrock-mantle.eu-west-1.api.aws/anthropic":             semconv.TermaServingBackendAwsBedrock,
		"https://us-east5-aiplatform.googleapis.com/v1":                  semconv.TermaServingBackendGoogleVertex,
		"https://aiplatform.googleapis.com":                              semconv.TermaServingBackendGoogleVertex,
		"https://my-resource.services.ai.azure.com/anthropic":            semconv.TermaServingBackendAzureFoundry,
		"https://bedrock.us-east-1.amazonaws.com":                        semconv.TermaServingBackendAwsBedrock,
		"https://vpce-0abc.bedrock-runtime.us-east-1.vpce.amazonaws.com": semconv.TermaServingBackendAwsBedrock,
		"https://bedrock-runtime.eu-central-1.amazonaws.eu":              semconv.TermaServingBackendAwsBedrock,
		"https://bedrock-runtime.us-east-1.amazonaws.com.evil.example":   semconv.TermaServingBackendPrivate,
		"https://aiplatform.europe-west4.rep.googleapis.com":             semconv.TermaServingBackendGoogleVertex,
		"https://my-psc.p.googleapis.com":                                "",
		"https://aws-external-anthropic.us-east-1.api.aws":               semconv.TermaServingBackendAnthropicAws,
		"https://claude.googleapis.com":                                  semconv.TermaServingBackendAnthropicGoogleCloud,
		"https://my-resource.cognitiveservices.azure.com":                semconv.TermaServingBackendAzureFoundry,
		"https://my-resource.services.ai.azure.us":                       semconv.TermaServingBackendAzureFoundry,
		"https://apim.azure-api.net/anthropic":                           semconv.TermaServingBackendPrivate,
		"https://api.anthropic.com.evil.example":                         semconv.TermaServingBackendPrivate,
		"https://console.anthropic.com":                                  semconv.TermaServingBackendPrivate,
		"https://openrouter.ai/api":                                      semconv.TermaServingBackendPrivate,
		"https://gateway.ai.cloudflare.com/v1/acct/gw/anthropic":         semconv.TermaServingBackendPrivate,
		"http://localhost:4000":                                          semconv.TermaServingBackendPrivate,
		"api.anthropic.com":                                              "",
		"://":                                                            "",
		"":                                                               "",
	} {
		if got := baseURLBackend(raw); got != want {
			t.Errorf("%q: got %q, want %q", raw, got, want)
		}
	}
}

func TestServingBackendReadsSettings(t *testing.T) {
	env := newFundingEnv(t)
	userDir := os.Getenv("CLAUDE_CONFIG_DIR")
	projectDir := filepath.Join(env.Cwd, ".claude")
	if got := servingBackend(env.Cwd); got != "" {
		t.Fatalf("no route: got %q", got)
	}

	writeRealClaudeAccount(t)
	if got := servingBackend(env.Cwd); got != semconv.TermaServingBackendAnthropic {
		t.Fatalf("stored login: got %q, want anthropic", got)
	}

	hookruntest.WriteFile(t, userDir, "settings.json", `{"env":{"ANTHROPIC_BASE_URL":"https://llm.corp.example"}}`)
	if got := servingBackend(env.Cwd); got != semconv.TermaServingBackendPrivate {
		t.Fatalf("user settings gateway: got %q", got)
	}
	hookruntest.WriteFile(t, projectDir, "settings.json", `{"env":{"ANTHROPIC_BASE_URL":"https://other.corp.example"}}`)
	hookruntest.WriteFile(t, projectDir, "settings.local.json", `{"env":{"ANTHROPIC_BASE_URL":"https://api.anthropic.com"}}`)
	if got := servingBackend(env.Cwd); got != semconv.TermaServingBackendAnthropic {
		t.Fatalf("local settings over project and user: got %q, want anthropic", got)
	}
	hookruntest.WriteFile(t, userDir, "settings.json", `{"env":{"CLAUDE_CODE_USE_VERTEX":"1"}}`)
	if got := servingBackend(env.Cwd); got != semconv.TermaServingBackendGoogleVertex {
		t.Fatalf("vertex switch in user settings: got %q", got)
	}
	hookruntest.WriteFile(t, projectDir, "settings.json", `{"env":{"CLAUDE_CODE_USE_VERTEX":""}}`)
	if got := servingBackend(env.Cwd); got != semconv.TermaServingBackendAnthropic {
		t.Fatalf("vertex switch cleared by project settings: got %q, want anthropic", got)
	}
	hookruntest.WriteFile(t, projectDir, "settings.json", `{"env":{"ANTHROPIC_BASE_URL":"https://other.corp.example"}}`)
	t.Setenv("CLAUDE_CODE_USE_VERTEX", "")
	if got := servingBackend(env.Cwd); got != semconv.TermaServingBackendAnthropic {
		t.Fatalf("an empty switch in the environment over settings: got %q, want anthropic", got)
	}
	t.Setenv("CLAUDE_CODE_USE_VERTEX", "0")
	if got := servingBackend(env.Cwd); got != semconv.TermaServingBackendAnthropic {
		t.Fatalf("the environment over settings: got %q, want anthropic", got)
	}

	if err := os.Remove(filepath.Join(userDir, ".claude.json")); err != nil {
		t.Fatal(err)
	}
	hookruntest.WriteFile(t, projectDir, "settings.local.json", `{"apiKeyHelper":"/usr/local/bin/get-key"}`)
	hookruntest.WriteFile(t, projectDir, "settings.json", `{}`)
	if got := servingBackend(env.Cwd); got != semconv.TermaServingBackendAnthropic {
		t.Fatalf("apiKeyHelper: got %q, want anthropic", got)
	}

	hookruntest.WriteFile(t, projectDir, "settings.json", `{"env":{"CLAUDE_CODE_USE_BEDROCK":"1"}}`)
	t.Setenv("CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST", "1")
	if got := servingBackend(env.Cwd); got != semconv.TermaServingBackendAnthropic {
		t.Fatalf("host-managed provider: got %q, want the settings' switch ignored", got)
	}
	t.Setenv("CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST", "")

	hookruntest.WriteFile(t, projectDir, "settings.json", `{`)
	writeRealClaudeAccount(t)
	if got := servingBackend(env.Cwd); got != "" {
		t.Fatalf("unreadable settings: got %q, want nothing", got)
	}
}

func TestClaudeStopSpoolsServingBackend(t *testing.T) {
	env := titleEnv(t)
	t.Setenv("CLAUDE_CODE_USE_BEDROCK", "1")
	path := transcript(t, t.TempDir(), assistantRecord("req_a", "2026-10-28T03:31:45Z", 76))
	stopClaude(t, env, path)
	got := spooledResponses(t, env.Spool)
	if len(got) != 1 || got[0].Attrs[semconv.TermaServingBackendKey] != semconv.TermaServingBackendAwsBedrock || got[0].Attrs[semconv.TermaAuthKindKey] != semconv.TermaAuthKindCloud {
		t.Fatalf("bedrock: got %+v", got)
	}

	t.Setenv("CLAUDE_CODE_USE_BEDROCK", "")
	t.Setenv("ANTHROPIC_BASE_URL", "https://llm.corp.example")
	t.Setenv("ANTHROPIC_API_KEY", "k")
	appendTranscript(t, path, assistantRecord("req_b", "2026-10-28T03:32:00Z", 12)+"\n")
	stopClaude(t, env, path)
	got = spooledResponses(t, env.Spool)
	raw, _ := json.Marshal(got)
	if len(got) != 1 || got[0].Attrs[semconv.TermaServingBackendKey] != semconv.TermaServingBackendPrivate || got[0].Attrs[semconv.TermaAuthKindKey] != nil || strings.Contains(string(raw), "corp.example") {
		t.Fatalf("gateway: got %s, want private, no auth kind and no host", raw)
	}

	t.Setenv("ANTHROPIC_BASE_URL", "")
	appendTranscript(t, path, assistantRecord("req_c", "2026-10-28T03:33:00Z", 12)+"\n")
	stopClaude(t, env, path)
	got = spooledResponses(t, env.Spool)
	raw, _ = json.Marshal(got)
	if len(got) != 1 || got[0].Attrs[semconv.TermaServingBackendKey] != semconv.TermaServingBackendAnthropic || got[0].Attrs[semconv.TermaAuthKindKey] != semconv.TermaAuthKindApiKey || strings.Contains(string(raw), `"k"`) {
		t.Fatalf("api key: got %s, want anthropic, api-key and no key", raw)
	}
}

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
	path := Agent{}.ManagedHookFiles(claudeManagedSettingsRoot)[0]
	hookruntest.WriteFile(t, filepath.Dir(path), filepath.Base(path), content)
}

func routeOf(t *testing.T, root string) map[string]any {
	t.Helper()
	attrs := map[string]any{}
	readFunding(root).routeAttrs(attrs)
	return attrs
}

func TestManagedSettingsRoute(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Claude Code's managed settings file is read on macOS and Linux")
	}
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
