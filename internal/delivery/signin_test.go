package delivery

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type fakeSignIn struct {
	mu       sync.Mutex
	account  string
	token    string
	refused  []string
	retired  bool
	accounts []string
}

func (f *fakeSignIn) Account() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.account
}

func (f *fakeSignIn) switchTo(account string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.account = account
}

func (f *fakeSignIn) Token(_ context.Context, account string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.accounts = append(f.accounts, account)
	if account != f.account {
		return "", nil
	}
	return f.token, nil
}

func (f *fakeSignIn) Refused(_ context.Context, token string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refused = append(f.refused, token)
}

func (f *fakeSignIn) Retired(string) { f.retired = true }

type sentRequest struct{ auth, project, body string }

func recordingIngest(t *testing.T, status int) (*httptest.Server, func() []sentRequest) {
	t.Helper()
	var mu sync.Mutex
	var got []sentRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, sentRequest{r.Header.Get("Authorization"), r.Header.Get(sendas.ProjectHeader), string(b)})
		mu.Unlock()
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []sentRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]sentRequest(nil), got...)
	}
}

func signInMachine(t *testing.T, account string, signIn *fakeSignIn, projectIDs ...string) (*routedMachine, Router, map[string]string) {
	t.Helper()
	m := newRoutedMachine(t)
	projects := make([]routing.Project, 0, len(projectIDs))
	for _, id := range projectIDs {
		tm := orgProject("org-a", id, listed...)
		tm.Policy.IncludePrompts, tm.Policy.IncludeToolContent = false, false
		projects = append(projects, tm)
	}
	enr := m.createState(config.DefaultProfile, account, projects, nil)
	r := m.router(signIn)
	r.OTLPPinned = true
	return m, r, enr
}

func eventFor(enrollment, session, account string) spool.Event {
	return spool.Event{Repository: app, Name: semconv.TermaSessionQuotaEvent, SessionID: session, Account: account,
		Profile: config.DefaultProfile, Enrollment: enrollment, Attrs: map[string]any{}}
}

func TestEventsLeaveOnlyUnderTheAccountThatCollectedThem(t *testing.T) {
	t.Parallel()
	srv, sent := recordingIngest(t, http.StatusOK)
	signIn := &fakeSignIn{account: aliceLane, token: "token-a"}
	m, r, enr := signInMachine(t, aliceLane, signIn, "p1", "p2")
	m.queueRaw(
		eventFor(enr["p1"], "mine", aliceLane),
		eventFor(enr["p1"], "someone-elses", bobLane),
		eventFor(enr["p2"], "before-user-tokens", ""))
	res := r.Flush(t.Context(), m.spool, &config.Config{ProfileName: config.DefaultProfile, AuthURL: routedAuth, OTLPURL: srv.URL}, true, 0)
	if res.Sent != 1 || res.Held != 1 || res.Dropped != 1 || res.Err != nil {
		t.Fatalf("Flush = %+v", res)
	}
	for _, req := range sent() {
		if req.auth != "Bearer token-a" || req.project == "" || !strings.Contains(req.body, `"stringValue":"`+req.project+`"`) {
			t.Errorf("sent with %q naming %q", req.auth, req.project)
		}
		if strings.Contains(req.body, "someone-elses") || strings.Contains(req.body, "before-user-tokens") {
			t.Error("another person's event, or no one's, left under this sign-in")
		}
	}
	if n, _, _ := m.spool.Pending(); n != 1 {
		t.Fatalf("%d events queued, want only the other person's kept", n)
	}
}

func TestEventsWaitForASignIn(t *testing.T) {
	t.Parallel()
	srv, sent := recordingIngest(t, http.StatusOK)
	m, r, enr := signInMachine(t, aliceLane, &fakeSignIn{}, "p1")
	m.queueRaw(eventFor(enr["p1"], "mine", aliceLane))
	res := r.Flush(t.Context(), m.spool, &config.Config{ProfileName: config.DefaultProfile, AuthURL: routedAuth, OTLPURL: srv.URL}, true, 0)
	if res.Sent != 0 || res.Held != 1 || len(res.Failures) != 0 || len(sent()) != 0 {
		t.Fatalf("Flush = %+v, %d sent", res, len(sent()))
	}
}

