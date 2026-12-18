package e2e

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type otherProfile struct {
	program     string
	isModelCall func(*http.Request) bool
	provider    func(calls *atomic.Int32) http.Handler
	setup       func(sb *Sandbox, url string)
	run         func(t *testing.T, sb *Sandbox, b Binary) []string
	exclude     []string
	kinds       []StorageKind
	rewrite     []StorageRewrite
	hooks       bool
}

func profileOtherOutOfBand(t *testing.T, b Binary, h otherProfile) {
	t.Helper()
	track(t)
	sb := New(t, Isolated)
	proxy := StartEgressProxy(t)
	var calls atomic.Int32
	provider := httptest.NewServer(proxy.Provider(h.isModelCall, CaptureProvider(t, b, h.provider(&calls))))
	defer provider.Close()
	h.setup(sb, provider.URL)
	sb.unproxyHooks()
	PlaceSandbox(t, b, sb)
	Placeholder(t, b, provider.URL, "<provider>")
	Placeholder(t, b, profilePrompt, "<prompt>")
	storage := StorageOptions{Roots: []StorageRoot{{sb.Home, "<home>"}, {sb.Repo, "<repo>"}},
		Replace: sb.storageReplace(""), Exclude: h.exclude, Kinds: h.kinds, Rewrite: h.rewrite}
	before := SnapshotFiles(storage.Roots...)
	env := sb.ExtraEnv
	sb.ExtraEnv = append(slices.Clone(env), proxy.Env()...)
	args := h.run(t, sb, b)
	sb.ExtraEnv = env
	time.Sleep(egressSettle)
	proxy.Record(t, b)
	RecordCommand(t, b, args)
	if calls.Load() == 0 {
		t.Errorf("%s sent its provider no model request", b.Harness)
	}
	RecordStorage(t, b, before, storage)
	if h.hooks {
		RecordHooks(t, b, sb)
	}
	RecordBinaryFacts(t, b)
	RecordHelpTree(t, b, sb.termaEnv(), h.program)
}

func runProfileCommand(t *testing.T, b Binary, dir string, env []string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), scenarioTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, b.Path, args...)
	cmd.Dir = dir
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s %s: %v\n%s", b.Harness, strings.Join(args, " "), err, tail(string(out), 3000))
	}
}

func isChatCompletion(r *http.Request) bool {
	return r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/chat/completions")
}

func TestGeminiProfileEgress(t *testing.T) {
	forEachGemini(t, func(t *testing.T, b Binary) {
		profileOtherOutOfBand(t, b, otherProfile{
			program:     "gemini",
			isModelCall: func(r *http.Request) bool { return strings.Contains(r.URL.Path, "enerateContent") },
			provider:    func(calls *atomic.Int32) http.Handler { return geminiProvider(calls, "", nil) },
			setup: func(sb *Sandbox, url string) {
				sb.UseGemini(url)
				editJSON(t, filepath.Join(sb.Home, ".gemini", "settings.json"), func(doc map[string]any) {
					delete(doc, "privacy")
					delete(doc, "general")
				})
				sb.setGeminiHooks(filepath.Join(strings.TrimSuffix(sb.binDir(), ":"), "terma"))
			},
			run: func(t *testing.T, sb *Sandbox, b Binary) []string {
				args := []string{"-p", profilePrompt, "--output-format", "json"}
				runProfileCommand(t, b, sb.Repo, sb.termaEnv(), args...)
				return []string{"--output-format", "json"}
			},
			exclude: []string{"<home>/.gemini/settings.json", "<home>/.gemini/trustedFolders.json"},
			kinds: []StorageKind{
				{regexp.MustCompile(`/chats/`), "transcript"},
				{regexp.MustCompile(`^<home>/\.gemini/tmp/[^/]+/logs\.json$`), "history"},
			},
			rewrite: []StorageRewrite{{regexp.MustCompile(`^(session-<time>-)[0-9a-f]{8}(\.jsonl?)$`), "${1}<id>${2}"}},
			hooks:   true,
		})
	})
}

func TestAntigravityProfileEgress(t *testing.T) {
	forEachAntigravity(t, func(t *testing.T, b Binary) {
		profileOtherOutOfBand(t, b, otherProfile{
			program:     "agy",
			isModelCall: func(r *http.Request) bool { return strings.Contains(r.URL.Path, "enerateContent") },
			provider:    func(calls *atomic.Int32) http.Handler { return antigravityProvider(calls) },
			setup: func(sb *Sandbox, url string) {
				sb.UseAntigravity(b, url)
				sb.ExtraEnv = slices.DeleteFunc(sb.ExtraEnv, func(kv string) bool { return strings.HasPrefix(kv, "AGY_CLI_DISABLE_AUTO_UPDATE=") })
				sb.setAntigravityHooks(filepath.Join(strings.TrimSuffix(sb.binDir(), ":"), "terma"))
			},
			run: func(t *testing.T, sb *Sandbox, b Binary) []string {
				args := []string{"-p", profilePrompt, "--output-format", "json"}
				runProfileCommand(t, b, sb.Repo, sb.termaEnv(), args...)
				return []string{"--output-format", "json"}
			},
			exclude: []string{"<home>/.gemini/antigravity-cli/settings.json", "<home>/.gemini/config/hooks.json"},
			kinds: []StorageKind{
				{regexp.MustCompile(`^<home>/\.gemini/antigravity-cli/brain/<uuid>/\.system_generated/logs/(?:chunks/)?transcript`), "transcript"},
				{regexp.MustCompile(`^<home>/\.gemini/antigravity-cli/conversations/.*\.db`), "database"},
				{regexp.MustCompile(`^<home>/\.gemini/antigravity-cli/builtin/`), "builtin"},
			},
			hooks: true,
		})
		RecordSigning(t, b)
	})
}

