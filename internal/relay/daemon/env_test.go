package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/relay/service"
)

func sandboxService(t *testing.T) (stateDir, dir string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	stateDir = t.TempDir()
	t.Setenv("TERMA_STATE_DIR", stateDir)
	t.Setenv("TERMA_RELAY_HOLD", "")
	dir, err := Dir(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	return stateDir, dir
}

func TestRecordEnvKeepsOnlyWhatPlacesTheRelay(t *testing.T) {
	_, dir := sandboxService(t)
	if _, ok := RecordedEnv(dir); ok {
		t.Fatal("an environment is recorded before anything recorded one")
	}
	t.Setenv("TERMA_ENV", "dev")
	t.Setenv("TERMA_API_KEY", "secret")
	if err := RecordEnv(dir); err != nil {
		t.Fatal(err)
	}
	env, ok := RecordedEnv(dir)
	if !ok || env["TERMA_ENV"] != "dev" || env["TERMA_STATE_DIR"] != os.Getenv("TERMA_STATE_DIR") || env["XDG_STATE_HOME"] != os.Getenv("XDG_STATE_HOME") {
		t.Fatalf("recorded %v, %v", env, ok)
	}
	if _, leaked := env["TERMA_API_KEY"]; leaked {
		t.Fatal("RecordEnv recorded a credential")
	}
	info, err := os.Stat(filepath.Join(dir, EnvFile))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("the record is not private: mode %v", info.Mode().Perm())
	}
	if err := os.WriteFile(filepath.Join(dir, EnvFile), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := RecordedEnv(dir); ok {
		t.Fatal("a corrupt record reads as an environment")
	}
}

func TestWithRelayEnvSetsTheRecordedKeysExactly(t *testing.T) {
	t.Parallel()
	base := []string{"PATH=/usr/bin", "TERMA_ENV=staging", "TERMA_RELAY_HOLD=5s", "HOME=/home/dev", "TERMANATOR=1"}
	got := withRelayEnv(base, map[string]string{"TERMA_ENV": "dev", "HOME": "/home/dev"})
	for _, want := range []string{"PATH=/usr/bin", "TERMANATOR=1", "TERMA_ENV=dev", "HOME=/home/dev"} {
		if !slices.Contains(got, want) {
			t.Errorf("env lacks %q: %v", want, got)
		}
	}
	for _, gone := range []string{"TERMA_ENV=staging", "TERMA_RELAY_HOLD=5s"} {
		if slices.Contains(got, gone) {
			t.Errorf("env kept the caller's %q: %v", gone, got)
		}
	}
	prod := withRelayEnv([]string{"TERMA_ENV=dev"}, map[string]string{})
	if slices.ContainsFunc(prod, func(kv string) bool { return kv == "TERMA_ENV=dev" }) {
		t.Fatalf("a record without TERMA_ENV kept the caller's: %v", prod)
	}
}

func TestAHookStartedRelayRunsInTheRecordedEnvironment(t *testing.T) {
	_, dir := sandboxService(t)
	t.Setenv("TERMA_ENV", "dev")
	if err := RecordEnv(dir); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TERMA_ENV", "")
	proc := spawnCommand("/opt/terma/bin/terma", dir)
	if !slices.Equal(proc.Args, []string{"/opt/terma/bin/terma", "relay", "run", "--quiet", "--launch", "hook"}) {
		t.Fatalf("args = %v", proc.Args)
	}
	if f := spawnCommand("/opt/terma/bin/terma", dir, "--follow"); !slices.Equal(f.Args, []string{"/opt/terma/bin/terma", "relay", "run", "--quiet", "--launch", "hook", "--follow"}) {
		t.Fatalf("follower args = %v", f.Args)
	}
	if !slices.Contains(proc.Env, "TERMA_ENV=dev") {
		t.Fatalf("the spawned relay does not run in the recorded environment: %v", proc.Env)
	}

	_, fresh := sandboxService(t)
	if proc := spawnCommand("/opt/terma/bin/terma", fresh); proc.Env != nil {
		t.Fatalf("with nothing recorded the relay should inherit, got %v", proc.Env)
	}
}

func installDefinition(t *testing.T, stateDir string, env map[string]string, edit func(string) string) string {
	t.Helper()
	m, err := serviceWith(stateDir, env)
	if err != nil {
		t.Fatal(err)
	}
	if m.Exe, err = os.Executable(); err != nil {
		t.Fatal(err)
	}
	m.Exe, _ = filepath.Abs(m.Exe)
	def, err := m.Definition()
	if err != nil {
		t.Fatal(err)
	}
	path, err := m.Path()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(edit(def)), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func same(s string) string { return s }

func TestCheckServiceComparesWithTheRightEnvironment(t *testing.T) {
	if !service.Supported() {
		t.Skip("no relay service on this platform")
	}
	stateDir, dir := sandboxService(t)
	if s := CheckService(stateDir); s.Installed || s.Current {
		t.Fatalf("no service is installed, got %+v", s)
	}
	t.Setenv("TERMA_ENV", "dev")
	if err := RecordEnv(dir); err != nil {
		t.Fatal(err)
	}
	path := installDefinition(t, stateDir, callerEnv(), same)
	if s := CheckService(stateDir); !s.Installed || !s.Current || s.Path != path {
		t.Fatalf("the service install wrote is not current: %+v", s)
	}

	t.Setenv("TERMA_ENV", "")
	if s := CheckService(stateDir); !s.Current {
		t.Fatalf("against the record, a shell's missing TERMA_ENV made the service stale: %+v", s)
	}
	if s := CheckServiceHere(stateDir); s.Current {
		t.Fatalf("against this shell (production) the dev service read as current: %+v", s)
	}
}

func TestRefreshServiceLeavesACurrentOrMissingServiceAlone(t *testing.T) {
	if !service.Supported() {
		t.Skip("no relay service on this platform")
	}
	stateDir, dir := sandboxService(t)
	if _, changed, err := RefreshService(t.Context(), stateDir); changed || err != nil {
		t.Fatalf("refreshed a service that is not installed: %v, %v", changed, err)
	}
	t.Setenv("TERMA_ENV", "dev")
	if err := RecordEnv(dir); err != nil {
		t.Fatal(err)
	}
	path := installDefinition(t, stateDir, callerEnv(), same)
	before, _ := os.ReadFile(path)
	t.Setenv("TERMA_ENV", "")
	if _, changed, err := RefreshService(t.Context(), stateDir); changed || err != nil {
		t.Fatalf("refreshed a current service: %v, %v", changed, err)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatal("a refresh rewrote a current service in the caller's environment")
	}
}

func TestAnEarlierTermasServiceIsStale(t *testing.T) {
	if !service.Supported() {
		t.Skip("no relay service on this platform")
	}
	stateDir, _ := sandboxService(t)
	installDefinition(t, stateDir, callerEnv(), func(def string) string {
		return def[:len(def)/2] + "<!-- relay serve -->" + def[len(def)/2:]
	})
	if s := CheckService(stateDir); !s.Installed || s.Current {
		t.Fatalf("an earlier terma's service reads as current: %+v", s)
	}
}

func TestARunningRelayRecordsItsEnvironment(t *testing.T) {
	t.Parallel()
	stateDir, dir, _ := setUpRelay(t)
	for _, tc := range []struct {
		name    string
		idle    time.Duration
		service bool
		launch  Launch
	}{{"hook-started", time.Hour, false, LaunchHook}, {"started by hand, never idling", 0, false, LaunchManual}, {"service", 0, true, LaunchService}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			c := runConfig(stateDir, tc.idle, nil)
			c.Environment, c.Version, c.Service, c.Launch = "dev", "1.2.0", tc.service, tc.launch
			done := make(chan error, 1)
			go func() { _, err := Run(ctx, c); done <- err }()
			for {
				if _, err := os.Stat(filepath.Join(dir, RunFile)); err == nil {
					break
				}
				select {
				case err := <-done:
					t.Fatalf("the relay exited before it recorded itself: %v", err)
				case <-ctx.Done():
					t.Fatal("the relay never recorded itself")
				case <-time.After(10 * time.Millisecond):
				}
			}
			info, ok := RunningRelay(dir)
			if !ok {
				t.Fatal("a relay that recorded itself does not read as running")
			}
			if info.PID != os.Getpid() || info.Environment != "dev" || info.Launch != tc.launch || info.Version != "1.2.0" {
				t.Fatalf("recorded %+v", info)
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if _, ok := RunningRelay(dir); ok {
				t.Fatal("a stopped relay still reads as running")
			}
			if _, err := os.Stat(filepath.Join(dir, RunFile)); !os.IsNotExist(err) {
				t.Fatalf("the record outlived its relay: %v", err)
			}
		})
	}
}

func TestARunningRelayOutlivesItsLostRecord(t *testing.T) {
	t.Parallel()
	for name, lose := range map[string]func(path string) error{
		"emptied": func(path string) error { return os.WriteFile(path, nil, 0o600) },
		"removed": config.Remove,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stateDir, dir, _ := setUpRelay(t)
			c := runConfig(stateDir, time.Hour, nil)
			c.Version = "1.2.0"
			relay := startRun(t, c)
			relay.await(t, "the relay")
			recorded := func() bool {
				for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
					if info, ok := RunningRelay(dir); ok && info.PID == os.Getpid() && info.Version == "1.2.0" && info.Routing {
						return true
					}
				}
				return false
			}
			if !recorded() {
				t.Fatal("the relay never recorded itself")
			}
			if err := lose(filepath.Join(dir, RunFile)); err != nil {
				t.Fatal(err)
			}
			if !PreRoutingGone(dir) {
				t.Fatal("a routing relay without its record reads as one that predates routing")
			}
			if !recorded() {
				t.Fatal("the relay did not restore its record")
			}
		})
	}
}

