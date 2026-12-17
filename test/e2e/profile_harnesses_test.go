package e2e

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func harnessProfile(t *testing.T, b Binary, provider http.Handler, configure func(sb *Sandbox, url string) []string,
	args func(sb *Sandbox) []string, helps ...[]string) *Sandbox {
	t.Helper()
	track(t)
	sb := New(t, Isolated)
	srv := httptest.NewServer(CaptureProvider(t, b, provider))
	t.Cleanup(srv.Close)
	extra := configure(sb, srv.URL)
	env := append(sb.termaEnv(), extra...)
	PlaceSandbox(t, b, sb)
	placeUnresolved(t, b, sb)
	Placeholder(t, b, srv.URL, "<provider>")
	Placeholder(t, b, profilePrompt, "<prompt>")
	a := args(sb)
	RecordCommand(t, b, a[:len(a)-1])
	ctx, cancel := context.WithTimeout(context.Background(), scenarioTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, b.Path, a...)
	cmd.Dir = sb.Repo
	cmd.Env = env
	cmd.Stdin = nil
	cmd.WaitDelay = 5 * time.Second
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("%s: %v\n%s", b.Harness, err, tail(out.String(), 3000))
	}
	for _, h := range helps {
		RecordHelp(t, b, env, h...)
	}
	return sb
}

func requireCalls(t *testing.T, b Binary, calls *atomic.Int32) {
	t.Helper()
	if calls.Load() == 0 {
		t.Fatalf("%s sent its provider no model request", b.Harness)
	}
}

func TestGeminiProfile(t *testing.T) {
	forEachGemini(t, func(t *testing.T, b Binary) {
		var calls atomic.Int32
		harnessProfile(t, b, geminiProvider(&calls, "", nil), func(sb *Sandbox, url string) []string {
			sb.UseGemini(url)
			return nil
		}, func(*Sandbox) []string {
			return []string{"--output-format", "json", "-p", profilePrompt}
		}, []string{"--help"}, []string{"mcp", "--help"}, []string{"extensions", "--help"})
		requireCalls(t, b, &calls)
	})
}

func TestAntigravityProfile(t *testing.T) {
	forEachAntigravity(t, func(t *testing.T, b Binary) {
		var calls atomic.Int32
		harnessProfile(t, b, antigravityProvider(&calls), func(sb *Sandbox, url string) []string {
			sb.UseAntigravity(b, url)
			return nil
		}, func(*Sandbox) []string {
			return []string{"--output-format", "json", "-p", profilePrompt}
		}, []string{"--help"})
		requireCalls(t, b, &calls)
	})
}

func TestOpenCodeProfile(t *testing.T) {
	forEachOpenCode(t, func(t *testing.T, b Binary, _ bool) {
		var calls atomic.Int32
		harnessProfile(t, b, openAIChatProvider(&calls), func(sb *Sandbox, url string) []string {
			sb.UseOpenCodeProvider(url)
			return nil
		}, func(sb *Sandbox) []string {
			sb.requireOpenCodeSandbox(b)
			return append(openCodeRunArgs(b, sb.Repo, false), profilePrompt)
		}, []string{"--help"}, []string{"run", "--help"})
		requireCalls(t, b, &calls)
	})
}

func TestPiProfile(t *testing.T) {
	forEachPi(t, func(t *testing.T, b Binary) {
		var calls atomic.Int32
		harnessProfile(t, b, openAIToolCallProvider(&calls, "", nil), func(sb *Sandbox, url string) []string {
			sb.UsePiProvider(url)
			return []string{"PI_CODING_AGENT_DIR=" + sb.piAgentDir()}
		}, func(*Sandbox) []string {
			return []string{"-p", "--model", "fake/m", "--offline", profilePrompt}
		}, []string{"--help"})
		requireCalls(t, b, &calls)
	})
}

func TestOmpProfile(t *testing.T) {
	forEachOmp(t, func(t *testing.T, b Binary) {
		var calls atomic.Int32
		harnessProfile(t, b, openAIToolCallProvider(&calls, "", nil), func(sb *Sandbox, url string) []string {
			sb.UseOmpProvider(url)
			return nil
		}, func(*Sandbox) []string {
			return []string{"-p", "--model", "fake/m", profilePrompt}
		}, []string{"--help"})
		requireCalls(t, b, &calls)
	})
}

func TestHermesProfile(t *testing.T) {
	forEachHermes(t, func(t *testing.T, b Binary) {
		var calls atomic.Int32
		harnessProfile(t, b, hermesProvider(&calls, "", nil), func(sb *Sandbox, url string) []string {
			sb.UseHermes(url)
			return nil
		}, func(*Sandbox) []string {
			return []string{"chat", "-Q", "-q", profilePrompt}
		}, []string{"--help"}, []string{"chat", "--help"})
		requireCalls(t, b, &calls)
	})
}

func TestDshProfile(t *testing.T) {
	forEachDsh(t, func(t *testing.T, b Binary) {
		var calls atomic.Int32
		harnessProfile(t, b, claudeProbeProvider(&calls, nil, nil), func(sb *Sandbox, url string) []string {
			sb.UseDsh(url)
			return nil
		}, func(*Sandbox) []string {
			return []string{"headless", profilePrompt}
		}, []string{"--help"}, []string{"headless", "--help"})
		requireCalls(t, b, &calls)
	})
}

func TestCopilotProfile(t *testing.T) {
	forEachCopilotBuild(t, func(t *testing.T, b Binary) {
		var calls atomic.Int32
		harnessProfile(t, b, claudeProbeProvider(&calls, nil, nil), copilotFixtureEnv, func(*Sandbox) []string {
			return []string{"-p", profilePrompt}
		}, []string{"--help"}, []string{"help", "environment"}, []string{"help", "providers"})
		requireCalls(t, b, &calls)
	})
}

func forEachCopilotBuild(t *testing.T, run func(t *testing.T, b Binary)) {
	t.Helper()
	if !Enabled() {
		t.Skip("live tests run only with TERMA_E2E=1")
	}
	for _, b := range CopilotBinaries(t) {
		t.Run(b.Label(), func(t *testing.T) { scenarioOfBuild(t, b); run(t, b) })
	}
}

func copilotFixtureEnv(sb *Sandbox, url string) []string {
	return []string{"COPILOT_HOME=" + filepath.Join(sb.Home, ".copilot"), "COPILOT_AUTO_UPDATE=false",
		"COPILOT_PROVIDER_TYPE=anthropic", "COPILOT_PROVIDER_BASE_URL=" + url, "COPILOT_PROVIDER_API_KEY=synthetic",
		"COPILOT_MODEL=" + copilotModel}
}

func placeUnresolved(t *testing.T, b Binary, sb *Sandbox) {
	t.Helper()
	for literal, name := range map[string]string{sb.Repo: "<repo>", sb.Home: "<home>", sb.Dir: "<sandbox>"} {
		if rest, ok := strings.CutPrefix(literal, "/private/var/"); ok {
			Placeholder(t, b, "/var/"+rest, name)
		}
	}
}

const copilotModel = "claude-sonnet-4.5"
