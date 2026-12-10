package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/flock"
)

func shortFollow(t *testing.T, maxWait, slack time.Duration) {
	wasWait, wasSlack := replacedMaxWait, followSlack
	replacedMaxWait, followSlack = maxWait, slack
	t.Cleanup(func() { replacedMaxWait, followSlack = wasWait, wasSlack })
}

func awaitFollowing(t *testing.T) func(*relayRun) {
	waiting := make(chan struct{}, 4)
	was := followWaiting
	followWaiting = func() { waiting <- struct{}{} }
	t.Cleanup(func() { followWaiting = was })
	return func(r *relayRun) {
		t.Helper()
		select {
		case <-waiting:
		case <-r.done:
			t.Fatalf("the follower gave way before it waited: %+v", r.res)
		case <-time.After(5 * time.Second):
			t.Fatal("the follower never started waiting")
		}
	}
}

func TestAFollowerWaitingSinceAnEarlierSupersedeTakesOverFromTheRelayANewerTermaReplaces(t *testing.T) {
	shortFollow(t, 3*time.Second, 3*time.Second)
	runsThis(t, false)
	stateDir, dir, token := setUpRelay(t)
	addr := freeAddr(t)
	c := runConfig(stateDir, 0, nil)
	c.Addr, c.Version = addr, "1.2.0"
	held := startRun(t, c)
	awaitRecord(t, held, dir)
	postSessionlessSpans(t, addr, token, 5)

	waited := awaitFollowing(t)
	f := runConfig(stateDir, 0, nil)
	f.Addr, f.Follow, f.Version = addr, true, "1.2.0"
	follower := startRun(t, f)
	waited(follower)
	time.Sleep(replacedMaxWait + followSlack - 2*time.Second)

	Spawn(stateDir, "1.3.0")
	select {
	case <-held.done:
	case <-time.After(replacedMaxWait + 5*time.Second):
		t.Fatal("the superseded relay never stepped aside")
	}
	if !held.res.Replaced {
		t.Fatalf("the superseded relay = %+v, want Replaced", held.res)
	}
	select {
	case <-follower.up:
	case <-follower.done:
		t.Fatalf("the follower gave up before the relay it follows stepped aside (%+v), leaving no relay: Running = %v", follower.res, Running(dir))
	case <-time.After(5 * time.Second):
		t.Fatal("no relay took over from the superseded one")
	}
}

func TestAFollowerKeepsWaitingWhenAskedAgainAsItGivesUp(t *testing.T) {
	shortFollow(t, 0, 100*time.Millisecond)
	stateDir, dir, _ := setUpRelay(t)
	addr := freeAddr(t)
	c := runConfig(stateDir, 0, nil)
	c.Addr = addr
	held := startRun(t, c)
	awaitRecord(t, held, dir)

	gaveUp := make(chan error, 4)
	first := true
	was := followGaveUp
	followGaveUp = func() {
		if !first {
			gaveUp <- nil
			return
		}
		first = false
		followSlack = 10 * time.Second
		askToFollow(dir)
		unfollow, err := flock.TryLock(filepath.Join(dir, FollowLockFile))
		if err == nil {
			unfollow()
			err = errors.New("the follower had released its lock before its last look")
		} else if flock.IsBusy(err) {
			err = nil
		}
		gaveUp <- err
	}
	t.Cleanup(func() { followGaveUp = was })
	f := runConfig(stateDir, 0, nil)
	f.Addr, f.Follow = addr, true
	follower := startRun(t, f)
	select {
	case err := <-gaveUp:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the follower never reached its deadline")
	}
	select {
	case <-follower.done:
		t.Fatalf("the follower gave up although a hook asked again as it did: %+v", follower.res)
	case <-time.After(300 * time.Millisecond):
	}
	askToMakeWay(t, dir)
	select {
	case <-held.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the relay never stepped aside")
	}
	follower.await(t, "the follower")
}

func followingAHeldLock(t *testing.T) string {
	t.Helper()
	_, dir, _ := setUpRelay(t)
	unlock, err := flock.TryLock(filepath.Join(dir, LockFile))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unlock)
	return dir
}

func countGiveUps(t *testing.T, then func(n int)) *int {
	n := 0
	was := followGaveUp
	followGaveUp = func() {
		n++
		if then != nil {
			then(n)
		}
	}
	t.Cleanup(func() { followGaveUp = was })
	return &n
}

func followUntilItGivesUp(t *testing.T, dir string) {
	t.Helper()
	unlock, busy, err := followTurn(t.Context(), dir)
	if unlock != nil || busy || err != nil {
		t.Fatalf("followTurn = %v, busy %v, %v; want it to give up", unlock != nil, busy, err)
	}
	unfollow, err := flock.TryLock(filepath.Join(dir, FollowLockFile))
	if err != nil {
		t.Fatalf("the follower kept %s after it gave up: %v", FollowLockFile, err)
	}
	unfollow()
}

func makeAskUnreadable(t *testing.T, dir string) {
	t.Helper()
	path := filepath.Join(dir, FollowAskedFile)
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestAFollowerNobodyAsksAgainGivesUpAtItsDeadline(t *testing.T) {
	shortFollow(t, 0, 50*time.Millisecond)
	for _, tc := range []struct {
		name  string
		asked bool
	}{
		{"never asked", false},
		{"asked before it began", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := followingAHeldLock(t)
			if tc.asked {
				askToFollow(dir)
			}
			gaveUp := countGiveUps(t, nil)
			followUntilItGivesUp(t, dir)
			if *gaveUp != 1 {
				t.Fatalf("the follower reached its deadline %d times, want once", *gaveUp)
			}
		})
	}
}

func TestAFollowerThatCannotReadTheAskWaitsAtMostOneMoreRound(t *testing.T) {
	shortFollow(t, 0, 50*time.Millisecond)
	t.Run("unreadable throughout", func(t *testing.T) {
		dir := followingAHeldLock(t)
		makeAskUnreadable(t, dir)
		if got := followAsked(dir); got != "unreadable" {
			t.Fatalf("followAsked = %q, want the unreadable marker", got)
		}
		gaveUp := countGiveUps(t, nil)
		followUntilItGivesUp(t, dir)
		if *gaveUp != 1 {
			t.Fatalf("the follower reached its deadline %d times, want once", *gaveUp)
		}
	})
	t.Run("asked unreadably at the deadline", func(t *testing.T) {
		dir := followingAHeldLock(t)
		gaveUp := countGiveUps(t, func(n int) {
			if n == 1 {
				makeAskUnreadable(t, dir)
			}
		})
		followUntilItGivesUp(t, dir)
		if *gaveUp != 2 {
			t.Fatalf("the follower reached its deadline %d times, want twice", *gaveUp)
		}
	})
}
