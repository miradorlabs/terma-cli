package daemon

import (
	"testing"
	"time"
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
	shortFollow(t, time.Second, 2*time.Second)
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
	time.Sleep(followSlack + replacedMaxWait/2)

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

	gaveUp := make(chan struct{}, 4)
	first := true
	was := followGaveUp
	followGaveUp = func() {
		if first {
			first = false
			followSlack = 10 * time.Second
			askToFollow(dir)
		}
		gaveUp <- struct{}{}
	}
	t.Cleanup(func() { followGaveUp = was })
	f := runConfig(stateDir, 0, nil)
	f.Addr, f.Follow = addr, true
	follower := startRun(t, f)
	select {
	case <-gaveUp:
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