func TestOpenCodeProfileEgress(t *testing.T) {
	forEachOpenCode(t, func(t *testing.T, b Binary, _ bool) {
		profileOtherOutOfBand(t, b, otherProfile{
			program:     "opencode",
			isModelCall: isChatCompletion,
			provider:    openAIChatProvider,
			setup: func(sb *Sandbox, url string) {
				sb.UseOpenCodeProvider(url)
				editJSON(t, filepath.Join(sb.Home, ".config", "opencode", "opencode.json"), func(doc map[string]any) {
					delete(doc, "autoupdate")
					delete(doc, "share")
				})
			},
			run: func(t *testing.T, sb *Sandbox, b Binary) []string {
				sb.OpenCodeRun(b, sb.Repo, "", profilePrompt)
				return openCodeRunArgs(b, "<repo>", false)
			},
			exclude: []string{"<home>/.config/opencode/opencode.json"},
			kinds: []StorageKind{
				{regexp.MustCompile(`/storage/(session|message|part)/`), "transcript"},
				{regexp.MustCompile(`opencode[^/]*\.db`), "database"},
			},
		})
	})
}

func TestPiProfileEgress(t *testing.T) {
	forEachPi(t, func(t *testing.T, b Binary) {
		profileOtherOutOfBand(t, b, otherProfile{
			program:     "pi",
			isModelCall: isChatCompletion,
			provider:    openAIChatProvider,
			setup:       func(sb *Sandbox, url string) { sb.UsePiProvider(url) },
			run: func(t *testing.T, sb *Sandbox, b Binary) []string {
				args := []string{"-p", "--model", "fake/m"}
				runProfileCommand(t, b, sb.Repo, append(sb.termaEnv(), "PI_CODING_AGENT_DIR="+sb.piAgentDir()), append(args, profilePrompt)...)
				return args
			},
			exclude: []string{"<home>/.pi/agent/models.json"},
			kinds:   []StorageKind{{regexp.MustCompile(`/sessions/.*\.jsonl$`), "transcript"}},
		})
	})
}

func TestOmpProfileEgress(t *testing.T) {
	forEachOmp(t, func(t *testing.T, b Binary) {
		profileOtherOutOfBand(t, b, otherProfile{
			program:     "omp",
			isModelCall: isChatCompletion,
			provider:    openAIChatProvider,
			setup:       func(sb *Sandbox, url string) { sb.UseOmpProvider(url) },
			run: func(t *testing.T, sb *Sandbox, b Binary) []string {
				sb.OmpRun(b, sb.Repo, profilePrompt)
				return []string{"--model", "fake/m"}
			},
			exclude: []string{"<home>/.omp/agent/models.yml"},
			kinds:   []StorageKind{{regexp.MustCompile(`/sessions/.*\.jsonl$`), "transcript"}},
		})
	})
}

func TestHermesProfileEgress(t *testing.T) {
	forEachHermes(t, func(t *testing.T, b Binary) {
		profileOtherOutOfBand(t, b, otherProfile{
			program:     "hermes",
			isModelCall: isChatCompletion,
			provider:    func(calls *atomic.Int32) http.Handler { return hermesProvider(calls, "", nil) },
			setup: func(sb *Sandbox, url string) {
				sb.UseHermes(url)
				sb.PrepareHermesHome()
			},
			run: func(t *testing.T, sb *Sandbox, b Binary) []string {
				sb.HermesRun(b, sb.Repo, profilePrompt)
				return []string{"chat", "-Q", "--yolo"}
			},
			exclude: []string{"<home>/.hermes/config.yaml"},
			kinds:   []StorageKind{{regexp.MustCompile(`^<home>/\.hermes/sessions/`), "transcript"}},
		})
	})
}

