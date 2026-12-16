package e2e

import (
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	globalDefault = "p-default"
	globalKnown   = "p-known"
)

func (sb *Sandbox) UseGlobalSetup(agents string) *Account {
	t := sb.T
	t.Helper()
	acct := sb.StartAccount()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	sb.relayAddr = ln.Addr().String()
	_ = ln.Close()
	sb.relayed = true
	acct.global.Store(true)
	out := sb.Setup(nil, "--harness", agents)
	if !setupSaysGlobal(out) {
		blockChecks(t, "Terma setup did not confirm global mode")
		t.Fatalf("setup did not enter global mode:\n%s", out)
	}
	if !strings.Contains(oneLine(out), "this machine reported to your organization") {
		blockChecks(t, "Terma setup did not report a check-in")
		t.Errorf("setup did not report its check-in:\n%s", out)
	}
	checkedIn := len(sb.Receiver.WaitLogs(time.Second, func(l LogRecord) bool {
		return l.EventName == "terma.relay.heartbeat" && l.Attrs["terma.relay.heartbeat.reason"] == "setup"
	})) > 0
	if !checkedIn {
		blockChecks(t, "No setup check-in reached the test receiver")
		t.Error("the ingest received no setup check-in")
	}
	sb.StopRelay()
	sb.StartRelay()
	t.Cleanup(sb.StopRelay)
	return acct
}

var globalSummary = regexp.MustCompile(`(?i)\bcollects every session\b[^.]*\bon this machine\b`)

func setupSaysGlobal(out string) bool { return globalSummary.MatchString(oneLine(out)) }

func oneLine(out string) string { return strings.Join(strings.Fields(out), " ") }

func (sb *Sandbox) newRepo(name, remote string) string {
	dir := filepath.Join(sb.Dir, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		sb.T.Fatal(err)
	}
	sb.gitIn(dir, "init", "-q", "-b", "main")
	sb.gitIn(dir, "config", "user.email", "live@terma.test")
	sb.gitIn(dir, "config", "user.name", "Terma Live")
	sb.gitIn(dir, "config", "commit.gpgsign", "false")
	if remote != "" {
		sb.gitIn(dir, "remote", "add", "origin", remote)
	}
	return dir
}

func (sb *Sandbox) commitByHand(dir, file string) string {
	t := sb.T
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, file)); err != nil {
		t.Fatalf("the agent did not write %s: %v", file, err)
	}
	run := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(sb.termaEnv(), "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	run("add", file)
	run("commit", "-q", "-m", "work in "+filepath.Base(dir))
	return run("log", "-1", "--format=%B")
}

func projectOfSession(sb *Sandbox, sid string) map[string]int {
	projects := map[string]int{}
	agent := func(l LogRecord) bool {
		return l.Attrs["session.id"] == sid && l.Resource["service.name"] != "terma-cli"
	}
	sb.Receiver.WaitLogs(60*time.Second, agent)
	time.Sleep(2 * time.Second)
	for _, l := range sb.Receiver.Logs() {
		if agent(l) {
			projects[l.Resource["mirador.project.id"]]++
		}
	}
	return projects
}

func placementProblem(t *testing.T, place string, got map[string]int) {
	where := "in a repository"
	if place == "outside-any-repository" {
		where = "outside a repository"
	}
	if len(got) == 0 {
		checkFailure(t, "No session telemetry arrived for work "+where)
	} else {
		checkFailure(t, "Session telemetry for work "+where+" reached an unexpected project")
	}
}

type commitStamp struct{ place, session, message string }

