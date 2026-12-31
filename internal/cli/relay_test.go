package cli

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/account/secret"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/doctor"
	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/relay/service"
)

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func relaySandbox(t *testing.T) string {
	t.Helper()
	sandboxMachine(t)
	fakeClaudeOnPath(t)
	useConfigDir(t, t.TempDir())
	t.Setenv("CODEX_HOME", t.TempDir())
	if err := config.MarkStateReady(testApp.stateDir); err != nil {
		t.Fatal(err)
	}
	return claim.Dir(testApp.stateDir)
}

func TestRelaySetupPointsAgentsAtTheRelay(t *testing.T) {
	relaySandbox(t)
	addr := freeAddr(t)
	out, err := runTerma(t, "relay", "setup", "--no-start", "--addr", addr)
	if err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	token, err := daemon.Token(testApp.stateDir)
	if err != nil || len(token) < 32 {
		t.Fatalf("token = %q, %v", token, err)
	}
	claude, _ := os.ReadFile(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "settings.json"))
	codex, _ := os.ReadFile(filepath.Join(os.Getenv("CODEX_HOME"), "config.toml"))
	for name, data := range map[string][]byte{"claude": claude, "codex": codex} {
		credential := token
		if name == "claude" {
			credential = claudeRelayCredential(token)
		}
		if !strings.Contains(string(data), "http://"+addr) || !strings.Contains(string(data), credential) {
			t.Errorf("%s does not export to the relay with its token:\n%s", name, data)
		}
	}
	if !claim.Enabled(testApp.stateDir) {
		t.Fatal("hooks do not see the relay as set up")
	}
	if _, err := runTerma(t, "relay", "setup", "--no-start", "--addr", addr); err != nil {
		t.Fatal(err)
	}
	if again, _ := daemon.Token(testApp.stateDir); again != token {
		t.Fatal("a second setup minted a new token")
	}
	for _, h := range []string{"claude", "codex"} {
		disconnect(t, h)
	}
	claude, _ = os.ReadFile(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "settings.json"))
	if strings.Contains(string(claude), addr) {
		t.Fatalf("disconnect left Claude on the relay:\n%s", claude)
	}
}

func TestRelayRunNeedsSetup(t *testing.T) {
	relaySandbox(t)
	out, err := within(5*time.Second).combined(t, "relay", "run", "--addr", freeAddr(t))
	if err == nil || !strings.Contains(err.Error(), "`terma setup`") {
		t.Fatalf("relay ran without setup: %v\n%s", err, out)
	}
}