func TestARefusedTokenIsRotatedAndKeepsTheEvents(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status  int
		body    string
		retired bool
	}{
		{http.StatusUnauthorized, "", false},
		{http.StatusForbidden, `{"code":7,"message":"retired","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"SIGN_IN_RETIRED"}]}`, true},
		{http.StatusUnauthorized, `{"code":16,"message":"retired","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"SIGN_IN_RETIRED"}]}`, true},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, tc.body)
		}))
		signIn := &fakeSignIn{account: aliceLane, token: "token-a"}
		m, r, enr := signInMachine(t, aliceLane, signIn, "p1")
		m.queueRaw(eventFor(enr["p1"], "mine", aliceLane))
		res := r.Flush(t.Context(), m.spool, &config.Config{ProfileName: config.DefaultProfile, AuthURL: routedAuth, OTLPURL: srv.URL}, true, 0)
		srv.Close()
		if res.Sent != 0 || len(res.Failures) != 1 {
			t.Fatalf("%d: Flush = %+v", tc.status, res)
		}
		if n, _, _ := m.spool.Pending(); n != 1 {
			t.Fatalf("%d: the event was not kept", tc.status)
		}
		if wantRefused := tc.status == http.StatusUnauthorized && !tc.retired; wantRefused != (len(signIn.refused) == 1 && signIn.refused[0] == "token-a") || !wantRefused && len(signIn.refused) != 0 {
			t.Fatalf("%d: refused tokens = %v", tc.status, signIn.refused)
		}
		if signIn.retired != tc.retired {
			t.Fatalf("%d: retired = %v", tc.status, signIn.retired)
		}
	}
}

func TestAWebPageNeverSpendsTheSignInAndKeepsTheEvents(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, "<!DOCTYPE html><html><body>Sign in to use this network</body></html>")
	}))
	defer srv.Close()
	signIn := &fakeSignIn{account: aliceLane, token: "token-a"}
	m, r, enr := signInMachine(t, aliceLane, signIn, "p1")
	m.queueRaw(eventFor(enr["p1"], "mine", aliceLane))
	res := r.Flush(t.Context(), m.spool, &config.Config{ProfileName: config.DefaultProfile, AuthURL: routedAuth, OTLPURL: srv.URL}, true, 0)
	if len(res.Failures) != 1 || !errors.Is(res.Failures[0].Err, sendas.ErrWebPage) {
		t.Fatalf("Flush = %+v, want one failure naming the web page", res)
	}
	if len(signIn.refused) != 0 {
		t.Fatalf("a proxy's page had the sign-in's token rotated: %v", signIn.refused)
	}
	if n, _, _ := m.spool.Pending(); n != 1 {
		t.Fatalf("%d events queued, want the event kept", n)
	}
}

func TestAServerKeyNeverSendsAPersonsEvents(t *testing.T) {
	t.Parallel()
	srv, sent := recordingIngest(t, http.StatusOK)
	m, r, enr := signInMachine(t, sendas.NoPersonLane, &fakeSignIn{}, "p1")
	if err := keystore.Set(m.config, "p1", testKey, keystore.Hosts{}); err != nil {
		t.Fatal(err)
	}
	keys := eventFor(enr["p1"], "the-keys", "")
	keys.NoPerson = true
	m.queueRaw(eventFor(enr["p1"], "a-persons", aliceLane), keys, eventFor(enr["p1"], "older-termas", ""))
	res := r.Flush(t.Context(), m.spool, &config.Config{ProfileName: config.DefaultProfile, AuthURL: routedAuth, ServerKeyAuthURL: routedAuth, OTLPURL: srv.URL, ServerKeySignIn: true, Project: "p1"}, true, 0)
	if res.Sent != 1 || res.Held != 1 || res.Dropped != 1 {
		t.Fatalf("Flush = %+v", res)
	}
	for _, req := range sent() {
		if strings.Contains(req.body, "a-persons") || strings.Contains(req.body, "older-termas") {
			t.Fatal("a person's event left with the server key")
		}
		if req.project != "" {
			t.Fatalf("server key sent X-Mirador-Project = %q, want empty", req.project)
		}
	}
}

func TestEventsAskForTheUserOfTheAccountWhoseTokenSendsThem(t *testing.T) {
	t.Parallel()
	srv, _ := recordingIngest(t, http.StatusOK)
	m, r, enr := signInMachine(t, aliceLane, &fakeSignIn{account: aliceLane, token: "token-a"}, "p1")
	var asked []string
	r.EnrolledUser = func(_ string, _ routing.Project, _, account string) string { asked = append(asked, account); return "" }
	m.queueRaw(eventFor(enr["p1"], "mine", aliceLane))
	if res := r.Flush(t.Context(), m.spool, &config.Config{ProfileName: config.DefaultProfile, AuthURL: routedAuth, OTLPURL: srv.URL}, true, 0); res.Sent != 1 || res.Err != nil {
		t.Fatalf("Flush = %+v", res)
	}
	if !slices.Equal(asked, []string{aliceLane}) {
		t.Fatalf("asked for the user of %q, want A's account", asked)
	}
}