func TestARelayBlockedFromItsRoutingLockTakesItOnceItCan(t *testing.T) {
	t.Parallel()
	stateDir, dir, _ := setUpRelay(t)
	lock := filepath.Join(dir, RoutingLockFile)
	if err := os.Mkdir(lock, 0o700); err != nil {
		t.Fatal(err)
	}
	relay := startRun(t, runConfig(stateDir, time.Hour, nil))
	relay.await(t, "the relay")
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); !flock.Held(lock); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the relay never took its routing lock after the path recovered")
		}
	}
	if err := config.Remove(filepath.Join(dir, RunFile)); err != nil {
		t.Fatal(err)
	}
	if !PreRoutingGone(dir) {
		t.Fatal("losing the record withholds claims from a routing relay whose lock path recovered")
	}
	relay.stop(t, "the relay")
	if flock.Held(lock) {
		t.Fatal("the stopped relay kept its routing lock")
	}
}

func TestAStaleRunRecordIsNotARunningRelay(t *testing.T) {
	t.Parallel()
	_, dir, _ := setUpRelay(t)
	data, _ := json.Marshal(RunInfo{PID: os.Getpid(), Environment: "dev"})
	if err := os.WriteFile(filepath.Join(dir, RunFile), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if info, ok := RunningRelay(dir); ok {
		t.Fatalf("a crashed relay's record reads as running: %+v", info)
	}
}

func TestAnEarlierServiceRelayReadsAsTheService(t *testing.T) {
	t.Parallel()
	_, dir, _ := setUpRelay(t)
	unlock, err := flock.TryLock(filepath.Join(dir, LockFile))
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	record := `{"pid":` + strconv.Itoa(os.Getpid()) + `,"environment":"dev","service":true,"version":"0.9.0"}`
	if err := os.WriteFile(filepath.Join(dir, RunFile), []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	info, ok := RunningRelay(dir)
	if !ok || info.Launch != LaunchService {
		t.Fatalf("an earlier service relay reads as %+v, %v", info, ok)
	}
}