func TestRelayRunsOnce(t *testing.T) {
	dir := relaySandbox(t)
	addr := freeAddr(t)
	if out, err := runTerma(t, "relay", "setup", "--no-start", "--addr", addr, "--harness", "codex"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	unlock, err := flock.TryLock(filepath.Join(dir, daemon.LockFile))
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	out, err := within(2*time.Second).combined(t, "relay", "run", "--idle", "1h")
	if err != nil || !strings.Contains(out, "already running") || daemon.Squatted(addr) {
		t.Fatalf("a second relay started: %v\n%s", err, out)
	}
}

func TestRelayReportsASquatter(t *testing.T) {
	dir := relaySandbox(t)
	squatter, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = squatter.Close() }()
	addr := squatter.Addr().String()
	if out, err := runTerma(t, "relay", "setup", "--no-start", "--addr", addr, "--harness", "codex"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	if out, err := within(3*time.Second).combined(t, "relay", "run", "--quiet"); err == nil {
		t.Fatalf("relay started on a taken port:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(dir, daemon.ErrorFile)); err != nil {
		t.Fatal("the failure was not recorded for doctor")
	}
	facts := testApp.relayFacts()
	if c := doctor.RelayCheck(testApp.agents, facts, testApp.storedKeys, "proj_x", "", nil, "terma setup"); c.Status != doctor.Fail || !strings.Contains(c.Detail, "another process is listening on "+addr) {
		t.Errorf("squatted relay: %+v", c)
	}
	facts.Squatted = false
	if c := doctor.RelayCheck(testApp.agents, facts, testApp.storedKeys, "proj_x", "", []string{"codex"}, "terma setup"); c.Status != doctor.Warn || !strings.Contains(c.Detail, "last failed to start") {
		t.Errorf("failed relay: %+v", c)
	}
}

func TestRelayDoctorCheck(t *testing.T) {
	relaySandbox(t)
	addr := freeAddr(t)
	if out, err := runTerma(t, "relay", "setup", "--no-start", "--addr", addr); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	if c := doctor.RelayCheck(testApp.agents, testApp.relayFacts(), testApp.storedKeys, "", "", nil, "terma setup"); c.Status != doctor.Warn || !strings.Contains(c.Detail, "nothing is set up") {
		t.Fatalf("no project: %+v", c)
	}
	if c := doctor.RelayCheck(testApp.agents, testApp.relayFacts(), testApp.storedKeys, "proj_x", "", nil, "terma setup"); c.Status != doctor.Warn || !strings.Contains(c.Detail, "no sign-in or server key") {
		t.Fatalf("no key: %+v", c)
	}
	keys := `{"keys":{"proj_x":"ter_srv_1"}}`
	if err := os.WriteFile(filepath.Join(testApp.dir, "keys.json"), []byte(keys), 0o600); err != nil {
		t.Fatal(err)
	}
	if c := doctor.RelayCheck(testApp.agents, testApp.relayFacts(), testApp.storedKeys, "proj_x", "", nil, "terma setup"); c.Status != doctor.Pass {
		t.Fatalf("ready: %+v", c)
	}
	squatter, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	if c := doctor.RelayCheck(testApp.agents, testApp.relayFacts(), testApp.storedKeys, "proj_x", "", nil, "terma setup"); c.Status != doctor.Fail || !strings.Contains(c.Detail, "another process") {
		t.Fatalf("squatted: %+v", c)
	}
	_ = squatter.Close()
	disconnect(t, "codex")
	if c := doctor.RelayCheck(testApp.agents, testApp.relayFacts(), testApp.storedKeys, "proj_x", "", nil, "terma setup"); c.Status != doctor.Fail || !strings.Contains(c.Detail, "Codex") || c.Fix != "terma setup" {
		t.Fatalf("codex pointed elsewhere: %+v", c)
	}
}

func TestRelayCodexDaemonPredatesSetup(t *testing.T) {
	relaySandbox(t)
	codex := os.Getenv("CODEX_HOME")
	daemonDir := filepath.Join(codex, "app-server-daemon")
	if err := os.MkdirAll(daemonDir, 0o700); err != nil {
		t.Fatal(err)
	}
	record := func(started time.Time) {
		rec := fmt.Sprintf(`{"pid":%d,"processIdentity":{"startSeconds":%d}}`, os.Getpid(), started.Unix())
		if err := os.WriteFile(filepath.Join(daemonDir, "daemon.pid"), []byte(rec), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	record(time.Now().Add(-time.Hour))
	if err := os.WriteFile(filepath.Join(testApp.dir, "keys.json"), []byte(`{"keys":{"proj_x":"ter_srv_1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runTerma(t, "relay", "setup", "--no-start", "--addr", freeAddr(t))
	if err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	if !strings.Contains(out, "`codex app-server daemon restart`") {
		t.Errorf("setup did not name the daemon restart:\n%s", out)
	}
	if c := doctor.RelayCheck(testApp.agents, testApp.relayFacts(), testApp.storedKeys, "proj_x", "", nil, "terma setup"); c.Status != doctor.Warn || !strings.Contains(c.Fix, "codex app-server daemon restart") {
		t.Fatalf("a daemon from before the setup: %+v", c)
	}
	record(time.Now().Add(time.Minute))
	if c := doctor.RelayCheck(testApp.agents, testApp.relayFacts(), testApp.storedKeys, "proj_x", "", nil, "terma setup"); c.Status != doctor.Pass {
		t.Fatalf("a daemon started after the setup: %+v", c)
	}
}

func TestRelayStatusAgreesWithDoctor(t *testing.T) {
	relaySandbox(t)
	gitRepo(t)
	markReady(t, testApp.stateDir)
	addr := freeAddr(t)
	if out, err := runTerma(t, "relay", "setup", "--no-start", "--addr", addr); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	out, _ := runTerma(t, "status")
	if !strings.Contains(out, "Agents:      local relay on "+addr) || !strings.Contains(out, "nothing is set up") {
		t.Fatalf("status does not report the relay:\n%s", out)
	}
	if strings.Contains(out, "none connected") {
		t.Fatalf("status reads a relayed machine as unconnected:\n%s", out)
	}
}

func TestRelayRunRecordsItsEnvironment(t *testing.T) {
	dir := relaySandbox(t)
	addr := freeAddr(t)
	if out, err := runTerma(t, "relay", "setup", "--no-start", "--addr", addr, "--harness", "codex"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	t.Setenv("TERMA_ENV", "dev")
	done := make(chan error, 1)
	go func() {
		_, err := within(3*time.Second).combined(t, "relay", "run", "--idle", "0", "--quiet")
		done <- err
	}()
	awaitRelayRecord(t, dir, 3*time.Second, done)
	info, ok := daemon.RunningRelay(dir)
	if !ok {
		t.Fatal("a relay that recorded itself does not read as running")
	}
	if info.Environment != "dev" || info.Launch != daemon.LaunchManual {
		t.Fatalf("recorded %+v, want a manually started relay delivering to dev", info)
	}
	facts := testApp.relayFacts()
	if facts.Environment != "dev" || !facts.HookStarted {
		t.Fatalf("doctor's facts = %+v", facts)
	}
	if c := doctor.RelayCheck(testApp.agents, facts, testApp.storedKeys, "proj_x", "prod", nil, "terma setup"); c.Status != doctor.Fail || !strings.Contains(c.Detail, "dev environment") {
		t.Fatalf("a relay in another environment passed doctor: %+v", c)
	}
	if err := <-done; err != nil {
		t.Fatalf("relay run: %v", err)
	}
}

func TestRelayDoctorFailsARelayInAnotherEnvironment(t *testing.T) {
	dir := relaySandbox(t)
	if out, err := runTerma(t, "relay", "setup", "--no-start", "--addr", freeAddr(t)); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(testApp.dir, "keys.json"), []byte(`{"keys":{"proj_x":"ter_srv_1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	unlock, err := flock.TryLock(filepath.Join(dir, daemon.LockFile))
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	record := func(env string) {
		data := fmt.Sprintf(`{"pid":%d,"environment":%q,"service":false}`, os.Getpid(), env)
		if err := os.WriteFile(filepath.Join(dir, daemon.RunFile), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	record("prod")
	c := doctor.RelayCheck(testApp.agents, testApp.relayFacts(), testApp.storedKeys, "proj_x", "dev", nil, "terma setup")
	if c.Status != doctor.Fail || !strings.Contains(c.Detail, "delivers to the prod environment, not this profile's dev") || c.Fix != "terma setup" {
		t.Fatalf("a production relay on a dev profile: %+v", c)
	}
	record("dev")
	if c := doctor.RelayCheck(testApp.agents, testApp.relayFacts(), testApp.storedKeys, "proj_x", "dev", nil, "terma setup"); c.Status != doctor.Pass {
		t.Fatalf("a relay in this profile's environment: %+v", c)
	}
}

func disconnect(t *testing.T, agent string) {
	t.Helper()
	if _, err := harnessOf(t, agent).Disconnect(); err != nil {
		t.Fatalf("disconnect %s: %v", agent, err)
	}
}

func TestRelayStopWindowCoversARefresh(t *testing.T) {
	t.Parallel()
	if want := api.RefreshBudget + 2*secret.WriteTimeout; service.StopWindow < want {
		t.Fatalf("service.StopWindow = %v; want at least %v, a refresh's budget and its keychain writes", service.StopWindow, want)
	}
	if want := service.RestartWait + 30*time.Second; refreshTimeout < want {
		t.Fatalf("refreshTimeout = %v; want at least %v, the relay's restart and the refresh's own work", refreshTimeout, want)
	}
}
