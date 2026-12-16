package e2e

import (
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
)

func TestT3Profile(t *testing.T) {
	forEachT3(t, func(t *testing.T, b Binary) {
		track(t)
		sb := t3Sandbox(t)
		var codexCalls, claudeCalls atomic.Int32
		codex := httptest.NewServer(CaptureProvider(t, b, replyingCodexProvider(&codexCalls)))
		defer codex.Close()
		claude := httptest.NewServer(CaptureProbe(t, b, "first-turn-claude", claudeWorkloadProvider(&claudeCalls, nil, false)))
		defer claude.Close()
		sb.UseCodexConfigFile(codex.URL)
		x := sb.StartT3(b, "ANTHROPIC_BASE_URL="+claude.URL, "ANTHROPIC_API_KEY=synthetic-telemetry-key")
		defer x.Stop()
		PlaceSandbox(t, b, sb)
		placeUnresolved(t, b, sb)
		Placeholder(t, b, codex.URL, "<codex-provider>")
		Placeholder(t, b, claude.URL, "<claude-provider>")
		Placeholder(t, b, profilePrompt, "<prompt>")
		args := slices.Clone(x.cmd.Args[1:])
		if i := slices.Index(args, "--port"); i >= 0 {
			args[i+1] = "<port>"
		}
		RecordCommand(t, b, args)
		RecordNote(t, b, "The main request shows Codex. The Claude Code first turn and both agent versions are under behavior.")
		RecordProbe(t, b, "orchestration", map[string]string{"api": x.apiVersion, "codex": sb.Codex.Version, "claude": sb.Claude.Version})
		repo := x.Project(sb.Repo)
		x.Turn(repo, T3Codex, profilePrompt)
		x.Turn(repo, T3Claude, profilePrompt)
		if codexCalls.Load() == 0 || claudeCalls.Load() == 0 {
			t.Fatalf("T3 provider requests from Codex %d, Claude Code %d", codexCalls.Load(), claudeCalls.Load())
		}
		RecordHooks(t, b, sb)
		RecordBinaryFacts(t, b)
		RecordHelp(t, b, x.env, "--help")
		RecordHelp(t, b, x.env, "serve", "--help")
	})
}
