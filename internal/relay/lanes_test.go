package relay

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

func laneRelay(t *testing.T, u *signInUpstream, signIn SignIn, key string, retry time.Duration) (*Relay, *httptest.Server) {
	t.Helper()
	r := newRelay(Options{Dir: t.TempDir(), Token: token, Hold: time.Minute, SignIn: signIn,
		Lookup: func(string, time.Time) (claim.Claim, bool) { return claim.Claim{ProjectID: "p1"}, true },
		Resolve: func(claim.Claim) (Policy, error) {
			return Policy{Endpoint: u.srv.URL, Key: key, IncludePrompts: true, IncludeToolContent: true}, nil
		}})
	r.unreadableRetry = retry
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	srv := httptest.NewServer(r.Handler())
	t.Cleanup(srv.Close)
	return r, srv
}

func queuedIn(r *Relay) int {
	routes, _ := r.outbox.routes()
	n := 0
	for _, rt := range routes {
		entries, _ := r.outbox.list(rt)
		n += len(entries)
	}
	return n
}

func TestAServerKeysPartLandsOnTheNoPersonRoute(t *testing.T) {
	t.Parallel()
	u := newSignInUpstream(t, http.StatusServiceUnavailable)
	r, srv := laneRelay(t, u, &testSignIn{account: sendas.NoPersonLane}, "server-key", time.Second)
	post(t, srv, "/v1/logs", oneLog("keyed"), "application/x-protobuf", token, false)
	if entries, _ := r.outbox.list(routeOf(sendas.NoPersonLane, claim.Claim{ProjectID: "p1"})); len(entries) != 1 {
		routes, _ := r.outbox.routes()
		t.Fatalf("the no_person lane holds %d parts; routes %v", len(entries), routes)
	}
	waitForCounters(t, r, func(c map[string]int) bool { return c["forwarded.logs"] == 1 })
	if got := u.requests(); len(got) != 2 || got[1] != "Bearer server-key " {
		t.Fatalf("sent %q, want the part sent again with the key", got)
	}
}

func TestEachLaneLeavesOnlyUnderItsOwnCredential(t *testing.T) {
	t.Parallel()
	r := newRelay(Options{Dir: t.TempDir(), Token: token, SignIn: &testSignIn{account: accountA}})
	for _, c := range []struct {
		account   string
		serverKey bool
		may       bool
	}{
		{sendas.NoPersonLane, true, true},
		{sendas.NoPersonLane, false, false},
		{accountA, false, true},
		{accountA, true, false},
		{accountB, false, false},
		{"", true, false},
		{"", false, false},
		{"ambiguous", true, false},
		{"ambiguous", false, false},
		{sendas.AccountUnreadable, false, false},
	} {
		if got := r.mayLeave(routeOf(c.account, claim.Claim{ProjectID: "p1"}), c.serverKey); got != c.may {
			t.Errorf("lane %q under a server key %v: may leave %v, want %v", c.account, c.serverKey, got, c.may)
		}
	}
	keyed := newRelay(Options{Dir: t.TempDir(), Token: token, SignIn: &testSignIn{account: sendas.NoPersonLane}})
	if keyed.mayLeave(routeOf(sendas.NoPersonLane, claim.Claim{ProjectID: "p1"}), false) {
		t.Error("no person's parts may leave with no server key")
	}
}

func TestAPersonsSignInNeverSendsTheNoPersonRoute(t *testing.T) {
	t.Parallel()
	u := newSignInUpstream(t)
	dir := t.TempDir()
	queue(t, dir, sendas.NoPersonLane)
	signedInRelay(t, u, &testSignIn{account: accountA}, dir)
	time.Sleep(200 * time.Millisecond)
	if got := u.requests(); len(got) != 0 {
		t.Fatalf("sent %q: no person's part left under a person's sign-in", got)
	}
	if entries, _ := (outbox{dir: dir}).list(routeOf(sendas.NoPersonLane, claim.Claim{ProjectID: "p1"})); len(entries) != 1 {
		t.Fatalf("the no_person lane holds %d parts, want its one kept", len(entries))
	}
}

