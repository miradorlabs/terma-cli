package e2e

import (
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func (sb *Sandbox) relayPID() int { return recordedPID(filepath.Join(sb.TermaConfig, "relay")) }

// The relay as a launchd service (terma relay daemon install), for real: the
// service manager keeps it up — a killed relay is back without any hook — and it is
// already listening when an agent starts, so Codex's first event, which precedes every
// hook and is never retried, arrives too. Removing the service stops it.
func TestRelayDaemon(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the service test drives launchd")
	}
	forEachCodex(t, func(t *testing.T, b Binary, _ bool) {
		ProvesAll(t, b, "relay.daemon")
		track(t)
		t.Setenv("OPENAI_API_KEY", "synthetic-telemetry-key")
		sb := New(t, Isolated, WithCodex(b))
		sb.UseRelay(RelayOptions{Content: true})
		plists := func() []string {
			p, _ := filepath.Glob(filepath.Join(sb.Home, "Library", "LaunchAgents", "ai.terma.relay*.plist"))
			return p
		}
		sb.terma(sb.Repo, "relay", "daemon", "install")
		t.Cleanup(func() { sb.terma(sb.Repo, "relay", "daemon", "remove") })
		if len(plists()) != 1 {
			t.Fatalf("install wrote no service definition under %s", sb.Home)
		}
		if !sb.waitRelay(20 * time.Second) {
			t.Fatal("the service never started the relay")
		}
		first := sb.relayPID()
		if first == 0 {
			t.Fatal("no relay pid")
		}
		_ = syscall.Kill(first, syscall.SIGKILL)
		deadline := time.Now().Add(30 * time.Second)
		for (sb.relayPID() == first || !sb.waitRelay(time.Second)) && time.Now().Before(deadline) {
			time.Sleep(500 * time.Millisecond)
		}
		if sb.relayPID() == first {
			t.Fatal("launchd did not restart a killed relay")
		}
		var calls atomic.Int32
		provider := httptest.NewServer(codexTelemetryProvider(t, &calls))
		defer provider.Close()
		run := sb.CodexExec(RouteAPIKey, telemetryPrompt, fixtureCodexArgs(provider.URL)...)
		awaitTelemetry(t, sb, func(r contractReporter, e telemetryEvidence) {
			checkCodexTelemetry(r, e, run.ThreadID, sb.ProjectID, false, true)
			checkOnlyClaimed(r, e, run.ThreadID, sb.ProjectID, "conversation.id", "thread_id")
		})
		c := sb.RelayStats()
		noteRelayStats(t.Name(), c)
		failUnclassified(t, c)
		sb.terma(sb.Repo, "relay", "daemon", "remove")
		if p := plists(); len(p) > 0 {
			t.Fatalf("the service definition outlived its removal: %v", p)
		}
		for deadline := time.Now().Add(15 * time.Second); sb.waitRelay(200*time.Millisecond) && time.Now().Before(deadline); {
			time.Sleep(300 * time.Millisecond)
		}
		if sb.waitRelay(time.Second) {
			t.Fatal("the relay kept running after the service was removed")
		}
	})
}