func TestDshProfileEgress(t *testing.T) {
	forEachDsh(t, func(t *testing.T, b Binary) {
		profileOtherOutOfBand(t, b, otherProfile{
			program:     "dsh",
			isModelCall: isClaudeModelCall,
			provider:    func(calls *atomic.Int32) http.Handler { return claudeWorkloadProvider(calls, nil, false) },
			setup: func(sb *Sandbox, url string) {
				sb.UseDsh(url)
				sb.ExtraEnv = slices.DeleteFunc(sb.ExtraEnv, func(kv string) bool { return strings.HasPrefix(kv, "DSH_TELEMETRY_MODE=") })
			},
			run: func(t *testing.T, sb *Sandbox, b Binary) []string {
				sb.DshRun(b, sb.Repo, profilePrompt)
				return []string{"headless"}
			},
			kinds: []StorageKind{{regexp.MustCompile(`/sessions/session-<uuid>\.json$`), "transcript"}},
		})
	})
}

func TestCopilotProfileEgress(t *testing.T) {
	forEachCopilotBuild(t, func(t *testing.T, b Binary) {
		profileOtherOutOfBand(t, b, otherProfile{
			program:     "copilot",
			isModelCall: isClaudeModelCall,
			provider:    func(calls *atomic.Int32) http.Handler { return claudeProbeProvider(calls, nil, nil) },
			setup: func(sb *Sandbox, url string) {
				sb.ExtraEnv = append(sb.ExtraEnv, slices.DeleteFunc(copilotFixtureEnv(sb, url), func(kv string) bool {
					return strings.HasPrefix(kv, "COPILOT_AUTO_UPDATE=")
				})...)
			},
			run: func(t *testing.T, sb *Sandbox, b Binary) []string {
				runProfileCommand(t, b, sb.Repo, sb.termaEnv(), "-p", profilePrompt)
				return []string{"-p"}
			},
			kinds: []StorageKind{{regexp.MustCompile(`^<home>/\.copilot/session-state/`), "transcript"}},
		})
	})
}

func TestCopilotProfileTelemetry(t *testing.T) {
	forEachCopilotBuild(t, func(t *testing.T, b Binary) {
		track(t)
		sb := New(t, Isolated)
		front := TimeReceiver(t, sb.Receiver)
		var hold HoldFirst
		var calls atomic.Int32
		provider := httptest.NewServer(hold.Wrap(telemetryHold, isClaudeModelCall, claudeProbeProvider(&calls, nil, nil)))
		defer provider.Close()
		sb.ExtraEnv = append(sb.ExtraEnv, copilotFixtureEnv(sb, provider.URL)...)
		sb.ExtraEnv = append(sb.ExtraEnv, "COPILOT_OTEL_ENABLED=true", "OTEL_EXPORTER_OTLP_ENDPOINT="+front.URL,
			"OTEL_EXPORTER_OTLP_PROTOCOL=http/json", "OTEL_INSTRUMENTATION_GENAI_CAPTURE_MESSAGE_CONTENT=true")
		PlaceSandbox(t, b, sb)
		Placeholder(t, b, provider.URL, "<provider>")
		Placeholder(t, b, front.URL, "<receiver>")
		RecordCommand(t, b, []string{"-p"})
		runProfileCommand(t, b, sb.Repo, sb.termaEnv(), "-p", profilePrompt)
		time.Sleep(egressSettle)
		RecordTelemetry(t, b, front, hold.Answered())
	})
}

func TestCopilotProfileBinary(t *testing.T) {
	if !Enabled() {
		t.Skip("live tests run only with TERMA_E2E=1")
	}
	for _, b := range CopilotBinaries(t) {
		t.Run(b.Label(), func(t *testing.T) {
			scenarioOfBuild(t, b)
			track(t)
			home := t.TempDir()
			RecordBinaryFacts(t, b)
			RecordSigning(t, b)
			RecordHelpTree(t, b, []string{"HOME=" + home, "COPILOT_HOME=" + filepath.Join(home, ".copilot"), "PATH=" + os.Getenv("PATH")}, "copilot")
			Placeholder(t, b, home, "<home>")
		})
	}
}

func TestGeminiProfileTelemetry(t *testing.T) {
	forEachGemini(t, func(t *testing.T, b Binary) {
		track(t)
		sb := New(t, Isolated)
		front := TimeReceiver(t, sb.Receiver)
		var hold HoldFirst
		var calls atomic.Int32
		isModelCall := func(r *http.Request) bool { return strings.Contains(r.URL.Path, "enerateContent") }
		provider := httptest.NewServer(hold.Wrap(telemetryHold, isModelCall, geminiProvider(&calls, "", nil)))
		defer provider.Close()
		sb.UseGemini(provider.URL)
		sb.UseGeminiDirect()
		repointExporter(t, filepath.Join(sb.Home, ".gemini", "settings.json"), sb.Receiver.URL(), front.URL)
		PlaceSandbox(t, b, sb)
		Placeholder(t, b, provider.URL, "<provider>")
		Placeholder(t, b, front.URL, "<receiver>")
		args := []string{"--output-format", "json"}
		RecordCommand(t, b, args)
		runProfileCommand(t, b, sb.Repo, sb.termaEnv(), append([]string{"-p", profilePrompt}, args...)...)
		time.Sleep(egressSettle)
		RecordTelemetry(t, b, front, hold.Answered())
	})
}