func TestASignedOutPartIsLostAndCounted(t *testing.T) {
	t.Parallel()
	u := newSignInUpstream(t)
	r, srv := laneRelay(t, u, &testSignIn{}, "", time.Second)
	post(t, srv, "/v1/logs", oneLog("signed out"), "application/x-protobuf", token, false)
	waitForCounters(t, r, func(c map[string]int) bool { return c["dropped.signed_out.logs"] == 1 })
	if n := queuedIn(r); n != 0 {
		t.Fatalf("the outbox holds %d parts collected signed out", n)
	}
	r.flushLosses()
	if l, err := ReadOutboxLosses(r.outbox.dir); err != nil || l.Counts["signed_out"] != 1 || l.Last.IsZero() {
		t.Fatalf("losses = %+v, %v; want one signed_out", l, err)
	}
	if n := len(u.requests()); n != 0 {
		t.Fatalf("%d requests for a part collected signed out", n)
	}
}

type scriptedSignIn struct {
	testSignIn
	smu      sync.Mutex
	accounts []string
	asked    int
}

func (s *scriptedSignIn) Account() string { a, _ := s.Lane(); return a }

func (s *scriptedSignIn) Lane() (string, uint64) {
	s.smu.Lock()
	defer s.smu.Unlock()
	s.asked++
	s.set(s.accounts[min(s.asked, len(s.accounts))-1])
	return s.testSignIn.Lane()
}

func (s *scriptedSignIn) asks() int {
	s.smu.Lock()
	defer s.smu.Unlock()
	return s.asked
}

func TestAnUnreadableSignInIsRetriedThenLost(t *testing.T) {
	t.Parallel()
	u := newSignInUpstream(t)
	signIn := &scriptedSignIn{accounts: []string{sendas.AccountUnreadable}}
	r, srv := laneRelay(t, u, signIn, "", 300*time.Millisecond)
	start := time.Now()
	post(t, srv, "/v1/logs", oneLog("unreadable"), "application/x-protobuf", token, false)
	if waited := time.Since(start); waited < 300*time.Millisecond || waited > 3*time.Second {
		t.Fatalf("the export was answered after %v; want it to wait out the retry, and no longer", waited)
	}
	if n := signIn.asks(); n < 3 {
		t.Fatalf("the sign-in was asked %d times; want it asked again", n)
	}
	waitForCounters(t, r, func(c map[string]int) bool { return c["dropped.unreadable.logs"] == 1 })
	if n := queuedIn(r); n != 0 {
		t.Fatalf("the outbox holds %d parts collected while unreadable", n)
	}
	r.flushLosses()
	if l, err := ReadOutboxLosses(r.outbox.dir); err != nil || l.Counts["unreadable"] != 1 {
		t.Fatalf("losses = %+v, %v; want one unreadable", l, err)
	}
}

func TestAFirstExportBeforeAnyLaneTakesTheLaneItsRetryReads(t *testing.T) {
	t.Parallel()
	u := newSignInUpstream(t)
	signIn := &scriptedSignIn{accounts: []string{sendas.AccountUnreadable, sendas.AccountUnreadable, accountB}}
	r, srv := laneRelay(t, u, signIn, "", 3*time.Second)
	post(t, srv, "/v1/logs", oneLog("mid-swap"), "application/x-protobuf", token, false)
	waitFor(t, func() bool { return len(u.requests()) == 1 })
	if got := u.requests()[0]; got != "Bearer token-"+accountB+" p1" {
		t.Fatalf("sent %q, want B's token", got)
	}
	if c := r.Stats().Snapshot().Counters; c["dropped.unreadable.logs"] != 0 {
		t.Fatalf("counters %v: the swap was counted as a loss", c)
	}
}

