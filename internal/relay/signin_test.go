package relay

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

const (
	accountA = "aaaaaaaaaaaaaaaa"
	accountB = "bbbbbbbbbbbbbbbb"
)

type testSignIn struct {
	mu      sync.Mutex
	account string
	written string
	gen     uint64
	refused []string
	retired bool
}

func (s *testSignIn) set(account string) {
	s.mu.Lock()
	s.setLocked(account)
	s.mu.Unlock()
}

func (s *testSignIn) setLocked(account string) {
	if s.gen == 0 && s.account != sendas.AccountUnreadable {
		s.written = s.account
	}
	s.account = account
	if account != sendas.AccountUnreadable && account != s.written {
		s.written = account
		s.gen++
	}
}

func (s *testSignIn) Account() string {
	account, _ := s.Lane()
	return account
}

func (s *testSignIn) Lane() (string, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.account, s.gen
}

func (s *testSignIn) Token(_ context.Context, account string) (string, error) {
	if account == "" || account != s.Account() {
		return "", nil
	}
	return "token-" + account, nil
}

func (s *testSignIn) Refused(_ context.Context, token string) {
	s.mu.Lock()
	s.refused = append(s.refused, token)
	s.mu.Unlock()
}

func (s *testSignIn) Retired(string) {
	s.mu.Lock()
	s.retired = true
	s.mu.Unlock()
}

type signInUpstream struct {
	mu       sync.Mutex
	srv      *httptest.Server
	got      []string
	sent     [][]byte
	statuses []int
	body     []byte
}

func newSignInUpstream(t *testing.T, statuses ...int) *signInUpstream {
	u := &signInUpstream{statuses: statuses}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.got = append(u.got, r.Header.Get("Authorization")+" "+r.Header.Get(ProjectHeader))
		u.sent = append(u.sent, sent)
		status := http.StatusOK
		if len(u.statuses) > 0 {
			status, u.statuses = u.statuses[0], u.statuses[1:]
		}
		body := u.body
		u.mu.Unlock()
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}))
	t.Cleanup(u.srv.Close)
	return u
}

func (u *signInUpstream) requests() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.got...)
}

func signedInRelay(t *testing.T, u *signInUpstream, signIn SignIn, dir string) *Relay {
	t.Helper()
	r := newRelay(Options{Dir: dir, Token: token, Hold: time.Minute, SignIn: signIn,
		Lookup: func(string, time.Time) (claim.Claim, bool) { return claim.Claim{ProjectID: "p1"}, true },
		Resolve: func(claim.Claim) (Policy, error) {
			return Policy{Endpoint: u.srv.URL, IncludePrompts: true, IncludeToolContent: true}, nil
		}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return r
}

func oneLog(session string) []byte {
	b, _ := proto.Marshal(&logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{ScopeLogs: []*logspb.ScopeLogs{{
		LogRecords: []*logspb.LogRecord{{Attributes: []*commonpb.KeyValue{kv("session.id", session)}}}}}}}})
	return b
}

func queue(t *testing.T, dir, account string) { t.Helper(); queueAt(t, dir, account, time.Now()) }

func queueAt(t *testing.T, dir, account string, at time.Time) {
	t.Helper()
	rt := routeOf(account, claim.Claim{ProjectID: "p1"})
	if err := (outbox{dir: dir}).put(rt, claim.Claim{}.Repository, newEntry(at, Logs, 1), oneLog("old")); err != nil {
		t.Fatal(err)
	}
}

func TestPartsLeaveOnlyUnderTheirOwnSignIn(t *testing.T) {
	t.Parallel()
	u := newSignInUpstream(t)
	dir := t.TempDir()
	queue(t, dir, accountB)
	signIn := &testSignIn{account: accountA}
	r := signedInRelay(t, u, signIn, dir)
	srv := httptest.NewServer(r.Handler())
	defer srv.Close()
	post(t, srv, "/v1/logs", oneLog("new"), "application/x-protobuf", token, false)
	waitFor(t, func() bool { return len(u.requests()) == 1 })
	if got := u.requests()[0]; got != "Bearer token-"+accountA+" p1" {
		t.Fatalf("sent %q, want account A's token naming p1", got)
	}
	time.Sleep(50 * time.Millisecond)
	if n := len(u.requests()); n != 1 {
		t.Fatalf("%d requests: account B's backlog left under A", n)
	}
	signIn.set(accountB)
	r.sender(routeOf(accountB, claim.Claim{ProjectID: "p1"})).poke()
	waitFor(t, func() bool { return len(u.requests()) == 2 })
	if got := u.requests()[1]; got != "Bearer token-"+accountB+" p1" {
		t.Fatalf("sent %q, want account B's token", got)
	}
}

