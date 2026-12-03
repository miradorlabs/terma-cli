package e2e

import (
	"context"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

const profilePrompt = "Say hello. TERMA_PROFILE"

func TestClaudeProfile(t *testing.T) {
	forEachClaude(t, func(t *testing.T, b Binary, _ bool) {
		track(t)
		t.Setenv("ANTHROPIC_API_KEY", "synthetic-telemetry-key")
		sb := New(t, Isolated, WithClaude(b))
		var calls atomic.Int32
		provider := httptest.NewServer(CaptureProvider(t, b, claudeWorkloadProvider(&calls, nil, false)))
		defer provider.Close()
		sb.ClaudeBaseURL = provider.URL
		PlaceSandbox(t, b, sb)
		Placeholder(t, b, provider.URL, "<provider>")
		Placeholder(t, b, profilePrompt, "<prompt>")
		session := uuid.NewString()
		args := []string{"--output-format", "json", "--max-turns", "1", "--session-id", session}
		RecordCommand(t, b, args)
		storage := sb.claudeStorage(session)
		before := SnapshotFiles(storage.Roots...)
		ctx, cancel := context.WithTimeout(context.Background(), scenarioTimeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, sb.claudeLauncher(), append([]string{"-p", profilePrompt}, args...)...)
		cmd.Dir = sb.workDir()
		cmd.Env = sb.claudeEnv(RouteAPIKey)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("claude -p: %v\n%s", err, out)
		}
		if calls.Load() == 0 {
			t.Fatal("Claude Code sent its provider no message request")
		}
		RecordStorage(t, b, before, storage)
		RecordHooks(t, b, sb)
		RecordBinaryFacts(t, b)
		RecordHelpTree(t, b, sb.claudeEnv(RouteAPIKey), "claude")
		RecordSigning(t, b)
	})
}

func TestClaudeProfileBinary(t *testing.T) {
	forEachClaude(t, func(t *testing.T, b Binary, _ bool) {
		track(t)
		RecordBinaryFacts(t, b)
		RecordSigning(t, b)
	})
}

func TestCodexProfile(t *testing.T) {
	forEachCodex(t, func(t *testing.T, b Binary, _ bool) {
		track(t)
		t.Setenv("OPENAI_API_KEY", "synthetic-telemetry-key")
		sb := New(t, Isolated, WithCodex(b))
		sb.prepareCodex(RouteAPIKey)
		var calls atomic.Int32
		provider := httptest.NewServer(CaptureProvider(t, b, codexWorkloadProvider(&calls, nil)))
		defer provider.Close()
		PlaceSandbox(t, b, sb)
		Placeholder(t, b, provider.URL, "<provider>")
		Placeholder(t, b, profilePrompt, "<prompt>")
		args := codexProfileArgs(b, sb, provider.URL)
		RecordCommand(t, b, args)
		before := SnapshotFiles(sb.codexStorage("").Roots...)
		ctx, cancel := context.WithTimeout(context.Background(), scenarioTimeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, b.Path, append(args, profilePrompt)...)
		cmd.Dir = sb.workDir()
		cmd.Env = sb.codexEnv(RouteAPIKey)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("codex exec: %v\n%s", err, out)
		}
		if calls.Load() == 0 {
			t.Fatal("Codex sent its provider no responses request")
		}
		RecordStorage(t, b, before, sb.codexStorage(codexThread(out)))
		RecordHooks(t, b, sb)
		RecordBinaryFacts(t, b)
		RecordHelpTree(t, b, sb.codexEnv(RouteAPIKey), "codex")
		RecordSigning(t, b)
	})
}

func codexExecHelp(b Binary, env []string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, b.Path, "exec", "--help")
	cmd.Env = env
	out, _ := cmd.CombinedOutput()
	return string(out)
}

var (
	codexFlagsMu sync.Mutex
	codexFlags   = map[string][]string{}
)

func codexOptionalFlags(sb *Sandbox) []string {
	codexFlagsMu.Lock()
	defer codexFlagsMu.Unlock()
	if flags, ok := codexFlags[sb.Codex.Path]; ok {
		return flags
	}
	help := codexExecHelp(sb.Codex, sb.codexEnv(RouteAPIKey))
	flags := []string{}
	for _, flag := range []string{"--skip-git-repo-check", "--dangerously-bypass-hook-trust"} {
		if strings.Contains(help, flag) {
			flags = append(flags, flag)
		}
	}
	codexFlags[sb.Codex.Path] = flags
	return flags
}
