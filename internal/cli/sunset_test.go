package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/relay/service"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func failOnAnyBackendRequest(t *testing.T) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		t.Errorf("unexpected backend request: %s %s", r.Method, r.URL.String())
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func seedActiveSetup(t *testing.T, srv *httptest.Server) (configDir, stateDir string) {
	t.Helper()
	configDir, stateDir = t.TempDir(), t.TempDir()
	useDirs(t, configDir, stateDir)
	if err := config.UpdateProfile(configDir, config.DefaultProfile, func(p *config.Profile) {
		p.APIURL = srv.URL
		p.AuthURL = srv.URL
		p.AppURL = srv.URL
		p.OTLPURL = srv.URL
		p.OrganizationID = "org-1"
		p.Team = "team-1"
		p.Harnesses = testApp.agents.Names()
	}); err != nil {
		t.Fatal(err)
	}
	if err := config.WritePolicy(stateDir, config.Policy{
		Mode:      config.ModeGlobal,
		TeamID:    "team-1",
		Revision:  1,
		FetchedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(claim.TokenPath(stateDir)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claim.TokenPath(stateDir), []byte("0123456789abcdef0123456789abcdef0123456789abcdef\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := spool.Open(filepath.Join(stateDir, spool.Dir))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Append(spool.Event{
		Time:  time.Now(),
		Name:  "terma.session.start",
		Attrs: map[string]any{"terma.project.id": "team-1"},
	}); err != nil {
		t.Fatal(err)
	}
	return configDir, stateDir
}

func TestDoctorAndStatusReportSunsetWithoutBackendCalls(t *testing.T) {
	srv, hits := failOnAnyBackendRequest(t)
	seedActiveSetup(t, srv)

	for _, cmd := range []string{"doctor", "status"} {
		out, err := runTerma(t, cmd)
		if code, ok := exitCodeOf(err); !ok || code != 1 {
			t.Fatalf("terma %s: err = %v, want exit code 1\n%s", cmd, err, out)
		}
		for _, want := range []string{
			"0.3.x",
			"deprecated",
			"telemetry is disabled",
			"upgrade to the latest terma CLI for personal orgs",
			"terma setup",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("terma %s output missing %q:\n%s", cmd, want, out)
			}
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("backend received %d requests, want 0", hits.Load())
	}
}

func TestSunsetCommandsFailWithoutBackendCalls(t *testing.T) {
	srv, hits := failOnAnyBackendRequest(t)
	seedActiveSetup(t, srv)

	cases := [][]string{
		{"setup", "--yes", "--no-browser"},
		{"login", "--yes", "--no-browser"},
		{"switch", "--yes", "--no-browser"},
		{"update"},
		{"update", "--check"},
		{"update", "--force"},
		{"update", "--auto", "on"},
		{"relay", "setup", "--no-start"},
		{"relay", "daemon", "install"},
	}
	for _, args := range cases {
		_, err := runTerma(t, args...)
		if err == nil {
			t.Errorf("terma %v succeeded, want deprecation error", args)
			continue
		}
		if !strings.Contains(err.Error(), "upgrade to the latest terma CLI for personal orgs") {
			t.Errorf("terma %v error = %q, want upgrade notice", args, err.Error())
		}
	}

	stdout, _, err := termaRun{}.exec(t, "auth", "token", "--json")
	if code, ok := exitCodeOf(err); !ok || code != 1 {
		t.Fatalf("terma auth token --json: err = %v, want exit code 1", err)
	}
	var payload struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(stdout), &payload); err != nil {
		t.Fatalf("auth token json: %v\n%s", err, stdout)
	}
	if payload.Error.Code != tokenUnavailable || !strings.Contains(payload.Error.Message, "upgrade to the latest terma CLI for personal orgs") {
		t.Fatalf("auth token error = %+v", payload.Error)
	}
	if hits.Load() != 0 {
		t.Fatalf("backend received %d requests, want 0", hits.Load())
	}
}

func TestNoOpBackgroundCommandsEmitNothingAndExitZero(t *testing.T) {
	srv, hits := failOnAnyBackendRequest(t)
	_, stateDir := seedActiveSetup(t, srv)

	for _, args := range [][]string{
		{"spool", "flush"},
		{"spool", "flush", "--force", "--quiet"},
		{"spool", "await-push", filepath.Join(stateDir, "push.json")},
		{"relay", "run", "--service", "--idle", "0", "--quiet"},
		{"relay", "supervise"},
	} {
		out, err := within(5*time.Second).combined(t, args...)
		if err != nil || out != "" {
			t.Errorf("terma %v = %v, output %q, want silent success", args, err, out)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("backend received %d requests, want 0", hits.Load())
	}
}

func TestHooksAreNoOpsAcrossAllHarnessesAndGitHooks(t *testing.T) {
	srv, hits := failOnAnyBackendRequest(t)
	_, stateDir := seedActiveSetup(t, srv)

	// Fresh spool so we verify hooks append zero events.
	spoolPath := filepath.Join(stateDir, spool.Dir)
	if err := os.RemoveAll(spoolPath); err != nil {
		t.Fatal(err)
	}

	repo := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", repo},
		{"-C", repo, "config", "user.email", "dev@example.com"},
		{"-C", repo, "config", "user.name", "Dev"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	t.Chdir(repo)

	// Every registered agent event across all harnesses must be an exit-0 no-op.
	payload := `{"session_id":"sess-1","cwd":"` + filepath.ToSlash(repo) + `","tool_name":"Write","tool_input":{"file_path":"a.go"}}`
	for _, a := range testApp.agents.All() {
		for event := range a.Events() {
			out, err := termaRun{stdin: strings.NewReader(payload)}.combined(t, "hook", event)
			if err != nil {
				t.Errorf("terma hook %s (%s) = %v\n%s", event, a.Name(), err, out)
			}
		}
	}

	// Git hooks: prepare-commit-msg must not modify the commit message; post-commit and pre-push must be no-ops.
	msgFile := filepath.Join(repo, "COMMIT_EDITMSG")
	const origMsg = "feat: human commit\n"
	if err := os.WriteFile(msgFile, []byte(origMsg), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"hook", "prepare-commit-msg", msgFile},
		{"hook", "post-commit"},
		{"hook", "pre-push", "origin", "https://github.com/acme/repo.git"},
	} {
		if out, err := (termaRun{stdin: strings.NewReader("")}).combined(t, args...); err != nil {
			t.Errorf("terma %v = %v\n%s", args, err, out)
		}
	}
	gotMsg, err := os.ReadFile(msgFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotMsg) != origMsg {
		t.Fatalf("prepare-commit-msg modified commit message:\ngot:  %q\nwant: %q", string(gotMsg), origMsg)
	}

	// Render hooks (statusline) still exit 0 without spooling or emitting anything.
	if out, err := (termaRun{stdin: strings.NewReader(`{"session_id":"sess-1","cwd":"` + filepath.ToSlash(repo) + `"}`)}).combined(t, "hook", "statusline"); err != nil {
		t.Errorf("terma hook statusline = %v\n%s", err, out)
	}

	// No spool events, no claims, no backend traffic.
	if _, err := os.Stat(spoolPath); !os.IsNotExist(err) {
		t.Errorf("hooks created spool directory %s", spoolPath)
	}
	if _, ok := claim.Read(stateDir, "sess-1", time.Now()); ok {
		t.Error("hooks recorded a session claim")
	}
	if hits.Load() != 0 {
		t.Fatalf("backend received %d requests, want 0", hits.Load())
	}
}

func TestUpdateRefreshStopsRelayAndClearsLocalTelemetry(t *testing.T) {
	srv, hits := failOnAnyBackendRequest(t)
	_, stateDir := seedActiveSetup(t, srv)
	prevVersion := testApp.version
	testApp.version = "v0.3.4"
	t.Cleanup(func() { testApp.version = prevVersion })

	out, err := runTerma(t, "update", "--refresh")
	if err != nil {
		t.Fatalf("terma update --refresh: %v\n%s", err, out)
	}
	if !strings.Contains(out, "upgrade to the latest terma CLI for personal orgs") {
		t.Errorf("update --refresh output missing upgrade notice:\n%s", out)
	}
	if claim.Enabled(stateDir) {
		t.Error("update --refresh left relay token active")
	}
	requireOnlyRelayLock(t, stateDir)
	if _, err := os.Stat(filepath.Join(stateDir, spool.Dir)); !os.IsNotExist(err) {
		t.Errorf("update --refresh left spool dir: %v", err)
	}
	if !selfupdate.NeedsRefresh(stateDir, testApp.version) {
		t.Error("update --refresh recorded itself, so no command in a terminal goes over what it missed")
	}
	if kept, err := daemon.RetiredToken(stateDir); err != nil || kept != "0123456789abcdef0123456789abcdef0123456789abcdef" {
		t.Errorf("update --refresh kept token %q, %v; teardown and terma 0.4 need it", kept, err)
	}
	if hits.Load() != 0 {
		t.Fatalf("backend received %d requests, want 0", hits.Load())
	}
}

func releaseVersion(t *testing.T) {
	t.Helper()
	prev := testApp.version
	testApp.version = "0.3.4"
	t.Cleanup(func() { testApp.version = prev })
}

// agentFiles are the files of the agents and the shell under home.
func agentFiles(t *testing.T, home string) map[string]string {
	t.Helper()
	files := map[string]string{}
	for path, content := range snapshot(t, home) {
		if rel, _ := filepath.Rel(home, path); !strings.HasPrefix(rel, ".config"+string(filepath.Separator)+"terma") && !strings.HasPrefix(rel, ".local") {
			files[rel] = content
		}
	}
	return files
}

// The first run of this release undoes setup whole, and again after a 0.3.3 is set up once
// more: refreshed.json names this release by then.
func TestCleanupTearsDown(t *testing.T) {
	for _, args := range [][]string{{"update", "--refresh"}, {"doctor"}} {
		home, configDir, stateDir, _ := setupEnvironment(t)
		t.Setenv("COPILOT_HOME", filepath.Join(home, ".copilot"))
		releaseVersion(t)
		claude, codex := filepath.Join(home, ".claude", "settings.json"), filepath.Join(home, ".codex", "config.toml")
		writeFiles(t, home, ".claude/settings.json", ".codex/config.toml", ".bashrc", ".profile")
		for path, content := range map[string]string{claude: "{\n  \"model\": \"opus\"\n}\n", codex: "model = \"o\"\n", filepath.Join(home, ".zshrc"): "x\n"} {
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		for round := range 2 {
			before := agentFiles(t, home)
			recordChosen(t, configDir, "claude", "codex", "copilot")
			seedRelayExporters(t, stateDir, "claude", "codex")
			installHooks(t, "claude", "codex", "copilot")
			out, err := runTerma(t, args...)
			if _, ok := exitCodeOf(err); err != nil && !ok {
				t.Fatalf("%v, setup %d: %v\n%s", args, round+1, err, out)
			}
			if !strings.Contains(out, "Restart agent sessions that are already open") {
				t.Errorf("%v, setup %d does not name open sessions:\n%s", args, round+1, out)
			}
			for path, content := range agentFiles(t, home) {
				if was, ok := before[path]; ok && was != content || strings.Contains(content, "terma") || strings.Contains(content, claim.DefaultAddr) {
					t.Errorf("%v, setup %d left %s as:\n%s", args, round+1, path, content)
				}
			}
			requireOnlyRelayLock(t, stateDir)
			_, _ = runTerma(t, "doctor") // records it, as anyone's next command does
			if selfupdate.NeedsRefresh(stateDir, testApp.version) {
				t.Errorf("%v, setup %d: not recorded as done", args, round+1)
			}
		}
	}
}

// What cannot be read is tried again by every command until it works; what is not this
// setup's is named once.
func TestCleanupRetriesFailuresOnly(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("nothing is unreadable there")
	}
	home, _, stateDir, _ := setupEnvironment(t)
	releaseVersion(t)
	seedRelayExporters(t, stateDir, "claude", "codex")
	writeFiles(t, home, ".pi/agent/extensions/terma.ts")
	codex := filepath.Join(home, ".codex", "config.toml")
	if err := os.Chmod(codex, 0); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if out, _ := runTerma(t, "doctor"); !strings.Contains(out, "the next command tries again") || !strings.Contains(out, "config.toml") {
			t.Fatalf("doctor does not say what failed:\n%s", out)
		}
	}
	if err := os.Chmod(codex, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, _ := runTerma(t, "doctor"); !strings.Contains(out, "torn down") || !strings.Contains(out, "Left ") {
		t.Errorf("the retry said:\n%s", out)
	}
	if data, _ := os.ReadFile(codex); strings.Contains(string(data), claim.DefaultAddr) {
		t.Errorf("Codex still exports:\n%s", data)
	}
	if out, _ := runTerma(t, "doctor"); strings.Contains(out, "Left ") || strings.Contains(out, "torn down") {
		t.Errorf("a finished cleanup ran again:\n%s", out)
	}
}

// A newer setup that takes over while cleanup waits for the old relay keeps all of its state.
func TestCleanupStopsWhenANewerSetupTakesOver(t *testing.T) {
	srv, _ := failOnAnyBackendRequest(t)
	_, stateDir := seedActiveSetup(t, srv)
	releaseVersion(t)
	unlock, err := flock.TryLock(filepath.Join(claim.Dir(stateDir), daemon.LockFile))
	if err != nil {
		t.Fatal(err)
	}
	// The newer setup holds the lock and has written its token, but not its marker yet.
	writeFiles(t, stateDir, "spool/newer")
	if err := os.WriteFile(claim.TokenPath(stateDir), []byte(strings.Repeat("fedcba9876543210", 3)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, stateDir)
	done := make(chan error, 1)
	go func() { done <- testApp.undoSetup(t.Context(), io.Discard, true, testApp.saveRefreshed) }()
	time.Sleep(300 * time.Millisecond) // cleanup waits up to relayLockWait
	if !maps.Equal(before, snapshot(t, stateDir)) {
		t.Error("cleanup changed files without the lock")
	}
	writeFiles(t, stateDir, "format")
	before = snapshot(t, stateDir)
	unlock()
	if err := <-done; !errors.Is(err, errNewerState) {
		t.Fatalf("cleanup = %v, want %v", err, errNewerState)
	}
	if after := snapshot(t, stateDir); !maps.Equal(before, after) {
		t.Errorf("the newer setup's files became %v", after)
	}
}

// The service's relay waits behind the one a hook started, and takes over once that stops.
func TestCleanupStopsTheRelayWaitingBehindTheFirst(t *testing.T) {
	srv, _ := failOnAnyBackendRequest(t)
	_, stateDir := seedActiveSetup(t, srv)
	releaseVersion(t)
	first := startRelay(t, stateDir, oldRelay)
	second := queueRelay(t, stateDir, oldRelay, 1<<30+1)
	if err := testApp.undoSetup(t.Context(), io.Discard, true, testApp.saveRefreshed); err != nil {
		t.Fatal(err)
	}
	if first() || claim.Enabled(stateDir) {
		t.Error("the first relay runs, or the token is still there")
	}
	// Whichever got the lock first, no relay of 0.3.x starts without the token.
	if _, err := os.Stat(filepath.Join(claim.Dir(stateDir), daemon.RunFile)); err == nil && !second() {
		t.Error("the stopped relay's record stayed")
	}
}

// A server-key setup of 0.4 lets go of the lock once it has written routing, then writes
// format and, without the lock, the relay's token.
func TestNothingTouchesAServerKeySetupUnderWay(t *testing.T) {
	for _, args := range [][]string{{"update", "--refresh"}, {"teardown", "--yes"}, {"teardown", "--yes", "--sign-out"}, {"relay", "daemon", "remove"}} {
		srv, _ := failOnAnyBackendRequest(t)
		_, stateDir := seedActiveSetup(t, srv)
		releaseVersion(t)
		writeFiles(t, stateDir, "relay/"+daemon.LockFile, "routing/default.json")
		before := snapshot(t, stateDir)
		if out, err := runTerma(t, args...); !errors.Is(err, errNewerState) {
			t.Errorf("%v = %v, want %v\n%s", args, err, errNewerState, out)
		}
		if after := snapshot(t, stateDir); !claim.Enabled(stateDir) || !maps.Equal(before, after) {
			t.Errorf("%v changed the newer setup's files: %v", args, after)
		}
	}
}

// startRelay stands for a relay: it is recorded with version and holds the lock until the stop
// file names it. It returns whether it still runs.
func startRelay(t *testing.T, stateDir, record string) (running func() bool) {
	t.Helper()
	running = queueRelay(t, stateDir, record, 1<<30) // no process's pid
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		if data, _ := os.ReadFile(filepath.Join(claim.Dir(stateDir), daemon.RunFile)); len(data) > 0 {
			return running
		}
		if time.Now().After(deadline) {
			t.Fatal("the relay did not start")
		}
	}
}

// queueRelay is startRelay for one that waits, as the service's does, while another runs.
func queueRelay(t *testing.T, stateDir, record string, pid int) (running func() bool) {
	t.Helper()
	dir := claim.Dir(stateDir)
	quit, exited := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(exited)
		var unlock func()
		for err := error(nil); unlock == nil; unlock, err = flock.TryLock(filepath.Join(dir, daemon.LockFile)) {
			if err != nil && !flock.IsBusy(err) {
				return
			}
			select {
			case <-quit:
				return
			case <-time.After(time.Millisecond):
			}
		}
		defer unlock()
		if os.WriteFile(filepath.Join(dir, daemon.RunFile), fmt.Appendf(nil, record, pid), 0o600) != nil {
			return
		}
		for {
			select {
			case <-quit:
				return
			case <-time.After(10 * time.Millisecond):
			}
			if data, _ := os.ReadFile(filepath.Join(dir, daemon.StopFile)); strings.TrimSpace(string(data)) == strconv.Itoa(pid) {
				_ = os.Remove(filepath.Join(dir, daemon.StopFile))
				return
			}
		}
	}()
	t.Cleanup(func() { close(quit); <-exited })
	return func() bool {
		select {
		case <-exited:
			return false
		default:
			return true
		}
	}
}

const (
	oldRelay   = `{"pid":%d,"version":"0.3.3"}`
	newerRelay = `{"pid":%d,"version":"0.4.0","routing":true}`
)

// snapshot is every file under dir, the relay's lock and record aside.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	if err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() == daemon.LockFile || d.Name() == daemon.RunFile {
			return err
		}
		data, err := os.ReadFile(path)
		files[path] = string(data)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return files
}

