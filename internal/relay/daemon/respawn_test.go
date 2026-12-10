package daemon

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/service"
)

const updated = "/opt/terma/1.3.0/terma"

type spawned struct {
	mu   sync.Mutex
	args [][]string
}

func (s *spawned) all() [][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.args)
}

func startsRecorded(t *testing.T) *spawned {
	s := &spawned{}
	was := start
	start = func(_, exe string, args ...string) error {
		s.mu.Lock()
		s.args = append(s.args, append([]string{exe}, args...))
		s.mu.Unlock()
		return nil
	}
	t.Cleanup(func() { start = was })
	return s
}

func noGateRestart(t *testing.T) *int {
	n := 0
	was := restartRelay
	restartRelay = func(string, string) { n++ }
	t.Cleanup(func() { restartRelay = was })
	return &n
}

func launch(t *testing.T, stateDir, addr string, args []string) *relayRun {
	t.Helper()
	c := runConfig(stateDir, 0, nil)
	c.Addr, c.Version, c.Follow = addr, "1.3.0", slices.Contains(args, "--follow")
	if args[0] != updated {
		t.Errorf("afterRelay started %q, want the updated binary %s", args[0], updated)
	}
	return startRun(t, c)
}

func waitsOrGivesWay(t *testing.T, r *relayRun, waiting <-chan struct{}) {
	t.Helper()
	select {
	case <-waiting:
	case <-r.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the relay afterRelay started neither waited nor gave way")
	}
}

func takesOver(t *testing.T, r *relayRun, dir string, restarts int) {
	t.Helper()
	select {
	case <-r.up:
	case <-r.done:
		t.Fatalf("the relay afterRelay started gave way to the routing gate (%+v) and the gate restarted %d relays: Running = %v", r.res, restarts, Running(dir))
	case <-time.After(5 * time.Second):
		t.Fatal("no relay took over once the routing gate let go")
	}
}