func TestASwitchKeepsTheQueuedPartsTheirCollectors(t *testing.T) {
	t.Parallel()
	u := newSignInUpstream(t, http.StatusServiceUnavailable)
	signIn := &testSignIn{account: accountA}
	r, srv := laneRelay(t, u, signIn, "", time.Second)
	post(t, srv, "/v1/logs", oneLog("A's"), "application/x-protobuf", token, false)
	waitFor(t, func() bool { return len(u.requests()) == 1 })
	signIn.set("")
	post(t, srv, "/v1/logs", oneLog("signed out"), "application/x-protobuf", token, false)
	signIn.set(accountB)
	post(t, srv, "/v1/logs", oneLog("B's"), "application/x-protobuf", token, false)
	waitFor(t, func() bool { return len(u.requests()) == 2 })
	time.Sleep(2500 * time.Millisecond)
	if got := u.requests(); !slices.Equal(got, []string{"Bearer token-" + accountA + " p1", "Bearer token-" + accountB + " p1"}) {
		t.Fatalf("sent %q; want A's failed send, then only B's own part under B", got)
	}
	if entries, _ := r.outbox.list(routeOf(accountA, claim.Claim{ProjectID: "p1"})); len(entries) != 1 {
		t.Fatalf("A's lane holds %d parts, want A's one", len(entries))
	}
	if c := r.Stats().Snapshot().Counters; c["dropped.signed_out.logs"] != 1 {
		t.Fatalf("counters %v; want the signed-out part counted", c)
	}
}

func TestTheHeartbeatCarriesLossesByReason(t *testing.T) {
	t.Parallel()
	u := newSignInUpstream(t)
	var mu sync.Mutex
	var beats []*logspb.LogsData
	signIn := &testSignIn{}
	r := newRelay(Options{Dir: t.TempDir(), Token: token, SignIn: signIn,
		Lookup: func(string, time.Time) (claim.Claim, bool) { return claim.Claim{ProjectID: "p1"}, true },
		Resolve: func(claim.Claim) (Policy, error) {
			return Policy{Endpoint: u.srv.URL, IncludePrompts: true, IncludeToolContent: true}, nil
		},
		HeartbeatSend: func(_ context.Context, b *logspb.LogsData) error {
			mu.Lock()
			beats = append(beats, b)
			mu.Unlock()
			return nil
		}})
	r.unreadableRetry = 10 * time.Millisecond
	srv := httptest.NewServer(r.Handler())
	defer srv.Close()
	post(t, srv, "/v1/logs", oneLog("signed out"), "application/x-protobuf", token, false)
	signIn.set(sendas.AccountUnreadable)
	post(t, srv, "/v1/logs", oneLog("unreadable"), "application/x-protobuf", token, false)
	if err := r.heartbeat(t.Context(), "request", ""); err != nil {
		t.Fatal(err)
	}
	got := beatCounters(snapshot(t, &mu, &beats)[0].ResourceLogs[0].ScopeLogs[0].LogRecords[0])
	if got["dropped.signed_out.logs"] != 1 || got["dropped.unreadable.logs"] != 1 {
		t.Fatalf("beat counters %v; want one signed_out and one unreadable", got)
	}
}

func TestALostPartIsNeverHeld(t *testing.T) {
	t.Parallel()
	signIn := &scriptedSignIn{accounts: []string{accountA, accountA, sendas.AccountUnreadable}}
	r := newRelay(Options{Dir: t.TempDir(), Token: token, Hold: time.Minute, SignIn: signIn,
		Lookup:  func(string, time.Time) (claim.Claim, bool) { return claim.Claim{ProjectID: "p1"}, true },
		Resolve: func(claim.Claim) (Policy, error) { return Policy{}, ErrNoKey }})
	r.unreadableRetry = 10 * time.Millisecond
	srv := httptest.NewServer(r.Handler())
	defer srv.Close()
	postProto(t, srv, "/v1/logs", logsOf("genuine", 1))
	postProto(t, srv, "/v1/logs", logsOf("unreadable", maxHeld))
	r.sweep()
	r.mu.Lock()
	genuine, unreadable, heldN := len(r.held["genuine"]), len(r.held["unreadable"]), r.heldN
	r.mu.Unlock()
	if genuine != 1 || unreadable != 0 || heldN != 1 {
		t.Fatalf("held %d genuine, %d unreadable parts (%d records); want only the genuine one", genuine, unreadable, heldN)
	}
	l, err := ReadOutboxLosses(r.outbox.dir)
	if err != nil || l.Counts["unreadable"] != maxHeld || l.Counts[lostPolicyTimeout] != 0 {
		t.Fatalf("losses = %+v, %v; want %d unreadable and none held", l, err, maxHeld)
	}
}