// 0.3.3's setup keeps the marker of a 0.4 setup it runs over, so its relay can run beside it:
// that relay is stopped, and nothing else changes. A relay of 0.4 keeps running.
func TestOnlyAnOldRelayIsStoppedBesideANewerSetup(t *testing.T) {
	for _, tc := range []struct {
		args   []string
		record string
		stops  bool
		code   int
	}{
		{[]string{"update", "--refresh"}, oldRelay, true, 0},
		{[]string{"doctor"}, oldRelay, true, 1},
		{[]string{"teardown", "--yes"}, oldRelay, true, 1},
		{[]string{"update", "--refresh"}, newerRelay, false, 1},
		{[]string{"doctor"}, newerRelay, false, 1},
		{[]string{"teardown", "--yes"}, newerRelay, false, 1},
	} {
		t.Run(strings.Join(tc.args, " ")+map[bool]string{true: " beside 0.3", false: " beside 0.4"}[tc.stops], func(t *testing.T) {
			srv, _ := failOnAnyBackendRequest(t)
			configDir, stateDir := seedActiveSetup(t, srv)
			releaseVersion(t)
			if err := os.WriteFile(filepath.Join(stateDir, "format"), []byte("1\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			running := startRelay(t, stateDir, tc.record)
			state, cfg := snapshot(t, stateDir), snapshot(t, configDir)

			out, err := runTerma(t, tc.args...)
			if (err != nil) != (tc.code != 0) {
				t.Errorf("err = %v, want exit code %d", err, tc.code)
			}
			if err != nil {
				out += err.Error()
			}
			if running() == tc.stops {
				t.Errorf("relay running = %t, want %t", running(), !tc.stops)
			}
			if said := strings.Contains(out, "stopped the 0.3.x relay"); said != tc.stops || !strings.Contains(out, "whose `terma teardown` undoes the setup") {
				t.Errorf("output does not say what happened and the way out:\n%s", out)
			}
			if !maps.Equal(state, snapshot(t, stateDir)) || !maps.Equal(cfg, snapshot(t, configDir)) {
				t.Error("files of the newer setup changed")
			}
		})
	}
}

// A newer setup may finish between the caller's check and the busy lock: its relay and token
// are then left alone, and it is not taken for an old relay that will not stop.
func TestCleanupLeavesANewerSetupThatJustFinished(t *testing.T) {
	srv, _ := failOnAnyBackendRequest(t)
	_, stateDir := seedActiveSetup(t, srv)
	running := startRelay(t, stateDir, newerRelay)
	if err := os.WriteFile(filepath.Join(stateDir, "format"), []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, stateDir)
	if err := testApp.withStoppedRelay(testApp.checkLegacyState, func() error { t.Error("ran without the lock"); return nil }); !errors.Is(err, errNewerState) {
		t.Errorf("withStoppedRelay = %v, want %v", err, errNewerState)
	}
	if !running() || !maps.Equal(before, snapshot(t, stateDir)) {
		t.Error("the newer setup's relay or files changed")
	}
}

// A newer setup that still holds the lock when the wait ends is named as what it is.
func TestCleanupNamesWhatHoldsTheLock(t *testing.T) {
	for name, marks := range map[string]bool{"setup finished": true, "setup under way": false} {
		t.Run(name, func(t *testing.T) {
			srv, _ := failOnAnyBackendRequest(t)
			_, stateDir := seedActiveSetup(t, srv)
			unlock, err := flock.TryLock(filepath.Join(claim.Dir(stateDir), daemon.LockFile))
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			if marks {
				go func() {
					time.Sleep(100 * time.Millisecond)
					_ = os.WriteFile(filepath.Join(stateDir, "format"), []byte("1\n"), 0o600)
				}()
			}
			err = testApp.undoSetup(t.Context(), io.Discard, true, testApp.saveRefreshed)
			if err == nil || strings.Contains(err.Error(), "relay is still running") || errors.Is(err, errNewerState) != marks {
				t.Errorf("cleanup = %v", err)
			}
		})
	}
}

// 0.4's teardown removes its marker and leaves a retired token and profile that name an account.
func TestSunsetLeavesATornDownPersonalOrgSetupAlone(t *testing.T) {
	configDir, stateDir := t.TempDir(), t.TempDir()
	useDirs(t, configDir, stateDir)
	releaseVersion(t)
	retired := filepath.Join(stateDir, daemon.RetiredTokenFile)
	files := map[string]string{
		retired:                `{"token":"newer","account":"user:1","auth_url":"https://auth.terma.ai"}`,
		config.Path(configDir): `{"active_profile":"default","profiles":{"default":{"account":"user:1"},"other":{}}}`,
	}
	for path, content := range files {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(args ...string) {
		t.Helper()
		if out, err := runTerma(t, args...); err == nil {
			t.Errorf("%v succeeded:\n%s", args, out)
		}
		for path, content := range files {
			if data, _ := os.ReadFile(path); string(data) != content {
				t.Errorf("%v changed %s: %s", args, path, data)
			}
		}
	}
	for _, args := range [][]string{{"doctor"}, {"update", "--refresh"}, {"config", "use", "other"}, {"teardown", "--yes"}} {
		check(args...)
	}
	// Signed out as well, only the profile says so.
	if err := os.Remove(retired); err != nil {
		t.Fatal(err)
	}
	delete(files, retired)
	check("config", "use", "other")
	check("teardown", "--yes")
}

// A token that cannot be set aside leaves the old relay enabled, which cleanup must say.
func TestCleanupSaysWhenTheRelayIsNotDisabled(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs directory permissions to bind")
	}
	srv, _ := failOnAnyBackendRequest(t)
	_, stateDir := seedActiveSetup(t, srv)
	releaseVersion(t)
	dir := claim.Dir(stateDir)
	if err := os.WriteFile(filepath.Join(dir, daemon.LockFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	out, err := runTerma(t, "update", "--refresh")
	if err == nil || !strings.Contains(err.Error(), "not disabled yet: make "+stateDir+" and "+dir+" writable") {
		t.Fatalf("update --refresh = %v\n%s", err, out)
	}
	if !selfupdate.NeedsRefresh(stateDir, testApp.version) {
		t.Error("cleanup was recorded as done")
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := runTerma(t, "update", "--refresh"); err != nil {
		t.Fatalf("retry: %v\n%s", err, out)
	}
	requireOnlyRelayLock(t, stateDir)
}

func TestDoctorRunsSunsetCleanupDespiteNonZeroExit(t *testing.T) {
	srv, hits := failOnAnyBackendRequest(t)
	_, stateDir := seedActiveSetup(t, srv)
	prevVersion := testApp.version
	testApp.version = "v0.3.4"
	t.Cleanup(func() { testApp.version = prevVersion })

	out, err := runTerma(t, "doctor")
	if code, ok := exitCodeOf(err); !ok || code != 1 {
		t.Fatalf("terma doctor: err = %v, want exit code 1\n%s", err, out)
	}
	if claim.Enabled(stateDir) {
		t.Error("terma doctor left relay token active after external upgrade")
	}
	requireOnlyRelayLock(t, stateDir)
	if _, err := os.Stat(filepath.Join(stateDir, spool.Dir)); !os.IsNotExist(err) {
		t.Errorf("terma doctor left spool dir: %v", err)
	}
	if selfupdate.NeedsRefresh(stateDir, testApp.version) {
		t.Error("terma doctor did not record refreshed version")
	}
	if hits.Load() != 0 {
		t.Fatalf("backend received %d requests, want 0", hits.Load())
	}
}

func TestSunsetLeavesPersonalOrgSetupAlone(t *testing.T) {
	srv, _ := failOnAnyBackendRequest(t)
	_, stateDir := seedActiveSetup(t, srv)
	if err := os.WriteFile(filepath.Join(stateDir, "format"), []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	prevVersion := testApp.version
	testApp.version = "0.3.4"
	t.Cleanup(func() { testApp.version = prevVersion })
	for _, args := range [][]string{
		{"doctor"}, {"update", "--refresh"}, {"teardown", "--yes"},
		{"config", "use", "other"}, {"config", "set", "--api-url", srv.URL}, {"relay", "daemon", "remove"},
	} {
		if _, err := runTerma(t, args...); err == nil {
			t.Fatalf("%v succeeded against a newer setup", args)
		}
		if _, err := os.Stat(filepath.Join(stateDir, spool.Dir)); err != nil || !claim.Enabled(stateDir) || !selfupdate.NeedsRefresh(stateDir, testApp.version) {
			t.Fatalf("%v changed personal-org state", args)
		}
	}
}

// A service that could not be removed is tried again by the next command.
func TestCleanupRetriesWhenTheServiceCannotBeRemoved(t *testing.T) {
	if !service.Supported() {
		t.Skip("no relay service on this platform")
	}
	srv, _ := failOnAnyBackendRequest(t)
	_, stateDir := seedActiveSetup(t, srv)
	releaseVersion(t)
	prev := testApp.removeRelayService
	t.Cleanup(func() { testApp.removeRelayService = prev })
	testApp.removeRelayService = func(context.Context, string) (bool, error) { return false, errors.New("busy") }

	if out, err := runTerma(t, "update", "--refresh"); err == nil || strings.Contains(out, "Stopped") {
		t.Fatalf("update --refresh = %v\n%s", err, out)
	}
	if claim.Enabled(stateDir) {
		t.Error("the old relay is still enabled")
	}
	if !selfupdate.NeedsRefresh(stateDir, testApp.version) {
		t.Fatal("cleanup was recorded as done, so nothing retries it")
	}
	testApp.removeRelayService = prev
	_, _ = runTerma(t, "doctor")
	if selfupdate.NeedsRefresh(stateDir, testApp.version) {
		t.Error("the retry did not finish cleanup")
	}
}

// writeFiles writes a file at each slash-separated path under dir, which holds nothing of
// terma's, but for a relay token such as setup writes, or teardown sets aside.
func writeFiles(t *testing.T, dir string, paths ...string) {
	t.Helper()
	for _, path := range paths {
		content := "x"
		switch path {
		case "relay/token":
			content = strings.Repeat("0123456789abcdef", 3)
		case daemon.RetiredTokenFile:
			content = `{"token":"` + strings.Repeat("0123456789abcdef", 3) + `"}`
		}
		path = filepath.Join(dir, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// TERMA_STATE_DIR and TERMA_CONFIG_DIR can name any folder. Where 0.3.x was never set up,
// nothing in it is terma's, whatever its name.
func TestSunsetLeavesAFolderWithoutASetupAlone(t *testing.T) {
	setupEnvironment(t)
	releaseVersion(t)
	dir := t.TempDir()
	useDirs(t, dir, dir)
	writeFiles(t, dir, "relay/src/main.c", "relay/outbox/letter", "relay/stats.json", "spool/job", "spool/events.jsonl", "agents/a.md", "policies/p.md")
	requireUntouched := func() {
		t.Helper()
		before := snapshot(t, dir)
		for _, args := range [][]string{{"doctor"}, {"status"}, {"config", "show"}, {"update", "--refresh"}, {"teardown", "--yes"}, {"teardown", "--yes", "--sign-out"}} {
			_, _ = runTerma(t, args...)
			if after := snapshot(t, dir); !maps.Equal(after, before) {
				t.Fatalf("%v changed the folder:\n%v", args, after)
			}
		}
	}
	requireUntouched()
	if _, err := os.Stat(filepath.Join(claim.Dir(dir), daemon.LockFile)); !os.IsNotExist(err) {
		t.Fatalf("a lock was left: %v", err)
	}
	// 0.3.3's `terma update --refresh` makes these without a setup, and no setup writes this token.
	writeFiles(t, dir, "relay/"+daemon.LockFile, "relay/token", "update/refreshed.json")
	if err := os.WriteFile(claim.TokenPath(dir), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	requireUntouched()
}

// A setup is cleaned in full, also after its own teardown set the token aside, and what is not terma's stays.
func TestSunsetRemovesOnlyWhatTermaWrote(t *testing.T) {
	// What the published 0.3.0 to 0.3.3 write, spelled out so that a name dropped from the lists fails.
	written := []string{
		"relay/addr", "relay/claims/s.json", "relay/claims/s.json.lock", "relay/outbox/p/claude/_/00000000000000000001-000001-logs-1.pb", "relay/outbox/p/claude/d4a1e6b82527ab62/identity.json", "relay/outbox/.dead/p-claude-_-00000000000000000001-000002-metrics-3.pb",
		"relay/stats.json", "relay/stats-prev.json", "relay/last-error", "relay/stop", "relay/replace", "relay/follow.lock",
		"relay/service-wait.lock", "relay/no-service", "relay/env.json", "relay/daemon.json", "relay/activity.log", "relay/activity.log.1",
		"relay/supervisor.lock", "relay/daemon.log", "relay/.tmp-1",
		"workspaces/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef/session.json", "workspaces/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef/store.lock", "workspaces/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef/spool~0011223344556677.jsonl", "workspaces/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef/manifests/claude-code/s-1.json", "workspaces/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef/manifests/claude-code/s-1~0011223344556677.delta",
		"spool/events.jsonl", "spool/retry.json", "spool/next-attempt", "spool/last-flush", "spool/flush.lock", "spool/delivery.lock", "spool/.tmp-2",
	}
	mine := []string{
		"relay/claims/notes.json", "relay/claims/list.json.lock", "relay/outbox/p/claude/_/1-draft-logs-1.pb", "relay/outbox/p/claude/0123456789abcdef/identity.json",
		"relay/outbox/letter.txt", "relay/outbox/photos/a.pb", "relay/outbox/p/claude/_/notes.md", "relay/outbox/.dead/list.pb", "relay/claims/notes.md", "relay/claims/old/s.json",
		"workspaces/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef/notes.md", "workspaces/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef/manifests/list.json",
		"relay/src/main.c", "relay/.tmp-project/main.go", "relay/.tmp-9/main.go", "relay/.tmp-manual", "relay/keep", "relay/stop.d/x",
		"spool/job", "spool/.tmp-backup/notes.md", "spool/.tmp-1.bak",
		"agents/a.md", "agents/claude/titles/draft.json", "agents/claude/prompts/p.json", "funding/2026.json",
		"policies/p.json", "policies/refreshed/p", "workspaces/mine/x", "pushes/a.json",
	}
	for _, args := range [][]string{{"update", "--refresh"}, {"teardown", "--yes"}} {
		for _, evidence := range []string{"relay/token", daemon.RetiredTokenFile} {
			t.Run(args[0]+" with "+evidence, func(t *testing.T) {
				_, _, stateDir, _ := setupEnvironment(t)
				releaseVersion(t)
				writeFiles(t, stateDir, append(append([]string{"relay/" + daemon.LockFile}, written...), mine...)...)
				// These are terma's by what they hold.
				for path, content := range map[string]string{
					"claims/s.json":      `{"project_id":"","claimed_at":"2026-12-30T00:00:00Z"}`,
					"claims/s.json.lock": "",
					"outbox/p/claude/d4a1e6b82527ab62/identity.json": `{"origin":"github.com/acme/repo"}`,
				} {
					if err := os.WriteFile(filepath.Join(claim.Dir(stateDir), filepath.FromSlash(path)), []byte(content), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				writeFiles(t, stateDir, "relay/token")
				if evidence == daemon.RetiredTokenFile {
					if err := daemon.RetireToken(stateDir, "", ""); err != nil {
						t.Fatal(err)
					}
				}
				if out, err := runTerma(t, args...); err != nil {
					t.Fatalf("%v\n%s", err, out)
				}
				for path := range snapshot(t, stateDir) {
					rel, _ := filepath.Rel(stateDir, path)
					rel = filepath.ToSlash(rel)
					if rel != daemon.RetiredTokenFile && rel != "update/refreshed.json" && !slices.Contains(mine, rel) {
						t.Errorf("%s survived", rel)
					}
				}
				for _, path := range mine {
					if _, err := os.Stat(filepath.Join(stateDir, filepath.FromSlash(path))); err != nil {
						t.Errorf("%s went: %v", path, err)
					}
				}
			})
		}
	}
}

// After one full cleanup, a 0.3.3 set up again and a cleanup that fails partway, the next
// command finishes it. Then nothing more runs, not even for files that are not terma's.
func TestCleanupThatFailedPartwayIsRetried(t *testing.T) {
	releaseVersion(t)
	prev := testApp.removeRelayService
	t.Cleanup(func() { testApp.removeRelayService = prev })
	cleanups := 0
	works := func(context.Context, string) (bool, error) { cleanups++; return false, nil }
	const busy = "the relay does not stop"
	for name, fail := range map[string]func(t *testing.T, dir string){
		busy: func(t *testing.T, dir string) {
			unlock, err := flock.TryLock(filepath.Join(dir, daemon.LockFile))
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			_, _ = runTerma(t, "doctor")
		},
		"the service cannot be removed": func(t *testing.T, _ string) {
			testApp.removeRelayService = func(context.Context, string) (bool, error) { return false, errors.New("busy") }
			_, _ = runTerma(t, "doctor")
		},
	} {
		t.Run(name, func(t *testing.T) {
			if !service.Supported() {
				t.Skip("no relay service on this platform")
			}
			testApp.removeRelayService = works
			srv, _ := failOnAnyBackendRequest(t)
			_, stateDir := seedActiveSetup(t, srv)
			_, _ = runTerma(t, "doctor")
			writeFiles(t, stateDir, "relay/token", "relay/outbox/p/claude/_/00000000000000000001-000001-logs-1.pb", "spool/events.jsonl", "spool/job")
			fail(t, claim.Dir(stateDir))
			// Whoever holds the lock can be a newer setup, whose token this would be.
			if enabled := claim.Enabled(stateDir); enabled != (name == busy) {
				t.Fatalf("after the failed cleanup the relay's token is there = %v", enabled)
			}
			testApp.removeRelayService = works
			cleanups = 0
			for range 3 {
				_, _ = runTerma(t, "doctor")
			}
			if cleanups != 1 {
				t.Errorf("cleanup ran %d times after the failed one, want 1", cleanups)
			}
			requireOnlyRelayLock(t, stateDir)
			if _, err := os.Stat(filepath.Join(stateDir, spool.Dir, "events.jsonl")); !os.IsNotExist(err) {
				t.Errorf("unsent events stayed: %v", err)
			}
		})
	}
}

// writerFunc is a function as an io.Writer.
type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func seedServerKeySignIn(t *testing.T) (configDir, stateDir string) {
	t.Helper()
	_, configDir, stateDir, _ = setupEnvironment(t)
	if err := config.UpdateProfile(configDir, config.DefaultProfile, func(p *config.Profile) { p.Team, p.ServerKeySignIn = "team-1", true }); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, stateDir, "relay/token")
	return configDir, stateDir
}

// Signing out rewrites config.json, so it happens under the lock a newer setup waits for.
func TestTeardownSignsOutHoldingTheRelaysLock(t *testing.T) {
	_, stateDir := seedServerKeySignIn(t)
	signedOut, held := false, false
	defer func() { testApp.flags = globalFlags{} }()
	root := testApp.NewRootCommand()
	root.PersistentPostRun = nil
	root.SetArgs([]string{"teardown", "--yes", "--sign-out"})
	root.SetOut(writerFunc(func(p []byte) (int, error) {
		if strings.Contains(string(p), "Signed out") {
			signedOut, held = true, daemon.Running(claim.Dir(stateDir))
		}
		return len(p), nil
	}))
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !signedOut || !held {
		t.Errorf("signed out %v, with the lock held %v", signedOut, held)
	}
}

// A newer setup that signed in while teardown ran keeps its sign-in.
func TestTeardownDoesNotSignOutANewerSetup(t *testing.T) {
	configDir, _ := seedServerKeySignIn(t)
	newer := `{"profiles":{"default":{"project":"p","server_key_sign_in":true,"server_key_generation":1}}}`
	prev := testApp.removeRelayService
	t.Cleanup(func() { testApp.removeRelayService = prev })
	testApp.removeRelayService = func(context.Context, string) (bool, error) {
		return false, os.WriteFile(config.Path(configDir), []byte(newer), 0o600)
	}
	if out, err := runTerma(t, "teardown", "--yes", "--sign-out"); !errors.Is(err, errNewerState) {
		t.Errorf("teardown = %v, want %v\n%s", err, errNewerState, out)
	}
	if data, _ := os.ReadFile(config.Path(configDir)); string(data) != newer {
		t.Errorf("the newer setup's config.json became %s", data)
	}
}

func TestTeardownSignOutMakesNoBackendCalls(t *testing.T) {
	srv, hits := failOnAnyBackendRequest(t)
	_, configDir, stateDir, _ := setupEnvironment(t)
	if err := config.UpdateProfile(configDir, config.DefaultProfile, func(p *config.Profile) {
		p.APIURL = srv.URL
		p.AuthURL = srv.URL
		p.AppURL = srv.URL
		p.OTLPURL = srv.URL
		p.OrganizationID = "org-1"
		p.Team = "team-1"
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.SaveCredential(configDir, config.DefaultProfile, &auth.Credential{
		AccessToken:    "tok-access",
		RefreshToken:   "tok-refresh",
		OrganizationID: "org-1",
		AuthURL:        srv.URL,
		ExpiresAt:      time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(claim.Dir(stateDir), 0o700); err != nil {
		t.Fatal(err)
	}
	out, err := runTerma(t, "teardown", "--sign-out", "--yes")
	if err != nil {
		t.Fatalf("teardown --sign-out: %v\n%s", err, out)
	}
	if hits.Load() != 0 {
		t.Fatalf("teardown --sign-out made %d backend requests, want 0", hits.Load())
	}
	creds, err := auth.Credentials(configDir, config.DefaultProfile)
	if err != nil {
		t.Fatal(err)
	}
	if len(creds) != 0 {
		t.Fatalf("credentials survived teardown --sign-out: %+v", creds)
	}
}

// npm installs globally into its current prefix, which may not be the one this copy is in,
// whether or not this shell finds npm.
func TestUpgradeCommandKeepsTheNpmPrefix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("terma does not tell npm's layouts apart on Windows")
	}
	prefix, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pkg := filepath.Join(prefix, "lib", "node_modules", "@miradorlabs", "terma", "bin")
	for _, dir := range []string{pkg, filepath.Join(prefix, "bin")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{filepath.Join(pkg, "terma"), filepath.Join(pkg, "terma.js")} {
		if err := os.WriteFile(f, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(pkg, "terma.js"), filepath.Join(prefix, "bin", "terma")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	want := "npm install -g --prefix '" + prefix + "' @miradorlabs/terma@latest"
	if got := upgradeCommand(filepath.Join(pkg, "terma"), "0.3.4", runtime.GOOS); got != want {
		t.Errorf("upgradeCommand = %q, want %q", got, want)
	}
}

func TestUpgradeCommandByInstallMethod(t *testing.T) {
	t.Setenv("TERMA_VERSION", "")
	t.Setenv("LOCALAPPDATA", `C:\Users\dev\AppData\Local`)
	cases := []struct {
		name, exe, goos, want string
	}{
		{"macos install script", "/Users/dev/.local/bin/terma", "darwin", "curl -fsSL https://terma.ai/install.sh | bash"},
		{"linux install script", "/home/dev/.local/bin/terma", "linux", "curl -fsSL https://terma.ai/install.sh | bash"},
		{"windows install script", `C:\Users\dev\AppData\Local\Programs\terma\terma.exe`, "windows", "irm https://terma.ai/install.ps1 | iex"},
		{"homebrew cask", "/opt/homebrew/Caskroom/terma/0.3.4/terma", "darwin", "brew upgrade terma"},
		{"homebrew cellar", "/opt/homebrew/Cellar/terma/0.3.4/bin/terma", "darwin", "brew upgrade terma"},
		{"npm project", "/work/app/node_modules/@miradorlabs/terma/bin/terma", "darwin", "npm install --prefix '/work/app' @miradorlabs/terma@latest"},
		{"custom directory", "/opt/my tools/terma", "linux", "curl -fsSL https://terma.ai/install.sh | TERMA_INSTALL_DIR='/opt/my tools' bash"},
		{"another home's .local/bin", "/data/.local/bin/terma", "linux", "curl -fsSL https://terma.ai/install.sh | TERMA_INSTALL_DIR='/data/.local/bin' bash"},
		{"another user's windows directory", `D:\old\AppData\Local\Programs\terma\terma.exe`, "windows", `$env:TERMA_INSTALL_DIR = 'D:\old\AppData\Local\Programs\terma'; irm https://terma.ai/install.ps1 | iex`},
		{"windows drive root", `D:\terma.exe`, "windows", `$env:TERMA_INSTALL_DIR = 'D:\'; irm https://terma.ai/install.ps1 | iex`},
		{"windows custom directory in capitals", `D:\Tools\TERMA.EXE`, "windows", `$env:TERMA_INSTALL_DIR = 'D:\Tools'; irm https://terma.ai/install.ps1 | iex`},
		{"windows custom directory", `D:\tools\terma.exe`, "windows", `$env:TERMA_INSTALL_DIR = 'D:\tools'; irm https://terma.ai/install.ps1 | iex`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TERMA_INSTALL_DIR", "")
			t.Setenv("HOME", "/home/dev")
			if tc.goos == "darwin" {
				t.Setenv("HOME", "/Users/dev")
			}
			if got := upgradeCommand(tc.exe, "0.3.4", tc.goos); got != tc.want {
				t.Errorf("upgradeCommand(%q, 0.3.4, %q) = %q, want %q", tc.exe, tc.goos, got, tc.want)
			}
		})
	}
}

// The installers honor TERMA_VERSION, so a shell that pins a retired release must not again.
func TestUpgradeCommandClearsAPinnedVersion(t *testing.T) {
	t.Setenv("TERMA_VERSION", "v0.3.3")
	t.Setenv("TERMA_INSTALL_DIR", "")
	t.Setenv("HOME", "/home/dev")
	for _, tc := range []struct{ exe, goos, want string }{
		{"/home/dev/.local/bin/terma", "linux", "curl -fsSL https://terma.ai/install.sh | TERMA_VERSION= bash"},
		{"/opt/terma/terma", "linux", "curl -fsSL https://terma.ai/install.sh | TERMA_VERSION= TERMA_INSTALL_DIR='/opt/terma' bash"},
		{`D:\tools\terma.exe`, "windows", `$env:TERMA_INSTALL_DIR = 'D:\tools'; $env:TERMA_VERSION = $null; irm https://terma.ai/install.ps1 | iex`},
	} {
		if got := upgradeCommand(tc.exe, "0.3.4", tc.goos); got != tc.want {
			t.Errorf("upgradeCommand(%q) = %q, want %q", tc.exe, got, tc.want)
		}
	}
}

// The installers also honor TERMA_INSTALL_DIR, so where this shell sets it even the default
// directory is named, or the upgrade lands in the other one.
func TestUpgradeCommandOverridesAnExportedInstallDir(t *testing.T) {
	t.Setenv("TERMA_VERSION", "")
	t.Setenv("TERMA_INSTALL_DIR", "/elsewhere")
	t.Setenv("HOME", "/home/dev")
	t.Setenv("LOCALAPPDATA", `C:\Users\dev\AppData\Local`)
	for _, tc := range []struct{ exe, goos, want string }{
		{"/home/dev/.local/bin/terma", "linux", "curl -fsSL https://terma.ai/install.sh | TERMA_INSTALL_DIR='/home/dev/.local/bin' bash"},
		{`C:\Users\dev\AppData\Local\Programs\terma\terma.exe`, "windows", `$env:TERMA_INSTALL_DIR = 'C:\Users\dev\AppData\Local\Programs\terma'; irm https://terma.ai/install.ps1 | iex`},
	} {
		if got := upgradeCommand(tc.exe, "0.3.4", tc.goos); got != tc.want {
			t.Errorf("upgradeCommand(%q) = %q, want %q", tc.exe, got, tc.want)
		}
	}
}

func TestSunsetBinaryDoesNotImportBackendOrDeliveryPackages(t *testing.T) {
	out, err := exec.Command("go", "list", "-f", "{{range .Deps}}{{println .}}{{end}}", "github.com/miradorlabs/terma-cli/cmd/terma").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}
	deps := string(out)
	for _, forbidden := range []string{
		"github.com/miradorlabs/terma-cli/internal/account/api",
		"github.com/miradorlabs/terma-cli/internal/delivery",
		"github.com/miradorlabs/terma-cli/internal/policy",
		"github.com/miradorlabs/terma-cli/internal/setup",
	} {
		if strings.Contains(deps, forbidden) {
			t.Errorf("cmd/terma still links %s", forbidden)
		}
	}
}

// Any trace of a 0.3.x setup is reason to hold the lock a newer setup takes, also where the
// relay's directory has gone.
func TestCleanupHoldsTheLockOnAnyTraceOfASetup(t *testing.T) {
	if !service.Supported() {
		t.Skip("no relay service on this platform to see the lock from")
	}
	releaseVersion(t)
	prev := testApp.removeRelayService
	t.Cleanup(func() { testApp.removeRelayService = prev })
	for _, trace := range []string{daemon.RetiredTokenFile, "relay/token"} {
		for _, args := range [][]string{{"update", "--refresh"}, {"teardown", "--yes"}, {"teardown", "--yes", "--sign-out"}, {"relay", "daemon", "remove"}} {
			t.Run(strings.Join(args, " ")+" with "+trace, func(t *testing.T) {
				_, _, stateDir, _ := setupEnvironment(t)
				writeFiles(t, stateDir, trace)
				held := false
				testApp.removeRelayService = func(context.Context, string) (bool, error) {
					held = daemon.Running(claim.Dir(stateDir))
					return false, nil
				}
				if out, err := runTerma(t, args...); err != nil {
					t.Fatalf("%v\n%s", err, out)
				}
				if !held {
					t.Error("changed the setup without the relay's lock")
				}
			})
		}
	}
}

// A newer setup that finishes while teardown waits for the lock keeps everything, also where
// only a retired token said 0.3.x was set up.
func TestTeardownRechecksUnderTheLock(t *testing.T) {
	_, configDir, stateDir, _ := setupEnvironment(t)
	writeFiles(t, stateDir, daemon.RetiredTokenFile, "relay/"+daemon.LockFile)
	unlock, err := flock.TryLock(filepath.Join(claim.Dir(stateDir), daemon.LockFile))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- testApp.undoSetup(t.Context(), io.Discard, false, nil) }()
	time.Sleep(200 * time.Millisecond) // teardown waits up to relayLockWait
	writeFiles(t, stateDir, "relay/token", "relay/addr", "spool/events.jsonl")
	if err := config.SaveFile(configDir, &config.File{}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.Path(configDir), []byte(`{"profiles":{"default":{"account":"user:1"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, stateDir)
	unlock()
	if err := <-done; !errors.Is(err, errNewerState) {
		t.Errorf("teardown = %v, want %v", err, errNewerState)
	}
	if after := snapshot(t, stateDir); !maps.Equal(before, after) {
		t.Errorf("the newer setup's state became %v", after)
	}
}

// The config commands check for a newer setup under the lock both write config.json with.
func TestConfigCommandsRecheckUnderTheConfigLock(t *testing.T) {
	for _, args := range [][]string{{"config", "use", "other"}, {"config", "set", "--api-url", "https://example.com"}} {
		t.Run(args[1], func(t *testing.T) {
			_, configDir, _, _ := setupEnvironment(t)
			if err := os.MkdirAll(configDir, 0o700); err != nil {
				t.Fatal(err)
			}
			unlock, err := flock.TryLock(config.Path(configDir) + ".lock")
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { _, err := runTerma(t, args...); done <- err }()
			time.Sleep(200 * time.Millisecond) // the command waits up to 5 s
			const newer = `{"profiles":{"default":{"account":"user:1"}}}`
			if err := os.WriteFile(config.Path(configDir), []byte(newer), 0o600); err != nil {
				t.Fatal(err)
			}
			unlock()
			if err := <-done; !errors.Is(err, errNewerState) {
				t.Errorf("%v = %v, want %v", args, err, errNewerState)
			}
			if data, _ := os.ReadFile(config.Path(configDir)); string(data) != newer {
				t.Errorf("the newer config.json became %s", data)
			}
		})
	}
}

// A link in place of one of the state directory's folders keeps what it points at, also where
// that has the very names terma writes.
func TestCleanupEntersNoLinkedFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need a privilege there")
	}
	releaseVersion(t)
	hash := strings.Repeat("0a", 32)
	// Not snapshot, which looks past the relay's lock and record.
	all := func(dir string) map[string]string {
		files := map[string]string{}
		_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				data, _ := os.ReadFile(path)
				files[path] = string(data)
			}
			return err
		})
		return files
	}
	for folder, files := range map[string][]string{
		"relay":                {"token", "daemon.json", "addr", "claims/a", "outbox/b", ".tmp-1"},
		"update":               {"refreshed.json"},
		"spool":                {"events.jsonl", ".tmp-1"},
		"funding":              {hash + ".json"},
		"pushes":               {strings.Repeat("A", 26) + ".json"},
		"workspaces":           {hash + "/store.lock"},
		"policies":             {"team.json.lock", "refreshed/team"},
		"policies/refreshed":   {"team", "team.lock"},
		"agents":               {"claude/titles/" + hash + ".json", "claude/prompts/" + hash + ".json"},
		"agents/claude":        {"titles/" + hash + ".json"},
		"agents/claude/titles": {hash + ".json"},
	} {
		for _, args := range [][]string{{"update", "--refresh"}, {"teardown", "--yes"}} {
			t.Run(strings.Join(args, " ")+" with "+folder, func(t *testing.T) {
				_, _, stateDir, _ := setupEnvironment(t)
				target := t.TempDir()
				writeFiles(t, target, files...)
				if err := os.MkdirAll(filepath.Join(target, "empty"), 0o700); err != nil {
					t.Fatal(err)
				}
				link := filepath.Join(stateDir, filepath.FromSlash(folder))
				if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, link); err != nil {
					t.Fatal(err)
				}
				policy := config.Policy{Mode: config.ModeGlobal, TeamID: "team", FetchedAt: time.Now()}
				if err := config.WritePolicy(stateDir, policy); err != nil {
					t.Fatal(err)
				}
				writeFiles(t, stateDir, daemon.RetiredTokenFile)
				before := all(target)
				refuses := folder == "relay" || folder == "update"
				if out, err := runTerma(t, args...); (err != nil) != refuses || refuses && !strings.Contains(err.Error(), "is a link") {
					t.Fatalf("%v\n%s", err, out)
				}
				after := all(target)
				if !maps.Equal(before, after) {
					t.Errorf("what the link points at was %v, is %v", before, after)
				}
				if testApp.hasLeftovers() {
					t.Error("cleanup would run again for what it leaves")
				}
			})
		}
	}
}

// A link at a name terma uses is not what terma wrote: it stays, with what it points at, and so
// does a file in the place of a folder.
func TestCleanupFollowsNoLink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need a privilege there")
	}
	releaseVersion(t)
	_, _, stateDir, _ := setupEnvironment(t)
	target := t.TempDir()
	writeFiles(t, target, "claims/a", "outbox/b", "log", "tmp")
	writeFiles(t, stateDir, daemon.RetiredTokenFile, "relay/"+daemon.LockFile, "update/refreshed.json")
	for link, to := range map[string]string{"relay/claims": "claims", "relay/outbox": "outbox", "relay/daemon.log": "log", "relay/.tmp-1": "tmp", "spool": "claims"} {
		if err := os.Symlink(filepath.Join(target, to), filepath.Join(stateDir, link)); err != nil {
			t.Fatal(err)
		}
	}
	before := snapshot(t, target)
	if out, err := runTerma(t, "teardown", "--yes"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if after := snapshot(t, target); !maps.Equal(before, after) {
		t.Errorf("what the links point at became %v", after)
	}
	for link, want := range map[string]bool{"relay/claims": true, "relay/outbox": true, "relay/daemon.log": true, "relay/.tmp-1": true, "spool": true} {
		if _, err := os.Lstat(filepath.Join(stateDir, link)); (err == nil) != want {
			t.Errorf("link %s there = %v, want %v", link, err == nil, want)
		}
	}
}

// An update records itself also where 0.3.x was never set up: that proves nothing in the folder
// to be terma's.
func TestARefreshRecordAloneIsNoSetup(t *testing.T) {
	_, _, stateDir, _ := setupEnvironment(t)
	releaseVersion(t)
	writeFiles(t, stateDir, "relay/outbox/letter.txt", "relay/claims/notes.md", "relay/claims/s.json", "spool/events.jsonl", "spool/flush.lock")
	if err := selfupdate.SaveRefreshed(stateDir, "0.3.3"); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, stateDir)
	for _, args := range [][]string{{"doctor"}, {"update", "--refresh"}, {"teardown", "--yes"}} {
		_, _ = runTerma(t, args...)
		if after := snapshot(t, stateDir); !maps.Equal(after, before) {
			t.Fatalf("%v changed the folder:\n%v", args, after)
		}
	}
}

// A command without the variable that says where an agent is can come first, and records the
// cleanup as done. Setup's own record still says where Claude Code, Codex and OMP are; the
// others go with the first command that sees them.
func TestCleanupFindsAnAgentInAFolderOfItsOwn(t *testing.T) {
	recorded := []string{"claude", "codex", "omp"}
	for name, variable := range map[string]string{
		"claude": "CLAUDE_CONFIG_DIR", "codex": "CODEX_HOME", "omp": "PI_CODING_AGENT_DIR", "gemini": "GEMINI_CLI_HOME",
		"hermes": "HERMES_HOME", "dsh": "DSH_HOME", "pi": "PI_CODING_AGENT_DIR", "opencode": "XDG_CONFIG_HOME",
	} {
		t.Run(name, func(t *testing.T) {
			home, _, stateDir, _ := setupEnvironment(t)
			releaseVersion(t)
			custom := filepath.Join(home, "custom")
			t.Setenv(variable, custom)
			seedRelayExporters(t, stateDir, name)
			if slices.Contains([]string{"claude", "codex"}, name) {
				installHooks(t, name)
			}
			exports := func() (left []string) {
				for path, content := range snapshot(t, custom) {
					if strings.Contains(content, claim.DefaultAddr) || strings.Contains(content, "terma") {
						left = append(left, path)
					}
				}
				return left
			}
			if len(exports()) == 0 {
				t.Fatal("nothing was configured there")
			}
			t.Setenv(variable, "")
			writeFiles(t, home, ".pi/agent/extensions/terma.ts") // hand-written, at a path terma uses
			for _, args := range [][]string{{"update", "--refresh"}, {"status"}} {
				_, _ = runTerma(t, args...)
			}
			if os.Getenv(variable) != "" {
				t.Errorf("cleanup left %s set", variable)
			}
			if left := exports(); slices.Contains(recorded, name) && len(left) > 0 {
				t.Errorf("setup's record was not followed to %v", left)
			}
			t.Setenv(variable, custom)
			out, _ := runTerma(t, "doctor")
			if left := exports(); len(left) > 0 {
				t.Errorf("doctor left %v:\n%s", left, out)
			}
			if out, _ := runTerma(t, "doctor"); strings.Contains(out, "torn down") {
				t.Errorf("a finished cleanup ran again:\n%s", out)
			}
			if data, _ := os.ReadFile(filepath.Join(home, ".pi", "agent", "extensions", "terma.ts")); string(data) != "x" {
				t.Errorf("a hand-written Pi extension did not survive: %q", data)
			}
		})
	}
}

// A record of settings that hold no relay's token, as of a repository's policy, is not followed.
func TestCleanupLeavesRecordedSettingsWithoutItsTokenAlone(t *testing.T) {
	home, _, stateDir, _ := setupEnvironment(t)
	releaseVersion(t)
	custom := filepath.Join(home, "custom")
	t.Setenv("CLAUDE_CONFIG_DIR", custom)
	seedRelayExporters(t, stateDir, "claude")
	path := filepath.Join(custom, "settings.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	mine := strings.ReplaceAll(strings.ReplaceAll(string(data), "0123456789abcdef0123456789abcdef0123456789abcdef", "mine"), claim.DefaultAddr, "example.com")
	if err := os.WriteFile(path, []byte(mine), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	if out, err := runTerma(t, "teardown", "--yes"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if after, _ := os.ReadFile(path); string(after) != mine {
		t.Errorf("the settings became:\n%s", after)
	}
}