type anyAccountSignIn struct{ testSignIn }

func (s *anyAccountSignIn) Token(context.Context, string) (string, error) {
	return "token-" + s.Account(), nil
}

func TestARouteWithNoLaneNeverLeavesWithAUserToken(t *testing.T) {
	t.Parallel()
	u := newSignInUpstream(t)
	dir := t.TempDir()
	queue(t, dir, "")
	r := signedInRelay(t, u, &anyAccountSignIn{testSignIn{account: accountA}}, dir)
	r.sender(routeOf("", claim.Claim{ProjectID: "p1"})).poke()
	time.Sleep(200 * time.Millisecond)
	if got := u.requests(); len(got) != 0 {
		t.Fatalf("sent %q: a part in no lane left with a user token", got)
	}
	if entries, _ := (outbox{dir: dir}).list(routeOf("", claim.Claim{ProjectID: "p1"})); len(entries) != 1 {
		t.Fatalf("the route holds %d parts, want its one kept to age out", len(entries))
	}
}

func TestARefusedTokenIsRotatedAndThePartKept(t *testing.T) {
	t.Parallel()
	u := newSignInUpstream(t, http.StatusUnauthorized)
	signIn := &testSignIn{account: accountA}
	r := signedInRelay(t, u, signIn, t.TempDir())
	srv := httptest.NewServer(r.Handler())
	defer srv.Close()
	post(t, srv, "/v1/logs", oneLog("new"), "application/x-protobuf", token, false)
	waitFor(t, func() bool { return r.Stats().Snapshot().Counters["forwarded.logs"] == 1 })
	if n := len(u.requests()); n != 2 {
		t.Fatalf("%d requests, want the refused one and its retry", n)
	}
	signIn.mu.Lock()
	refused := append([]string(nil), signIn.refused...)
	signIn.mu.Unlock()
	if len(refused) != 1 || refused[0] != "token-"+accountA {
		t.Fatalf("refused = %v", refused)
	}
}

func TestAWebPageNeverSpendsTheSignIn(t *testing.T) {
	t.Parallel()
	u := newSignInUpstream(t, http.StatusUnauthorized)
	u.body = []byte("<!DOCTYPE html><html><body>Sign in to use this network</body></html>")
	signIn := &testSignIn{account: accountA}
	dir := t.TempDir()
	queue(t, dir, accountA)
	signedInRelay(t, u, signIn, dir)
	waitFor(t, func() bool { return len(u.requests()) == 2 })
	signIn.mu.Lock()
	defer signIn.mu.Unlock()
	if len(signIn.refused) != 0 {
		t.Fatalf("a proxy's page had the sign-in's token rotated: %v", signIn.refused)
	}
}

func TestOutboxLossesAreRecorded(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	queue(t, dir, accountA)
	old := time.Now().Add(-maxOutboxAge - time.Hour)
	_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			_ = os.Chtimes(p, old, old)
		}
		return nil
	})
	r := newRelay(Options{Dir: dir, Token: token})
	r.sweepOutbox(time.Now())
	l, err := ReadOutboxLosses(dir)
	if err != nil || l.Counts["outbox_expired"] != 1 || l.Counts["outbox_full"] != 0 || l.Last.IsZero() {
		t.Fatalf("losses = %+v, %v", l, err)
	}
	if routes, _ := r.outbox.routes(); len(routes) != 0 {
		t.Fatalf("routes left: %v", routes)
	}
}

type switchingSignIn struct {
	testSignIn
	to string
}

func (s *switchingSignIn) Token(ctx context.Context, account string) (string, error) {
	s.set(s.to)
	return s.testSignIn.Token(ctx, account)
}

func TestASwitchMidSendNeverLendsTheNewSignIn(t *testing.T) {
	t.Parallel()
	u := newSignInUpstream(t)
	dir := t.TempDir()
	queue(t, dir, accountA)
	signedInRelay(t, u, &switchingSignIn{testSignIn: testSignIn{account: accountA}, to: accountB}, dir)
	time.Sleep(200 * time.Millisecond)
	if got := u.requests(); len(got) != 0 {
		t.Fatalf("sent %q: A's parts left after B signed in", got)
	}
}

