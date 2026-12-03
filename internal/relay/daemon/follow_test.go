package daemon

import (
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
)

func followed(t *testing.T) func() []string {
	var mu sync.Mutex
	var dirs []string
	was := follow
	follow = func(dir, exe string) {
		mu.Lock()
		if exe != "" {
			dir += ":" + exe
		}
		dirs = append(dirs, dir)
		mu.Unlock()
	}
	t.Cleanup(func() { follow = was })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(dirs)
	}
}

func TestASupersededRelayIsFollowedUnlessTheServiceTakesOver(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		service, runsThis, waiting bool
		followed                   bool
	}{
		{"hook relay, no service of this terma", false, false, false, true},
		{"hook relay, a service of this terma, not waiting", false, true, false, true},
		{"hook relay, a service of this terma waiting", false, true, true, false},
		{"service relay", true, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runsThis(t, tc.runsThis)
			calls := followed(t)
			stateDir, dir, _ := setUpRelay(t)
			if tc.waiting {
				unmark, err := flock.TryLock(filepath.Join(dir, ServiceWaitFile))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(unmark)
			}
			c := runConfig(stateDir, 0, nil)
			c.Version, c.Service = "1.2.0", tc.service
			r := startRun(t, c)
			awaitRecord(t, r, dir)
			Spawn(stateDir, "1.3.0")
			var want []string
			if tc.followed {
				want = []string{claim.Dir(stateDir)}
			}
			if got := calls(); !slices.Equal(got, want) {
				t.Fatalf("followers started for %v, want %v", got, want)
			}
		})
	}
}

func TestAFollowerRunsTheBinaryItsSpawnerNames(t *testing.T) {
	runsThis(t, false)
	calls := followed(t)
	stateDir, _, _ := setUpRelay(t)
	c := runConfig(stateDir, 0, nil)
	c.Version = "1.2.0"
	r := startRun(t, c)
	awaitRecord(t, r, claim.Dir(stateDir))
	SpawnFrom("/opt/homebrew/bin/terma", stateDir, "1.3.0")
	if got, want := calls(), []string{claim.Dir(stateDir) + ":/opt/homebrew/bin/terma"}; !slices.Equal(got, want) {
		t.Fatalf("followers started for %v, want %v", got, want)
	}
	SpawnFrom("/opt/homebrew/bin/terma", stateDir, "")
	if got := calls(); len(got) != 1 {
		t.Fatalf("a spawn naming no version superseded the relay: %v", got)
	}
}

func TestAFollowerTakesOverOnceTheRelayIsGone(t *testing.T) {
	stateDir, dir, _ := setUpRelay(t)
	addr := freeAddr(t)
	c := runConfig(stateDir, 0, nil)
	c.Addr = addr
	old := startRun(t, c)
	awaitRecord(t, old, dir)

	waiting := make(chan struct{}, 1)
	was := followWaiting
	followWaiting = func() { waiting <- struct{}{} }
	t.Cleanup(func() { followWaiting = was })

	f := runConfig(stateDir, 0, nil)
	f.Addr, f.Follow = addr, true
	follower := startRun(t, f)
	select {
	case <-waiting:
	case <-follower.done:
		t.Fatalf("the follower gave way with no other waiting: %+v", follower.res)
	case <-time.After(5 * time.Second):
		t.Fatal("the follower never started waiting")
	}
	if res := run(t, f); !res.AlreadyRunning {
		t.Fatalf("a second follower = %+v, want it to give way", res)
	}
	select {
	case <-follower.up:
		t.Fatal("the follower listened while the relay it follows ran")
	case <-follower.done:
		t.Fatalf("the follower gave up while the relay it follows ran: %+v", follower.res)
	case <-time.After(time.Second):
	}

	askToMakeWay(t, dir)
	select {
	case <-old.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the relay never stepped aside")
	}
	gone := time.Now()
	follower.await(t, "the follower")
	if took := time.Since(gone); took > 2*time.Second {
		t.Errorf("the follower listened %v after the relay it follows was gone", took)
	}
}

func TestAWaitingServiceRelayMarksItself(t *testing.T) {
	stateDir, dir, _ := setUpRelay(t)
	unlock, err := flock.TryLock(filepath.Join(dir, LockFile))
	if err != nil {
		t.Fatal(err)
	}
	c := runConfig(stateDir, 0, nil)
	c.Service = true
	r := startRun(t, c)
	for deadline := time.Now().Add(5 * time.Second); !serviceWaiting(dir); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the waiting service relay never marked itself")
		}
	}
	unlock()
	r.await(t, "the service relay")
	if serviceWaiting(dir) {
		t.Error("the service relay still marks itself waiting once it runs")
	}
}
