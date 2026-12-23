package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
)

const (
	fakeSessionLife = 10 * 24 * time.Hour
	fakeOlderWindow = RefreshBudget + time.Second
	fakeURL         = "http://auth.test"
)

const (
	missingCredential = `{"error":{"code":"UNAUTHENTICATED","message":"missing credential"}}`
	sessionEnded      = `{"error":{"code":"UNAUTHENTICATED","reason":"SESSION_ENDED","message":"the session is over"}}`
	supersededAnswer  = `{"error":{"code":"ABORTED","reason":"REFRESH_SUPERSEDED","message":"superseded"}}`
)

type presented struct {
	path, token, bearer, grant string
	at                         time.Time
}

type rotationServer struct {
	mu         sync.Mutex
	older      bool
	revoked    bool
	current    string
	previous   string
	previousAt time.Time
	expiresAt  time.Time
	issued     map[string]bool
	answers    int
	expiresIn  int
	reuses     int
	requests   []presented
	firstSent  map[string]time.Time
	lateToOld  int
}

func newRotationServer() *rotationServer {
	return &rotationServer{current: "refresh-0", issued: map[string]bool{"refresh-0": true}, expiresIn: 3600, firstSent: map[string]time.Time{}}
}

func (s *rotationServer) refuse(w http.ResponseWriter, path string) {
	w.WriteHeader(http.StatusUnauthorized)
	if path == recoverPath {
		_, _ = io.WriteString(w, sessionEnded)
		return
	}
	_, _ = io.WriteString(w, `{"error":{"code":"UNAUTHENTICATED","message":"invalid refresh token"}}`)
}

func (s *rotationServer) rotate(now time.Time) {
	s.current = fmt.Sprintf("refresh-%d", len(s.issued))
	s.issued[s.current] = true
	s.expiresAt = now.Add(fakeSessionLife)
}

func (s *rotationServer) serve(w http.ResponseWriter, path string, body tokenRequest, bearer string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	s.requests = append(s.requests, presented{path, body.RefreshToken, bearer, body.GrantType, now})
	if first, seen := s.firstSent[body.RefreshToken]; !seen {
		s.firstSent[body.RefreshToken] = now
	} else if path == tokenPath && now.Sub(first) > RefreshBudget {
		s.lateToOld++
	}
	if s.older {
		if path == recoverPath {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, missingCredential)
			return
		}
	}
	switch token := body.RefreshToken; {
	case !s.issued[token]:
		s.refuse(w, path)
		return
	case s.revoked, !s.expiresAt.IsZero() && !now.Before(s.expiresAt):
		s.refuse(w, path)
		return
	case token == s.current:
		s.previous, s.previousAt = token, now
		s.rotate(now)
	case token == s.previous && s.older && now.Sub(s.previousAt) <= fakeOlderWindow:
		s.rotate(now)
	case token == s.previous && !s.older:
	default:
		s.reuses++
		s.revoked = true
		s.refuse(w, path)
		return
	}
	s.answers++
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": fmt.Sprintf("access-%d", s.answers), "refresh_token": s.current, "token_type": "Bearer",
		"expires_in": s.expiresIn, "session_id": "session-test", "family_id": "session-test", "user": map[string]string{"id": "user-1"},
	})
}

func (s *rotationServer) count(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.requests {
		if r.path == path {
			n++
		}
	}
	return n
}

type fault struct {
	kind  string
	sleep time.Duration
}

type faultyTransport struct {
	srv    *rotationServer
	mu     sync.Mutex
	faults []fault
	always *fault
	dead   bool
}

func (f *faultyTransport) next() fault {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.dead:
		return fault{kind: "dead"}
	case f.always != nil:
		return *f.always
	case len(f.faults) == 0:
		return fault{}
	}
	next := f.faults[0]
	f.faults = f.faults[1:]
	f.dead = strings.HasPrefix(next.kind, "killed")
	return next
}

var errReset = &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}

func (f *faultyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	next := f.next()
	if next.kind == "offline" {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ENETUNREACH}
	}
	if trace := httptrace.ContextClientTrace(r.Context()); trace != nil && trace.GotConn != nil {
		trace.GotConn(httptrace.GotConnInfo{})
	}
	if next.kind == "asleep before sending" {
		time.Sleep(next.sleep)
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	var body tokenRequest
	if err := json.Unmarshal(data, &body); err != nil {
		return nil, err
	}
	answer := httptest.NewRecorder()
	switch next.kind {
	case "", "asleep before sending":
		f.srv.serve(answer, r.URL.Path, body, r.Header.Get("Authorization"))
	case "answer lost", "killed after the answer":
		f.srv.serve(answer, r.URL.Path, body, r.Header.Get("Authorization"))
		time.Sleep(next.sleep)
		return nil, errReset
	case "request lost", "killed before the answer":
		time.Sleep(next.sleep)
		return nil, errReset
	case "503", "429":
		answer.WriteHeader(map[string]int{"503": 503, "429": 429}[next.kind])
		_, _ = io.WriteString(answer, `{"error":{"code":"UNAVAILABLE","message":"try again"}}`)
	case "dead":
		answer.WriteHeader(http.StatusTeapot)
	default:
		return nil, fmt.Errorf("no fault %q", next.kind)
	}
	return answer.Result(), nil
}

func signedInDir(t *testing.T, cred *auth.Credential) string {
	t.Helper()
	dir := t.TempDir()
	if err := config.UpdateFile(dir, func(f *config.File) { f.InsecureStorage = true }); err != nil {
		t.Fatal(err)
	}
	cred.SessionID, cred.AuthURL, cred.UserID = "session-test", fakeURL, "user-1"
	if _, err := auth.SaveCredential(dir, config.DefaultProfile, cred); err != nil {
		t.Fatal(err)
	}
	return dir
}

func startProcess(t *testing.T, dir string, transport http.RoundTripper) *Client {
	t.Helper()
	renewalPauses.Lock()
	for key := range renewalPauses.of {
		if strings.HasPrefix(key, dir+"\x00") {
			delete(renewalPauses.of, key)
		}
	}
	renewalPauses.Unlock()
	c, err := New(&config.Config{Dir: dir, ProfileName: config.DefaultProfile, APIURL: fakeURL, AuthURL: fakeURL}, Options{Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	c.http.Transport = transport
	return c
}

func expiredPair() *auth.Credential {
	return &auth.Credential{AccessToken: "access-0", RefreshToken: "refresh-0", ExpiresAt: time.Now().Add(-time.Hour)}
}