func TestAStillUnreadableSignInIsNotWaitedOutAgain(t *testing.T) {
	t.Parallel()
	u := newSignInUpstream(t)
	signIn := &countedSignIn{testSignIn: testSignIn{account: sendas.AccountUnreadable}}
	const retry = time.Second
	r, srv := laneRelay(t, u, signIn, "", retry)
	post(t, srv, "/v1/logs", oneLog("first"), "application/x-protobuf", token, false)
	before := signIn.reads()
	post(t, srv, "/v1/logs", oneLog("second"), "application/x-protobuf", token, false)
	if n := signIn.reads() - before; n > int(unreadableBrief/unreadablePoll)+1 {
		t.Fatalf("the second export read the sign-in %d times; want only a couple of polls, not the retry's %d", n, int(retry/unreadablePoll)+1)
	}
	waitForCounters(t, r, func(c map[string]int) bool { return c["dropped.unreadable.logs"] == 2 })
	signIn.set(accountA)
	post(t, srv, "/v1/logs", oneLog("readable"), "application/x-protobuf", token, false)
	signIn.set(sendas.AccountUnreadable)
	start := time.Now()
	post(t, srv, "/v1/logs", oneLog("unreadable again"), "application/x-protobuf", token, false)
	if waited := time.Since(start); waited < retry {
		t.Fatalf("after a readable sign-in, an export waited only %v; want the retry again", waited)
	}
}

type countedSignIn struct {
	testSignIn
	n atomic.Int64
}

func (s *countedSignIn) Lane() (string, uint64) {
	s.n.Add(1)
	return s.testSignIn.Lane()
}

func (s *countedSignIn) reads() int { return int(s.n.Load()) }

type readsAgainSignIn struct {
	testSignIn
	armed bool
}

func (s *readsAgainSignIn) arm() {
	s.mu.Lock()
	s.armed = true
	s.mu.Unlock()
}

func (s *readsAgainSignIn) Account() string { a, _ := s.Lane(); return a }

func (s *readsAgainSignIn) Lane() (string, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, gen := s.account, s.gen
	if s.armed {
		s.armed = false
		s.setLocked(accountA)
	}
	return a, gen
}

func TestASignInThatReadsAgainAfterAFailedRetryIsUsed(t *testing.T) {
	t.Parallel()
	u := newSignInUpstream(t)
	signIn := &readsAgainSignIn{testSignIn: testSignIn{account: sendas.AccountUnreadable}}
	r, srv := laneRelay(t, u, signIn, "", 300*time.Millisecond)
	post(t, srv, "/v1/logs", oneLog("first"), "application/x-protobuf", token, false)
	signIn.arm()
	post(t, srv, "/v1/logs", oneLog("second"), "application/x-protobuf", token, false)
	waitForCounters(t, r, func(c map[string]int) bool { return c["forwarded.logs"] == 1 })
	if c := r.Stats().Snapshot().Counters; c["dropped.unreadable.logs"] != 1 {
		t.Fatalf("counters %v; want only the first export lost", c)
	}
}

type rewrittenSignIn struct {
	testSignIn
	until  time.Time
	misses int
}

func (s *rewrittenSignIn) rewrite(account string, takes time.Duration) {
	s.mu.Lock()
	s.setLocked(account)
	s.until = time.Now().Add(takes)
	s.mu.Unlock()
}

func (s *rewrittenSignIn) missed() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.misses
}

func (s *rewrittenSignIn) Account() string { a, _ := s.Lane(); return a }