func TestEventsThatCantLeaveAskForNoRoutingState(t *testing.T) {
	t.Parallel()
	srv, sent := recordingIngest(t, http.StatusOK)
	m, r, enr := signInMachine(t, aliceLane, &fakeSignIn{account: aliceLane, token: "token-a"}, "project-b")
	asked := 0
	r.loadState = func(dir, profile string) (routing.State, bool, error) {
		asked++
		return routing.Load(dir, profile)
	}
	m.queueRaw(eventFor(enr["project-b"], "someone-elses", bobLane))
	res := r.Flush(t.Context(), m.spool, &config.Config{ProfileName: config.DefaultProfile, AuthURL: routedAuth, OTLPURL: srv.URL}, true, 0)
	if res.Sent != 0 || res.Held != 1 || len(sent()) != 0 {
		t.Fatalf("Flush = %+v", res)
	}
	if asked != 0 {
		t.Fatalf("loaded routing state %d times for events that can't leave", asked)
	}
}

func TestASignInSwitchMidFlushHoldsTheParcelsNotYetSent(t *testing.T) {
	t.Parallel()
	signIn := &fakeSignIn{account: aliceLane, token: "token-a"}
	var mu sync.Mutex
	var sent []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sent = append(sent, r.Header.Get(sendas.ProjectHeader)+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		signIn.switchTo(bobLane)
	}))
	t.Cleanup(srv.Close)
	m := newRoutedMachine(t)
	other := config.Repository{Origin: "github.com/acme/other"}
	p1, p2 := orgProject("org-a", "p1", listed...), orgProject("org-b", "p2", other.Origin)
	p1.Policy.IncludePrompts, p1.Policy.IncludeToolContent = false, false
	p2.Policy.IncludePrompts, p2.Policy.IncludeToolContent = false, false
	enr := m.createState(config.DefaultProfile, aliceLane, []routing.Project{p1, p2}, nil)
	r := m.router(signIn)
	r.OTLPPinned = true
	r.maxConcurrency = 1
	second := eventFor(enr["p2"], "second", aliceLane)
	second.Repository = other
	m.queueRaw(eventFor(enr["p1"], "first", aliceLane), second)
	res := r.Flush(t.Context(), m.spool, &config.Config{ProfileName: config.DefaultProfile, AuthURL: routedAuth, OTLPURL: srv.URL}, true, 0)
	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 1 {
		t.Fatalf("%d parcels left after the sign-in switched away from A, want 1: %q (Flush = %+v)", len(sent), sent, res)
	}
	if res.Sent != 1 || res.Held != 1 || res.Err != nil {
		t.Fatalf("Flush = %+v", res)
	}
	if n := m.pending(); n != 1 {
		t.Fatalf("%d events queued, want the unsent parcel kept", n)
	}
}

func TestASignInSwitchWhileNamingTheUserHoldsTheParcel(t *testing.T) {
	t.Parallel()
	srv, sent := recordingIngest(t, http.StatusOK)
	signIn := &fakeSignIn{account: aliceLane, token: "token-a"}
	m, r, enr := signInMachine(t, aliceLane, signIn, "p1")
	r.EnrolledUser = func(_ string, _ routing.Project, _, _ string) string {
		signIn.switchTo(bobLane)
		return ""
	}
	m.queueRaw(eventFor(enr["p1"], "mine", aliceLane))
	res := r.Flush(t.Context(), m.spool, &config.Config{ProfileName: config.DefaultProfile, AuthURL: routedAuth, OTLPURL: srv.URL}, true, 0)
	if n := len(sent()); n != 0 {
		t.Fatalf("%d parcels left after the sign-in switched away from A while naming its user (Flush = %+v)", n, res)
	}
	if res.Sent != 0 || res.Held != 1 || res.Err != nil {
		t.Fatalf("Flush = %+v", res)
	}
	if n := m.pending(); n != 1 {
		t.Fatalf("%d events queued, want the parcel kept", n)
	}
}
