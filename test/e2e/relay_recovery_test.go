package e2e

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

var relayCompare = os.Getenv("TERMA_E2E_RELAY_COMPARE") == "1"

const midTurnPause = 8 * time.Second

type relayDisruption struct {
	name string
	stop func(t *testing.T, sb *Sandbox, pid int)
}

var relayDisruptions = []relayDisruption{
	{"killed", func(t *testing.T, _ *Sandbox, pid int) {
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
			t.Errorf("kill relay %d: %v", pid, err)
		}
	}},
	{"replaced", func(t *testing.T, sb *Sandbox, pid int) {
		dir := filepath.Join(sb.TermaConfig, "relay")
		if err := os.WriteFile(filepath.Join(dir, "replace"), []byte(strconv.Itoa(pid)+"\n"), 0o600); err != nil {
			t.Errorf("ask relay %d to make way: %v", pid, err)
			return
		}
		if sb.serviceRelay {
			return
		}
		log, err := os.OpenFile(filepath.Join(dir, "daemon.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Error(err)
			return
		}
		follower := exec.Command(sb.Terma, "relay", "run", "--quiet", "--launch", "hook", "--follow")
		follower.Env, follower.Dir = sb.termaEnv(), sb.Repo
		follower.Stdout, follower.Stderr = log, log
		if err := follower.Start(); err != nil {
			t.Errorf("start the follower: %v", err)
			_ = log.Close()
			return
		}
		go func() { _ = follower.Wait(); _ = log.Close() }()
		t.Cleanup(func() { _ = follower.Process.Kill() })
	}},
}

func (sb *Sandbox) disruptMidTurn(h http.Handler, isModel func(*http.Request) bool, d relayDisruption) (http.Handler, *atomic.Int64) {
	t := sb.T
	var requests atomic.Int32
	var stopped atomic.Int64
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isModel(r) && requests.Add(1) == 2 {
			pid := recordedPID(filepath.Join(sb.TermaConfig, "relay"))
			if pid <= 0 || !sb.waitRelay(time.Second) {
				t.Errorf("no relay running at the second model request (pid %d)", pid)
			} else {
				d.stop(t, sb, pid)
				stopped.Store(int64(pid))
			}
			time.Sleep(midTurnPause)
		}
		h.ServeHTTP(w, r)
	}), &stopped
}

func (sb *Sandbox) checkRelayAfter(stopped *atomic.Int64) {
	t := sb.T
	t.Helper()
	if stopped.Load() == 0 {
		t.Fatal("the relay was never stopped mid-turn")
	}
	if !sb.waitRelay(10 * time.Second) {
		t.Fatal("no relay runs after the one stopped mid-turn")
	}
}

var relayLaunches = []struct {
	name string
	opts RelayOptions
}{{"hook", RelayOptions{}}, {"launchd", RelayOptions{Service: Launchd}}, {"systemd", RelayOptions{Service: Systemd}}}

func midTurnCases(t *testing.T, b Binary, run func(t *testing.T, opts RelayOptions, d relayDisruption)) {
	for _, l := range relayLaunches {
		for _, d := range relayDisruptions {
			proven := l.name == "hook" && d.name == "replaced"
			if !proven && !relayCompare {
				continue
			}
			t.Run(l.name+"/"+d.name, func(t *testing.T) {
				if proven {
					Proves(t, b.Harness, b.Version, "relay.replaced_mid_turn")
				}
				run(t, l.opts, d)
			})
		}
	}
}

func claudeModelRequest(r *http.Request) bool { return strings.HasPrefix(r.URL.Path, "/v1/messages") }

func codexModelRequest(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, "/responses") }

func TestRelayClaudeMidTurn(t *testing.T) {
	forEachClaude(t, func(t *testing.T, b Binary, _ bool) {
		midTurnCases(t, b, func(t *testing.T, opts RelayOptions, d relayDisruption) {
			track(t)
			t.Setenv("ANTHROPIC_API_KEY", "synthetic-telemetry-key")
			sb := New(t, Isolated, WithClaude(b))
			sb.UseRelay(opts)
			sb.logHookRelayOnFailure()
			var calls atomic.Int32
			h, stopped := sb.disruptMidTurn(claudeTelemetryProvider(&calls), claudeModelRequest, d)
			provider := httptest.NewServer(h)
			defer provider.Close()
			sb.ClaudeBaseURL = provider.URL
			_, sid := sb.ClaudeHeadless(RouteAPIKey, telemetryPrompt, "--max-turns", "3", "--tools", "Bash", "--allowedTools", "Bash")
			sb.checkRelayAfter(stopped)
			awaitTelemetry(t, sb, func(r contractReporter, e telemetryEvidence) {
				checkClaudeTelemetry(r, e, sid, sb.ProjectID, true)
			})
			sb.StopRelay()
			c := sb.RelayStats()
			noteRelayStats(t.Name(), c)
			failUnclassified(t, c)
		})
	})
}

func TestRelayCodexMidTurn(t *testing.T) {
	forEachCodex(t, func(t *testing.T, b Binary, _ bool) {
		midTurnCases(t, b, func(t *testing.T, opts RelayOptions, d relayDisruption) {
			track(t)
			t.Setenv("OPENAI_API_KEY", "synthetic-telemetry-key")
			sb := New(t, Isolated, WithCodex(b))
			sb.UseRelay(opts)
			sb.logHookRelayOnFailure()
			var calls atomic.Int32
			h, stopped := sb.disruptMidTurn(codexTelemetryProvider(t, &calls), codexModelRequest, d)
			provider := httptest.NewServer(h)
			defer provider.Close()
			run := sb.CodexExec(RouteAPIKey, telemetryPrompt, fixtureCodexArgs(provider.URL)...)
			t.Cleanup(func() {
				if t.Failed() {
					t.Logf("Codex stdout:\n%s\nCodex stderr:\n%s", run.Stdout, run.Stderr)
				}
			})
			sb.checkRelayAfter(stopped)
			awaitTelemetry(t, sb, func(r contractReporter, e telemetryEvidence) {
				checkCodexTelemetry(r, e, run.ThreadID, sb.ProjectID, true, true)
			})
			sb.StopRelay()
			c := sb.RelayStats()
			noteRelayStats(t.Name(), c)
			failUnclassified(t, c)
		})
	})
}