func TestAnUpdatedRelaysReplacementWaitsOutARoutingGateThatHeldTheLockFirst(t *testing.T) {
	runsThis(t, false)
	stateDir, dir, _ := setUpRelay(t)
	addr := freeAddr(t)
	starts := startsRecorded(t)
	restarts := noGateRestart(t)
	waiting := make(chan struct{}, 4)
	wasWaiting := followWaiting
	followWaiting = func() { waiting <- struct{}{} }
	t.Cleanup(func() { followWaiting = wasWaiting })

	var child *relayRun
	err := WithRoutingRelayGate(stateDir, "1.3.0", func() error {
		RespawnFrom(updated, stateDir, "1.3.0")
		got := starts.all()
		if len(got) != 1 {
			t.Errorf("afterRelay started %d relays while the gate held the lock, want 1: %q", len(got), got)
			return nil
		}
		child = launch(t, stateDir, addr, got[0])
		waitsOrGivesWay(t, child, waiting)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if child == nil {
		t.Fatalf("no relay runs after the gate let go: the gate restarted %d, Running = %v", *restarts, Running(dir))
	}
	takesOver(t, child, dir, *restarts)
}

func TestAnUpdatedRelaysReplacementWaitsOutARoutingGateThatTookTheLockBeforeItStarted(t *testing.T) {
	runsThis(t, false)
	stateDir, dir, _ := setUpRelay(t)
	addr := freeAddr(t)
	starts := startsRecorded(t)
	restarts := noGateRestart(t)
	waiting := make(chan struct{}, 4)
	wasWaiting := followWaiting
	followWaiting = func() { waiting <- struct{}{} }
	t.Cleanup(func() { followWaiting = wasWaiting })

	RespawnFrom(updated, stateDir, "1.3.0")
	got := starts.all()
	if len(got) != 1 {
		t.Fatalf("afterRelay started %d relays with the lock free, want 1: %q", len(got), got)
	}
	var child *relayRun
	err := WithRoutingRelayGate(stateDir, "1.3.0", func() error {
		child = launch(t, stateDir, addr, got[0])
		waitsOrGivesWay(t, child, waiting)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	takesOver(t, child, dir, *restarts)
}

func TestAnUpdatedRelaysReplacementLeavesARelayThatAlreadyTookOver(t *testing.T) {
	for _, tc := range []struct {
		name, running string
		follows       bool
	}{
		{"the same release", "1.3.0", false},
		{"a newer release", "1.4.0", false},
		{"an older release", "1.2.0", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runsThis(t, false)
			stateDir, dir, _ := setUpRelay(t)
			starts := startsRecorded(t)
			c := runConfig(stateDir, 0, nil)
			c.Version = tc.running
			r := startRun(t, c)
			awaitRecord(t, r, dir)
			info, _ := RunningRelay(dir)

			RespawnFrom(updated, stateDir, "1.3.0")
			got := starts.all()
			var want [][]string
			if tc.follows {
				want = [][]string{{updated, "--follow"}}
			}
			if !slices.EqualFunc(got, want, slices.Equal) {
				t.Fatalf("afterRelay with %s running started %q", tc.running, got)
			}
			_, err := os.Stat(filepath.Join(dir, ReplaceFile))
			if asked := err == nil; asked != tc.follows {
				t.Fatalf("afterRelay with %s (pid %d) running asked it to step aside: %v", tc.running, info.PID, asked)
			}
		})
	}
}

func TestAnUpdatedRelaysReplacementDefersToAWaitingServiceOrFollower(t *testing.T) {
	for _, tc := range []struct {
		name, held string
		runsThis   bool
		asks       bool
	}{
		{"a service of the updated terma waits", ServiceWaitFile, true, false},
		{"a follower waits", FollowLockFile, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			was := serviceRunsThis
			serviceRunsThis = func(_, exe string) bool { return tc.runsThis && exe == updated }
			t.Cleanup(func() { serviceRunsThis = was })
			stateDir, dir, _ := setUpRelay(t)
			starts := startsRecorded(t)
			unlock, err := flock.TryLock(filepath.Join(dir, tc.held))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(unlock)
			before := followAsked(dir)

			RespawnFrom(updated, stateDir, "1.3.0")
			if got := starts.all(); len(got) != 0 {
				t.Fatalf("afterRelay started %q beside the relay waiting on %s", got, tc.held)
			}
			if asked := followAsked(dir) != before; asked != tc.asks {
				t.Fatalf("afterRelay asked the waiting relay to keep waiting: %v, want %v", asked, tc.asks)
			}
		})
	}
}

func serviceOfAnUpdatedTerma(t *testing.T) (stateDir, dir, exe string) {
	t.Helper()
	stateDir, dir = sandboxService(t)
	if err := os.WriteFile(claim.TokenPath(stateDir), []byte("tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	exe = filepath.Join(t.TempDir(), "terma")
	if err := os.WriteFile(exe, []byte("terma 1.3.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	m, err := serviceWith(stateDir, relayEnv(dir))
	if err != nil {
		t.Fatal(err)
	}
	m.Exe = exe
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
	if err := os.WriteFile(path, []byte(def), 0o644); err != nil {
		t.Fatal(err)
	}
	return stateDir, dir, exe
}

func TestAnUpdatedRelaysReplacementLeavesTheUpdatedTermasWaitingServiceToTakeOver(t *testing.T) {
	if !service.Supported() {
		t.Skip("no relay service on this platform")
	}
	stateDir, dir, exe := serviceOfAnUpdatedTerma(t)
	unmark, err := flock.TryLock(filepath.Join(dir, ServiceWaitFile))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unmark)
	starts := startsRecorded(t)

	RespawnFrom(exe, stateDir, "1.3.0")
	if got := starts.all(); len(got) != 0 {
		t.Fatalf("afterRelay started %q beside the service of the terma it updated to, which waits to take over", got)
	}
}

func TestAnUpdatedRelaysReplacementSupersedesAnOlderServiceRelayOfTheUpdatedTerma(t *testing.T) {
	if !service.Supported() {
		t.Skip("no relay service on this platform")
	}
	stateDir, dir, exe := serviceOfAnUpdatedTerma(t)
	starts := startsRecorded(t)
	c := runConfig(stateDir, 0, nil)
	c.Version, c.Service = "1.2.0", true
	r := startRun(t, c)
	awaitRecord(t, r, dir)
	info, _ := RunningRelay(dir)

	RespawnFrom(exe, stateDir, "1.3.0")
	data, err := os.ReadFile(filepath.Join(dir, ReplaceFile))
	if err != nil {
		t.Fatalf("afterRelay left the older service relay (pid %d) of the terma it updated to running: %v", info.PID, err)
	}
	if want := strconv.Itoa(info.PID) + "\n"; string(data) != want {
		t.Fatalf("afterRelay asked %q to step aside, want %q", data, want)
	}
	if got := starts.all(); len(got) != 0 {
		t.Fatalf("afterRelay started %q beside a service relay, which its supervisor restarts", got)
	}
}