func TestGlobalModeClaude(t *testing.T) {
	forEachClaude(t, func(t *testing.T, b Binary, _ bool) {
		track(t)
		var commits []commitStamp
		wantCommits := 0
		t.Run("placement", func(t *testing.T) {
			ProvesAll(t, b, "global.placement")
			t.Setenv("ANTHROPIC_API_KEY", "synthetic-telemetry-key")
			sb := New(t, Isolated, WithClaude(b), WithProject(globalDefault))
			sb.UseGlobalSetup("claude")
			if t.Failed() {
				return
			}

			known := sb.newRepo("known", "git@github.com:org/known.git")
			unknown := sb.newRepo("unknown", "https://gitlab.example/me/side.git")
			scratch := filepath.Join(sb.Dir, "scratch")
			_ = os.MkdirAll(scratch, 0o700)

			for _, place := range []struct {
				name, dir, want string
				commit          bool
			}{
				{"bound", sb.Repo, globalDefault, true},
				{"known-remote", known, globalDefault, true},
				{"unknown-remote", unknown, globalDefault, true},
				{"outside-any-repository", scratch, globalDefault, false},
			} {
				if place.commit {
					wantCommits++
				}
				t.Run(place.name, func(t *testing.T) {
					file := place.name + ".txt"
					var calls atomic.Int32
					provider := httptest.NewServer(claudeScriptedProvider(&calls, []map[string]any{
						{"name": "Write", "input": map[string]any{"file_path": filepath.Join(place.dir, file), "content": "written by the agent\n"}},
					}))
					defer provider.Close()
					sb.ClaudeBaseURL = provider.URL
					_, sid := sb.ClaudeHeadlessIn(place.dir, RouteAPIKey, "Write the file.", "--max-turns", "3", "--tools", "Write", "--allowedTools", "Write")
					got := projectOfSession(sb, sid)
					if len(got) != 1 || got[place.want] == 0 {
						placementProblem(t, place.name, got)
						t.Errorf("session %s in %s filed under %v, want only %s", sid, place.name, got, place.want)
					}
					if place.commit {
						msg := sb.commitByHand(place.dir, file)
						commits = append(commits, commitStamp{place.name, sid, msg})
					}
					if starts := sb.Delivered("terma.session.start", sid, 30*time.Second); len(starts) != 1 {
						checkFailure(t, "The session start was missing or duplicated")
						t.Errorf("session %s in %s was announced %d times, want once", sid, place.name, len(starts))
					} else if got := starts[0].Resource["mirador.project.id"] + starts[0].Attrs["mirador.project.id"]; !strings.Contains(got, place.want) {
						t.Logf("session start in %s: resource %v attrs %v", place.name, starts[0].Resource, starts[0].Attrs)
					}
				})
			}
			sb.checkSentAsPerson(t, globalDefault)
			sb.StopRelay()
			c := sb.RelayStats()
			noteRelayStats(t, c)
			if n := sum(c, "dropped.unclaimed"); n > 0 {
				checkFailure(t, "The relay dropped records without a project")
				t.Errorf("global mode dropped %d unclaimed records: %v", n, c)
			}
		})
		t.Run("commits", func(t *testing.T) {
			ProvesAll(t, b, "global.commits")
			if wantCommits == 0 || len(commits) != wantCommits {
				SkipBuild(t, "The test did not create all repository commits")
			}
			for _, c := range commits {
				if !strings.Contains(c.message, "Agent-Session-Id: "+c.session) {
					checkFailure(t, "A commit was missing its session ID")
					t.Errorf("the commit in %s is not stamped with its session %s:\n%s", c.place, c.session, c.message)
				}
			}
		})
	})
}

func TestGlobalModeCodex(t *testing.T) {
	forEachCodex(t, func(t *testing.T, b Binary, _ bool) {
		ProvesAll(t, b, "global.placement")
		track(t)
		t.Setenv("OPENAI_API_KEY", "synthetic-telemetry-key")
		sb := New(t, Isolated, WithCodex(b), WithProject(globalDefault))
		sb.UseGlobalSetup("codex")
		unknown := sb.newRepo("unknown", "https://gitlab.example/me/side.git")
		scratch := filepath.Join(sb.Dir, "scratch")
		_ = os.MkdirAll(scratch, 0o700)
		for _, place := range []struct{ name, dir string }{{"unknown-remote", unknown}, {"outside-any-repository", scratch}} {
			t.Run(place.name, func(t *testing.T) {
				var calls atomic.Int32
				provider := httptest.NewServer(codexTelemetryProvider(t, &calls))
				defer provider.Close()
				sb.WorkDir = place.dir
				run := sb.CodexExec(RouteAPIKey, telemetryPrompt, fixtureCodexArgs(provider.URL)...)
				got := map[string]int{}
				agent := func(l LogRecord) bool { return l.Attrs["conversation.id"] == run.ThreadID }
				sb.Receiver.WaitLogs(60*time.Second, agent)
				time.Sleep(2 * time.Second)
				for _, l := range sb.Receiver.Logs() {
					if agent(l) {
						got[l.Resource["mirador.project.id"]]++
					}
				}
				if len(got) != 1 || got[globalDefault] == 0 {
					placementProblem(t, place.name, got)
					t.Errorf("thread %s in %s filed under %v, want only %s", run.ThreadID, place.name, got, globalDefault)
				}
			})
		}
		sb.StopRelay()
		c := sb.RelayStats()
		noteRelayStats(t, c)
		for _, k := range []string{"dropped.unclaimed_expired.metrics", "dropped.no_session_id.metrics", "dropped.no_session_process.metrics"} {
			if c[k] > 0 {
				checkFailure(t, "The relay dropped Codex metrics without a session")
				t.Errorf("global mode dropped Codex metrics (%s): %v", k, c)
			}
		}
		if c["forwarded.metrics"] == 0 {
			checkFailure(t, "No Codex metrics reached the default project")
			t.Errorf("no Codex metric reached the default project: %v", c)
		}
	})
}