func (s *rewrittenSignIn) Lane() (string, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Now().Before(s.until) {
		s.misses++
		return sendas.AccountUnreadable, 0
	}
	return s.account, s.gen
}

func TestARetryEndsOnlyOnTheLaneReadLast(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, after string
		kept        bool
	}{
		{"rotation", accountA, true},
		{"another person", accountB, false},
		{"a server key", sendas.NoPersonLane, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			signIn := &rewrittenSignIn{testSignIn: testSignIn{account: accountA}}
			r := newRelay(Options{Dir: t.TempDir(), Token: token, Hold: time.Minute, SignIn: signIn,
				Lookup: func(string, time.Time) (claim.Claim, bool) { return claim.Claim{ProjectID: "p1"}, true },
				Resolve: func(claim.Claim) (Policy, error) {
					return Policy{Endpoint: "http://127.0.0.1:1", IncludePrompts: true, IncludeToolContent: true}, nil
				}})
			r.unreadableRetry = time.Second
			srv := httptest.NewServer(r.Handler())
			defer srv.Close()
			postProto(t, srv, "/v1/logs", logsOf("first", 1))
			signIn.rewrite(c.after, 5*unreadablePoll)
			start := time.Now()
			postProto(t, srv, "/v1/logs", logsOf("second", 1))
			if waited := time.Since(start); waited < unreadablePoll {
				t.Fatalf("the second export waited %v; want it read mid-write, then again", waited)
			}
			r.sweep()
			inA, _ := r.outbox.list(routeOf(accountA, claim.Claim{ProjectID: "p1"}))
			inAfter, _ := r.outbox.list(routeOf(c.after, claim.Claim{ProjectID: "p1"}))
			l, err := ReadOutboxLosses(r.outbox.dir)
			if err != nil {
				t.Fatal(err)
			}
			if c.kept {
				if len(inA) != 2 || l.Counts["unreadable"] != 0 {
					t.Fatalf("A's lane holds %d parts, %d lost; want both kept in it", len(inA), l.Counts["unreadable"])
				}
				return
			}
			if len(inA) != 1 || len(inAfter) != 0 || l.Counts["unreadable"] != 1 {
				t.Fatalf("A's lane holds %d parts, the new lane %d, %d lost unreadable; want the second lost, in neither", len(inA), len(inAfter), l.Counts["unreadable"])
			}
		})
	}
}

func rewriteRelay(t *testing.T, signIn SignIn) (*Relay, *httptest.Server) {
	t.Helper()
	r := newRelay(Options{Dir: t.TempDir(), Token: token, Hold: time.Minute, SignIn: signIn,
		Lookup: func(string, time.Time) (claim.Claim, bool) { return claim.Claim{ProjectID: "p1"}, true },
		Resolve: func(claim.Claim) (Policy, error) {
			return Policy{Endpoint: "http://127.0.0.1:1", IncludePrompts: true, IncludeToolContent: true}, nil
		}})
	r.unreadableRetry = time.Second
	srv := httptest.NewServer(r.Handler())
	t.Cleanup(srv.Close)
	return r, srv
}

func laneParts(t *testing.T, r *Relay, account string) (queued, unreadable int) {
	t.Helper()
	r.sweep()
	entries, _ := r.outbox.list(routeOf(account, claim.Claim{ProjectID: "p1"}))
	l, err := ReadOutboxLosses(r.outbox.dir)
	if err != nil {
		t.Fatal(err)
	}
	return len(entries), l.Counts["unreadable"]
}

func TestARetryIsNotSettledByAnotherExportsRead(t *testing.T) {
	t.Parallel()
	signIn := &rewrittenSignIn{testSignIn: testSignIn{account: accountA}}
	r, srv := rewriteRelay(t, signIn)
	signIn.rewrite(accountB, time.Hour)
	done := exportAsync(srv, logsOf("first", 1))
	waitFor(t, func() bool { return signIn.missed() > 0 })
	signIn.rewrite(accountB, 0)
	postProto(t, srv, "/v1/logs", logsOf("second", 1))
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	inA, _ := laneParts(t, r, accountA)
	inB, unreadable := laneParts(t, r, accountB)
	if inA != 0 || inB != 1 || unreadable != 1 {
		t.Fatalf("A's lane holds %d, B's %d, %d lost unreadable; want the first lost and the second B's", inA, inB, unreadable)
	}
}