func TestAHeldPartKeepsTheAccountItArrivedUnder(t *testing.T) {
	t.Parallel()
	u := newSignInUpstream(t)
	signIn := &testSignIn{account: accountA}
	var mu sync.Mutex
	policyReady := false
	r := newRelay(Options{Dir: t.TempDir(), Token: token, Hold: time.Minute, SignIn: signIn,
		Lookup: func(string, time.Time) (claim.Claim, bool) { return claim.Claim{ProjectID: "p1"}, true },
		Resolve: func(claim.Claim) (Policy, error) {
			mu.Lock()
			defer mu.Unlock()
			if !policyReady {
				return Policy{}, ErrNoKey
			}
			return Policy{Endpoint: u.srv.URL, IncludePrompts: true, IncludeToolContent: true, User: "user-b", UserAccount: accountB}, nil
		}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	srv := httptest.NewServer(r.Handler())
	defer srv.Close()
	post(t, srv, "/v1/logs", oneLog("held"), "application/x-protobuf", token, false)
	signIn.set(accountB)
	mu.Lock()
	policyReady = true
	mu.Unlock()
	r.cache.expire(time.Now().Add(time.Hour))
	r.sweep()
	time.Sleep(200 * time.Millisecond)
	if got := u.requests(); len(got) != 0 {
		t.Fatalf("sent %q: A's held part left under B", got)
	}
	signIn.set(accountA)
	r.sender(routeOf(accountA, claim.Claim{ProjectID: "p1"})).poke()
	waitFor(t, func() bool { return len(u.requests()) == 1 })
	if got := u.requests()[0]; got != "Bearer token-"+accountA+" p1" {
		t.Fatalf("sent %q, want A's token", got)
	}
	var sent logspb.LogsData
	u.mu.Lock()
	err := proto.Unmarshal(u.sent[0], &sent)
	u.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if got := attr(sent.ResourceLogs[0].GetResource().GetAttributes(), semconv.TermaUserIDKey); got != "" {
		t.Fatalf("A's part left naming %q", got)
	}
}

func TestAServerKeyNeverSendsAPersonsBacklog(t *testing.T) {
	t.Parallel()
	u := newSignInUpstream(t)
	dir := t.TempDir()
	queue(t, dir, accountA)
	queue(t, dir, sendas.NoPersonLane)
	queue(t, dir, "")
	r := newRelay(Options{Dir: dir, Token: token, SignIn: &testSignIn{account: sendas.NoPersonLane},
		Resolve: func(claim.Claim) (Policy, error) {
			return Policy{Endpoint: u.srv.URL, Key: "server-key", IncludePrompts: true, IncludeToolContent: true}, nil
		}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	waitFor(t, func() bool { return len(u.requests()) == 1 })
	time.Sleep(100 * time.Millisecond)
	if got := u.requests(); len(got) != 1 || got[0] != "Bearer server-key " {
		t.Fatalf("sent %q, want only the part no person collected, with the key", got)
	}
}

func TestOutboxLossesStartOverAfterAQuietWindow(t *testing.T) {
	t.Parallel()
	r := newRelay(Options{Dir: t.TempDir(), Token: token})
	start := time.Now()
	r.recordLosses(map[string]int{"outbox_full": 3}, start)
	r.recordLosses(map[string]int{"outbox_expired": 1}, start.Add(time.Hour))
	if l, _ := ReadOutboxLosses(r.outbox.dir); l.Counts["outbox_full"] != 3 || l.Counts["outbox_expired"] != 1 {
		t.Fatalf("losses = %+v, want both counted", l)
	}
	r.recordLosses(map[string]int{"outbox_expired": 2}, start.Add(lossWindow+2*time.Hour))
	if l, _ := ReadOutboxLosses(r.outbox.dir); l.Counts["outbox_full"] != 0 || l.Counts["outbox_expired"] != 2 {
		t.Fatalf("losses = %+v, want only the new loss", l)
	}
}

type switchOnRead struct {
	r      io.Reader
	onRead func()
	once   sync.Once
}

func (b *switchOnRead) Read(p []byte) (int, error) {
	b.once.Do(b.onRead)
	return b.r.Read(p)
}

func TestAnExportKeepsTheSignInItArrivedUnder(t *testing.T) {
	t.Parallel()
	u := newSignInUpstream(t)
	signIn := &testSignIn{account: accountA}
	r := signedInRelay(t, u, signIn, t.TempDir())
	body := &switchOnRead{r: bytes.NewReader(oneLog("new")), onRead: func() { signIn.set(accountB) }}
	req := httptest.NewRequest(http.MethodPost, "/v1/logs", body)
	req.Header.Set("Content-Type", "application/x-protobuf")
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	r.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("export answered %d: %s", w.Code, w.Body)
	}
	time.Sleep(50 * time.Millisecond)
	if n := len(u.requests()); n != 0 {
		t.Fatalf("%d requests left under B: %v", n, u.requests())
	}
	signIn.set(accountA)
	r.sender(routeOf(accountA, claim.Claim{ProjectID: "p1"})).poke()
	waitFor(t, func() bool { return len(u.requests()) == 1 })
	if got := u.requests()[0]; got != "Bearer token-"+accountA+" p1" {
		t.Fatalf("sent %q, want account A's token", got)
	}
}

func serverKeyRelay(t *testing.T, u *signInUpstream, dir string) *Relay {
	t.Helper()
	r := newRelay(Options{Dir: dir, Token: token, SignIn: &testSignIn{account: sendas.NoPersonLane},
		Resolve: func(claim.Claim) (Policy, error) {
			return Policy{Endpoint: u.srv.URL, Key: "server-key", IncludePrompts: true, IncludeToolContent: true}, nil
		}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return r
}

func TestARefusedBatchIsSentAPartAtATime(t *testing.T) {
	t.Parallel()
	u := newSignInUpstream(t, http.StatusBadRequest)
	dir := t.TempDir()
	queueAt(t, dir, sendas.NoPersonLane, time.Now().Add(time.Minute))
	queueAt(t, dir, sendas.NoPersonLane, time.Now().Add(2*time.Minute))
	r := serverKeyRelay(t, u, dir)
	waitForCounters(t, r, func(c map[string]int) bool { return c["forwarded.logs"] == 2 })
	if n := len(u.requests()); n != 3 {
		t.Fatalf("%d requests; want the refused batch, then each part alone", n)
	}
}

func TestARetiredRefusalIsNeverTakenForAnExpiredToken(t *testing.T) {
	t.Parallel()
	u := newSignInUpstream(t, http.StatusUnauthorized)
	u.body = []byte(`{"code":16,"message":"retired","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"SIGN_IN_RETIRED"}]}`)
	signIn := &testSignIn{account: accountA}
	dir := t.TempDir()
	queue(t, dir, accountA)
	signedInRelay(t, u, signIn, dir)
	waitFor(t, func() bool {
		signIn.mu.Lock()
		defer signIn.mu.Unlock()
		return signIn.retired
	})
	signIn.mu.Lock()
	defer signIn.mu.Unlock()
	if len(signIn.refused) != 0 {
		t.Fatalf("a retired sign-in's token was handed back as expired: %v", signIn.refused)
	}
}

type tokenlessSignIn struct{ testSignIn }

func (s *tokenlessSignIn) Token(context.Context, string) (string, error) { return "", nil }

func TestARouteWithNoTokenWaitsIdle(t *testing.T) {
	t.Parallel()
	u := newSignInUpstream(t)
	dir := t.TempDir()
	queue(t, dir, accountA)
	r := signedInRelay(t, u, &tokenlessSignIn{testSignIn{account: accountA}}, dir)
	waitForCounters(t, r, func(c map[string]int) bool { return c["recovered_from_outbox"] == 1 })
	time.Sleep(200 * time.Millisecond)
	if _, idle := r.Idle(); !idle {
		t.Fatal("the relay reads as busy while no sign-in may send its parts")
	}
	if c := r.Stats().Snapshot().Counters; c["upstream_retries"] != 0 || len(u.requests()) != 0 {
		t.Fatalf("counters %v, %d sent; want it waiting, not retried", c, len(u.requests()))
	}
}

func TestARetiredRefusalLeavesTheRelayIdle(t *testing.T) {
	t.Parallel()
	u := newSignInUpstream(t, http.StatusUnauthorized)
	u.body = []byte(`{"code":16,"message":"retired","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"SIGN_IN_RETIRED"}]}`)
	signIn := &testSignIn{account: accountA}
	dir := t.TempDir()
	queue(t, dir, accountA)
	r := signedInRelay(t, u, signIn, dir)
	waitFor(t, func() bool {
		signIn.mu.Lock()
		defer signIn.mu.Unlock()
		return signIn.retired
	})
	waitFor(t, func() bool { _, idle := r.Idle(); return idle })
	if c := r.Stats().Snapshot().Counters; c["upstream_retries"] != 0 {
		t.Fatalf("counters %v; want the route waiting for a sign-in, not retried", c)
	}
}

type boundedSignIn struct {
	testSignIn
	bounded []string
}

func (s *boundedSignIn) Token(ctx context.Context, account string) (string, error) {
	if _, ok := ctx.Deadline(); ok {
		s.bounded = append(s.bounded, "Token")
	}
	return s.testSignIn.Token(ctx, account)
}

func (s *boundedSignIn) Refused(ctx context.Context, token string) {
	if _, ok := ctx.Deadline(); ok {
		s.bounded = append(s.bounded, "Refused")
	}
	s.testSignIn.Refused(ctx, token)
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestSendTimeoutBoundsOnlyTheRequest(t *testing.T) {
	u := newSignInUpstream(t, http.StatusUnauthorized)
	sig := &boundedSignIn{testSignIn: testSignIn{account: accountA}}
	requestBounded := false
	client := &http.Client{Transport: roundTripper(func(req *http.Request) (*http.Response, error) {
		_, requestBounded = req.Context().Deadline()
		return http.DefaultTransport.RoundTrip(req)
	})}
	r := newRelay(Options{Dir: t.TempDir(), Token: token, SignIn: sig, HTTP: client})
	s := &sender{r: r, route: routeOf(accountA, claim.Claim{ProjectID: "p1"})}
	out, _, detail, _ := s.send(context.Background(), Policy{Endpoint: u.srv.URL}, entry{signal: Logs}, oneLog("s"), nil)
	if out != retry || len(sig.refused) != 1 {
		t.Fatalf("send = %v %q, refused %v; want a retry after one refusal", out, detail, sig.refused)
	}
	if !requestBounded {
		t.Fatal("the request was sent with no deadline")
	}
	if len(sig.bounded) != 0 {
		t.Fatalf("%v given sendTimeout's deadline; want only the request bounded", sig.bounded)
	}
}

type slowRefreshSignIn struct{ testSignIn }

func (s *slowRefreshSignIn) Refused(ctx context.Context, token string) {
	time.Sleep(sendTimeout + time.Second)
	s.testSignIn.Refused(ctx, token)
}

func TestASlowTokenRefreshDoesNotShrinkTheBatch(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		for i := range maxMergeFiles {
			queueAt(t, dir, accountA, time.Now().Add(time.Duration(i)))
		}
		var batches []int
		ingest := roundTripper(func(req *http.Request) (*http.Response, error) {
			body, _ := io.ReadAll(req.Body)
			var m logspb.LogsData
			if err := proto.Unmarshal(body, &m); err != nil {
				return nil, err
			}
			batches = append(batches, len(m.ResourceLogs))
			status := http.StatusOK
			if len(batches) == 1 {
				status = http.StatusUnauthorized
			}
			return &http.Response{StatusCode: status, Body: http.NoBody}, nil
		})
		pol := Policy{Endpoint: "https://collector.example", IncludePrompts: true, IncludeToolContent: true}
		runRelay(t, newRelay(Options{Dir: dir, Token: token, HTTP: &http.Client{Transport: ingest}, SignIn: &slowRefreshSignIn{testSignIn{account: accountA}},
			Resolve: func(claim.Claim) (Policy, error) { return pol, nil }}))
		time.Sleep(time.Minute)
		synctest.Wait()
		if want := []int{maxMergeFiles, maxMergeFiles}; !slices.Equal(batches, want) {
			t.Fatalf("batches of %v files around the refresh, want %v", batches, want)
		}
	})
}

type stalledBody struct{ ctx context.Context }

func (b stalledBody) Read([]byte) (int, error) {
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (stalledBody) Close() error { return nil }

func TestAnAnswerThatStallsAfterItsHeadersShrinksTheBatch(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		for i := range maxMergeFiles {
			queueAt(t, dir, accountA, time.Now().Add(time.Duration(i)))
		}
		var batches []int
		arrived := 0
		ingest := roundTripper(func(req *http.Request) (*http.Response, error) {
			body, _ := io.ReadAll(req.Body)
			var m logspb.LogsData
			if err := proto.Unmarshal(body, &m); err != nil {
				return nil, err
			}
			n := len(m.ResourceLogs)
			batches = append(batches, n)
			if n > maxMergeFiles/mergeStep {
				return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: stalledBody{req.Context()}}, nil
			}
			arrived += n
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		})
		pol := Policy{Endpoint: "https://collector.example", IncludePrompts: true, IncludeToolContent: true}
		runRelay(t, newRelay(Options{Dir: dir, Token: token, HTTP: &http.Client{Transport: ingest}, SignIn: &testSignIn{account: accountA},
			Resolve: func(claim.Claim) (Policy, error) { return pol, nil }}))
		time.Sleep(time.Hour)
		synctest.Wait()
		if arrived != maxMergeFiles {
			t.Fatalf("%d of %d files arrived in an hour, in batches of %v", arrived, maxMergeFiles, batches)
		}
	})
}