func machineOnly(t *testing.T) {
	t.Helper()
	if os.Getenv("TERMA_MACHINE") != "1" {
		t.Skip("writes the machine's system configuration: runs only under `make machines`")
	}
}

func (sb *Sandbox) deployManaged() {
	t := sb.T
	t.Helper()
	out := filepath.Join(sb.Dir, "managed")
	sb.terma(sb.Home, "setup", "--managed-config", out, "--managed-terma", sb.Terma)
	for from, to := range map[string]string{
		"codex-requirements.toml":      "/etc/codex/requirements.toml",
		"claude-managed-settings.json": "/etc/claude-code/managed-settings.json",
	} {
		data, err := os.ReadFile(filepath.Join(out, from))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(to, data, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(to) })
	}
}

func TestGlobalModeManagedConfig(t *testing.T) {
	machineOnly(t)
	forEachCodex(t, func(t *testing.T, b Binary, _ bool) {
		ProvesAll(t, b, "global.managed")
		track(t)
		t.Setenv("OPENAI_API_KEY", "synthetic-telemetry-key")
		sb := New(t, Isolated, WithCodex(b), WithProject(globalDefault))
		sb.deployManaged()
		sb.UseGlobalSetup("claude,codex")
		for _, f := range []string{filepath.Join(sb.CodexHome, "hooks.json"), filepath.Join(sb.ClaudeConfig, "settings.json")} {
			if data, _ := os.ReadFile(f); strings.Contains(string(data), "hook --user") {
				checkFailure(t, "Setup installed user hooks alongside organization-managed hooks")
				t.Errorf("setup wrote per-user hooks beside the managed ones: %s", f)
			}
		}
		scratch := filepath.Join(sb.Dir, "scratch")
		_ = os.MkdirAll(scratch, 0o700)
		var calls atomic.Int32
		provider := httptest.NewServer(codexTelemetryProvider(t, &calls))
		defer provider.Close()
		sb.WorkDir = scratch
		sb.CodexHooksUntrusted = true
		run := sb.CodexExec(RouteAPIKey, telemetryPrompt, fixtureCodexArgs(provider.URL)...)
		got := map[string]int{}
		agent := func(l LogRecord) bool { return l.Attrs["conversation.id"] == run.ThreadID }
		sb.Receiver.WaitLogs(60*time.Second, agent)
		time.Sleep(2 * time.Second)
		for _, l := range sb.Receiver.Logs() {
			if agent(l) {
				got[l.Resource["mirador.project.id"]]++
			}
		}
		if len(got) != 1 || got[globalDefault] == 0 {
			placementProblem(t, "outside-any-repository", got)
			t.Errorf("thread %s filed under %v, want only %s: the managed hooks did not claim it", run.ThreadID, got, globalDefault)
		}
		if starts := sb.Delivered("terma.session.start", run.ThreadID, 30*time.Second); len(starts) != 1 {
			checkFailure(t, "Managed hooks reported a missing or duplicate session start")
			t.Errorf("thread announced %d times, want once", len(starts))
		}
	})
}