func TestASwitchAndBackWithinARetryLosesTheExport(t *testing.T) {
	t.Parallel()
	signIn := &rewrittenSignIn{testSignIn: testSignIn{account: accountA}}
	r, srv := rewriteRelay(t, signIn)
	signIn.rewrite(accountB, time.Hour)
	done := exportAsync(srv, logsOf("first", 1))
	waitFor(t, func() bool { return signIn.missed() > 0 })
	signIn.rewrite(accountB, 0)
	postProto(t, srv, "/v1/logs", logsOf("second", 1))
	signIn.rewrite(accountA, 0)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	inA, _ := laneParts(t, r, accountA)
	inB, unreadable := laneParts(t, r, accountB)
	if inA != 0 || inB != 1 || unreadable != 1 {
		t.Fatalf("A's lane holds %d, B's %d, %d lost unreadable; want the first lost and the second B's", inA, inB, unreadable)
	}
}

func TestASwitchAndBackSeenByTwoExportsLosesTheWaitingOne(t *testing.T) {
	t.Parallel()
	signIn := &rewrittenSignIn{testSignIn: testSignIn{account: accountA}}
	r, srv := rewriteRelay(t, signIn)
	signIn.rewrite(accountB, time.Hour)
	done := exportAsync(srv, logsOf("first", 1))
	waitFor(t, func() bool { return signIn.missed() > 0 })
	signIn.rewrite(accountB, 0)
	postProto(t, srv, "/v1/logs", logsOf("second", 1))
	signIn.rewrite(accountA, 0)
	postProto(t, srv, "/v1/logs", logsOf("third", 1))
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	inA, _ := laneParts(t, r, accountA)
	inB, unreadable := laneParts(t, r, accountB)
	if inA != 1 || inB != 1 || unreadable != 1 {
		t.Fatalf("A's lane holds %d, B's %d, %d lost unreadable; want the second B's, the third A's, the first lost", inA, inB, unreadable)
	}
}

func TestAStaleReadNeverMovesTheLaneBack(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name               string
		olderGen, newerGen uint64
		newer              string
	}{
		{"another person", 1, 2, accountB},
		{"a server key", 1, 1, sendas.NoPersonLane},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var l laneState
			older, newer := l.take(), l.take()
			l.apply(newer, c.newer, c.newerGen)
			if before := l.apply(older, accountA, c.olderGen); before != 1 {
				t.Fatalf("the stale read saw %d changes before it, want 1", before)
			}
			if last, gen, changes := l.snapshot(); last != c.newer || gen != c.newerGen || changes != 1 {
				t.Fatalf("lane %q at generation %d after %d changes; want %q at %d, changed once", last, gen, changes, c.newer, c.newerGen)
			}
		})
	}
}

func TestAGenerationStartedAgainIsFollowed(t *testing.T) {
	t.Parallel()
	var l laneState
	l.apply(l.take(), accountA, 5)
	l.apply(l.take(), accountA, 0)
	l.apply(l.take(), accountA, 0)
	if last, gen, changes := l.snapshot(); last != accountA || gen != 0 || changes != 2 {
		t.Fatalf("lane %q at generation %d after %d changes; want A's at 0, changed twice", last, gen, changes)
	}
}

func TestASwitchAndBackNoExportReadLosesTheExport(t *testing.T) {
	t.Parallel()
	signIn := &rewrittenSignIn{testSignIn: testSignIn{}}
	signIn.set(accountA)
	r, srv := rewriteRelay(t, signIn)
	postProto(t, srv, "/v1/logs", logsOf("first", 1))
	signIn.rewrite(accountB, 0)
	signIn.rewrite(accountA, 2*unreadablePoll)
	postProto(t, srv, "/v1/logs", logsOf("second", 1))
	inA, unreadable := laneParts(t, r, accountA)
	if inA != 1 || unreadable != 1 {
		t.Fatalf("A's lane holds %d parts, %d lost unreadable; want the first A's and the second lost", inA, unreadable)
	}
}

func TestAServerKeyRoundTripNoExportReadLosesTheExport(t *testing.T) {
	t.Parallel()
	signIn := &rewrittenSignIn{testSignIn: testSignIn{}}
	signIn.set(accountA)
	r, srv := rewriteRelay(t, signIn)
	postProto(t, srv, "/v1/logs", logsOf("first", 1))
	signIn.rewrite(sendas.NoPersonLane, 0)
	signIn.rewrite(accountA, 2*unreadablePoll)
	postProto(t, srv, "/v1/logs", logsOf("second", 1))
	inA, unreadable := laneParts(t, r, accountA)
	inKey, _ := laneParts(t, r, sendas.NoPersonLane)
	if inA != 1 || inKey != 0 || unreadable != 1 {
		t.Fatalf("A's lane holds %d parts, the key's %d, %d lost unreadable; want the first A's and the second lost", inA, inKey, unreadable)
	}
}

func exportAsync(srv *httptest.Server, m proto.Message) <-chan error {
	done := make(chan error, 1)
	go func() {
		body, err := proto.Marshal(m)
		if err != nil {
			done <- err
			return
		}
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/logs", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/x-protobuf")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := srv.Client().Do(req)
		if err != nil {
			done <- err
			return
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			done <- fmt.Errorf("export answered %d", resp.StatusCode)
			return
		}
		done <- nil
	}()
	return done
}

func TestARelayStartsKnowingItsLane(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, at string
		lost     bool
	}{
		{"signed in as A", accountA, true},
		{"unreadable", sendas.AccountUnreadable, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			signIn := &rewrittenSignIn{testSignIn: testSignIn{account: c.at}}
			r, srv := rewriteRelay(t, signIn)
			signIn.rewrite(accountB, 2*unreadablePoll)
			postProto(t, srv, "/v1/logs", logsOf("first", 1))
			inB, unreadable := laneParts(t, r, accountB)
			if c.lost != (inB == 0 && unreadable == 1) || !c.lost && inB != 1 {
				t.Fatalf("B's lane holds %d, %d lost unreadable; want lost %v", inB, unreadable, c.lost)
			}
		})
	}
}

type pausingSignIn struct {
	laneSignIn
	armed   atomic.Bool
	entered chan struct{}
	resume  chan struct{}
}

func (s *pausingSignIn) Lane() (string, uint64) {
	if s.armed.CompareAndSwap(true, false) {
		close(s.entered)
		<-s.resume
	}
	return s.laneSignIn.Lane()
}

func (s *pausingSignIn) Account() string { a, _ := s.Lane(); return a }

func TestAnObservationPausedBeforeReadingTheSignInHoldsOffEveryOther(t *testing.T) {
	t.Parallel()
	signIn := &pausingSignIn{entered: make(chan struct{}), resume: make(chan struct{})}
	signIn.to(accountA, 1)
	f := fencedRelay(t, signIn, t.TempDir())
	signIn.armed.Store(true)
	first := make(chan observed, 1)
	go func() { first <- f.r.observeOnce() }()
	<-signIn.entered
	signIn.to(accountB, 2)
	second := make(chan observed, 1)
	go func() { second <- f.r.observeOnce() }()
	select {
	case o := <-second:
		t.Fatalf("an observation ran while another was paused mid-read: %+v", o)
	case <-time.After(150 * time.Millisecond):
	}
	close(signIn.resume)
	for _, ch := range []chan observed{first, second} {
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatal("an observation never finished")
		}
	}
	if lane, gen, _ := f.r.lanes.snapshot(); lane != accountB || gen != 2 {
		t.Fatalf("lane %q %d after the switch, want B's", lane, gen)
	}
	if !f.r.staleLane(accountA, 1) {
		t.Fatal("A's lane still reads as current")
	}
}
