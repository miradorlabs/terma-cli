package cli

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
)

type bearerLog struct {
	mu   sync.Mutex
	seen []string
}

func logBearers(fx *historyFixture) *bearerLog {
	l := &bearerLog{}
	next := fx.srv.Config.Handler
	fx.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		l.seen = append(l.seen, r.URL.Path+" "+r.Header.Get("Authorization"))
		l.mu.Unlock()
		next.ServeHTTP(w, r)
	})
	return l
}

func (l *bearerLog) carrying(token string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, s := range l.seen {
		if strings.Contains(s, token) {
			out = append(out, s)
		}
	}
	return out
}

func signInAs(t *testing.T, fx *historyFixture, user string) {
	t.Helper()
	if err := saveSignIn(fx.cfgDir, storedSessionOf(&fakeAuth{srv: fx.srv}, user)); err != nil {
		t.Fatal(err)
	}
}

func TestHistoryUploadHoldingsUseTheCheckedSignIn(t *testing.T) {
	fx := newHistoryFixture(t)
	bearers := logBearers(fx)
	var swapped atomic.Bool
	testApp.beforeHoldingsClient = func() {
		if swapped.CompareAndSwap(false, true) {
			signInAs(t, fx, "u-2")
		}
	}
	t.Cleanup(func() { testApp.beforeHoldingsClient = nil })

	out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream", "--expect-user", "u-1")
	if code, ok := exitCodeOf(err); !ok || code != ExitAccountMismatch {
		t.Fatalf("exit = %v, want %d\n%s", err, ExitAccountMismatch, out)
	}
	if !swapped.Load() {
		t.Fatal("the holdings client was never built")
	}
	if got := bearers.carrying(fakeUserToken("u-2")); len(got) != 0 {
		t.Errorf("requests carried the new sign-in's token: %v", got)
	}
	if got := streamTypes(streamLines(t, out)); !strings.HasSuffix(got, "summary error") || strings.Contains(got, "session_start") {
		t.Errorf("lines = %q, want the run to stop before any session with summary then error", got)
	}
	if code, _ := lastError(t, out); code != historyErrAccountMismatch {
		t.Errorf("code = %q, want %q", code, historyErrAccountMismatch)
	}
	fx.mu.Lock()
	defer fx.mu.Unlock()
	if len(fx.received) != 0 {
		t.Errorf("sessions were uploaded after the sign-in changed: %v", fx.received)
	}
}

func TestHistoryUploadSignInSwapAfterStart(t *testing.T) {
	run := func(t *testing.T, args ...string) (string, *bearerLog, error) {
		t.Helper()
		fx := newHistoryFixture(t)
		bearers := logBearers(fx)
		var swapped atomic.Bool
		w := &hookWriter{}
		w.fn = func(p []byte) (int, error) {
			if strings.Contains(string(p), `"type":"start"`) && swapped.CompareAndSwap(false, true) {
				signInAs(t, fx, "u-2")
			}
			w.mu.Lock()
			defer w.mu.Unlock()
			return w.buf.Write(p)
		}
		_, err := execWith(t, context.Background(), w, append([]string{"history", "upload", "--json-stream"}, args...)...)
		return w.String(), bearers, err
	}

	t.Run("with --expect-user the run ends with account_mismatch before holdings", func(t *testing.T) {
		out, bearers, err := run(t, "--expect-user", "u-1")
		if code, ok := exitCodeOf(err); !ok || code != ExitAccountMismatch {
			t.Fatalf("exit = %v, want %d\n%s", err, ExitAccountMismatch, out)
		}
		if got := streamTypes(streamLines(t, out)); got != "start discover summary error" {
			t.Errorf("lines = %q, want start discover summary error", got)
		}
		if got := bearers.carrying("Bearer "); len(got) != 0 {
			t.Errorf("requests were sent after the sign-in changed: %v", got)
		}
	})

	t.Run("a login caught between its credential and config writes is still account_mismatch", func(t *testing.T) {
		fx := newHistoryFixture(t)
		bearers := logBearers(fx)
		var swapped atomic.Bool
		w := &hookWriter{}
		w.fn = func(p []byte) (int, error) {
			if strings.Contains(string(p), `"type":"start"`) && swapped.CompareAndSwap(false, true) {
				if _, err := auth.SaveCredential(fx.cfgDir, config.DefaultProfile, storedSessionOf(&fakeAuth{srv: fx.srv}, "u-2")); err != nil {
					t.Error(err)
				}
			}
			w.mu.Lock()
			defer w.mu.Unlock()
			return w.buf.Write(p)
		}
		_, err := execWith(t, context.Background(), w, "history", "upload", "--json-stream", "--expect-user", "u-1")
		out := w.String()
		if code, ok := exitCodeOf(err); !ok || code != ExitAccountMismatch {
			t.Fatalf("exit = %v, want %d\n%s", err, ExitAccountMismatch, out)
		}
		if got := bearers.carrying("Bearer "); len(got) != 0 {
			t.Errorf("requests were sent after the sign-in changed: %v", got)
		}
	})

	t.Run("sign-in swap after session_start stays fatal during chunk preflight", func(t *testing.T) {
		fx := newHistoryFixture(t)
		bearers := logBearers(fx)
		var swapped atomic.Bool
		w := &hookWriter{}
		w.fn = func(p []byte) (int, error) {
			if strings.Contains(string(p), `"type":"session_start"`) && swapped.CompareAndSwap(false, true) {
				signInAs(t, fx, "u-2")
			}
			w.mu.Lock()
			defer w.mu.Unlock()
			return w.buf.Write(p)
		}
		_, err := execWith(t, context.Background(), w, "history", "upload", "--json-stream", "--expect-user", "u-1")
		out := w.String()
		if !swapped.Load() {
			t.Fatalf("session_start was never emitted\n%s", out)
		}
		if code, ok := exitCodeOf(err); !ok || code != ExitAccountMismatch {
			t.Fatalf("exit = %v, want %d\n%s", err, ExitAccountMismatch, out)
		}
		if code, _ := lastError(t, out); code != historyErrAccountMismatch {
			t.Errorf("code = %q, want %q\n%s", code, historyErrAccountMismatch, out)
		}
		if got := streamTypes(streamLines(t, out)); !strings.HasSuffix(got, "session_start summary error") {
			t.Errorf("lines = %q, want run to stop fatally right after session_start", got)
		}
		if got := bearers.carrying(fakeUserToken("u-2")); len(got) != 0 {
			t.Errorf("requests carried the new sign-in's token: %v", got)
		}
		fx.mu.Lock()
		defer fx.mu.Unlock()
		if len(fx.received) != 0 {
			t.Errorf("sessions were uploaded after the sign-in changed: %v", fx.received)
		}
	})

	t.Run("sign-in swap between chunk preflight and token read still ends with account_mismatch", func(t *testing.T) {
		fx := newHistoryFixture(t)
		bearers := logBearers(fx)
		var swapped atomic.Bool
		testApp.beforeChunkToken = func() {
			if swapped.CompareAndSwap(false, true) {
				signInAs(t, fx, "u-2")
			}
		}
		t.Cleanup(func() { testApp.beforeChunkToken = nil })

		out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream", "--expect-user", "u-1")
		if !swapped.Load() {
			t.Fatalf("chunk token lookup never ran\n%s", out)
		}
		if code, ok := exitCodeOf(err); !ok || code != ExitAccountMismatch {
			t.Fatalf("exit = %v, want %d\n%s", err, ExitAccountMismatch, out)
		}
		if code, _ := lastError(t, out); code != historyErrAccountMismatch {
			t.Errorf("code = %q, want %q\n%s", code, historyErrAccountMismatch, out)
		}
		if got := streamTypes(streamLines(t, out)); !strings.HasSuffix(got, "session_start summary error") {
			t.Errorf("lines = %q, want run to stop fatally right after session_start", got)
		}
		if got := bearers.carrying(fakeUserToken("u-2")); len(got) != 0 {
			t.Errorf("requests carried the new sign-in's token: %v", got)
		}
		fx.mu.Lock()
		defer fx.mu.Unlock()
		if len(fx.received) != 0 {
			t.Errorf("sessions were uploaded after the sign-in changed: %v", fx.received)
		}
	})

	t.Run("text mode --expect-user sign-in swap between chunk preflight and token read fails with the expected user error", func(t *testing.T) {
		fx := newHistoryFixture(t)
		bearers := logBearers(fx)
		var swapped atomic.Bool
		testApp.beforeChunkToken = func() {
			if swapped.CompareAndSwap(false, true) {
				signInAs(t, fx, "u-2")
			}
		}
		t.Cleanup(func() { testApp.beforeChunkToken = nil })

		out, _, err := termaRun{}.exec(t, "history", "upload", "--expect-user", "u-1")
		if !swapped.Load() {
			t.Fatalf("chunk token lookup never ran\n%s", out)
		}
		if err == nil {
			t.Fatalf("text mode did not fail on account mismatch\n%s", out)
		}
		if _, coded := exitCodeOf(err); coded {
			t.Errorf("text mode ended with an exit code of its own: %v\n%s", err, out)
		}
		if !strings.Contains(err.Error(), "u-1") {
			t.Errorf("err = %q, want it to name u-1", err.Error())
		}
		if got := bearers.carrying(fakeUserToken("u-2")); len(got) != 0 {
			t.Errorf("requests carried the new sign-in's token: %v", got)
		}
		fx.mu.Lock()
		defer fx.mu.Unlock()
		if len(fx.received) != 0 {
			t.Errorf("sessions were uploaded after the sign-in changed: %v", fx.received)
		}
	})
}

func TestHistoryUploadHoldingsWithoutExpectUserNeverUseAnotherAccount(t *testing.T) {
	fx := newHistoryFixture(t)
	bearers := logBearers(fx)
	var swapped atomic.Bool
	testApp.beforeHoldingsClient = func() {
		if swapped.CompareAndSwap(false, true) {
			signInAs(t, fx, "u-2")
		}
	}
	t.Cleanup(func() { testApp.beforeHoldingsClient = nil })

	out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream")
	if code, _ := exitCodeOf(err); code == ExitAccountMismatch || err == nil {
		t.Fatalf("exit = %v, want a failed run that is not account_mismatch\n%s", err, out)
	}
	if !swapped.Load() {
		t.Fatal("the holdings client was never built")
	}
	if got := bearers.carrying(fakeUserToken("u-2")); len(got) != 0 {
		t.Errorf("requests carried the new sign-in's token: %v", got)
	}
	fx.mu.Lock()
	defer fx.mu.Unlock()
	if len(fx.received) != 0 {
		t.Errorf("sessions were uploaded after the sign-in changed: %v", fx.received)
	}
}

func TestHistoryUploadHoldingsFollowASamePersonRelogin(t *testing.T) {
	fx := newHistoryFixture(t)
	bearers := logBearers(fx)
	relogin := storedSessionOf(&fakeAuth{srv: fx.srv}, "u-1")
	relogin.SessionID, relogin.FamilyID = "s-relogin-u-1", "s-relogin-u-1"
	relogin.AccessToken = fakeUserToken("u-1") + "-relogin"
	var swapped atomic.Bool
	testApp.beforeHoldingsClient = func() {
		if swapped.CompareAndSwap(false, true) {
			if err := saveSignIn(fx.cfgDir, relogin); err != nil {
				t.Error(err)
			}
		}
	}
	t.Cleanup(func() { testApp.beforeHoldingsClient = nil })

	out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream", "--expect-user", "u-1")
	if err != nil {
		t.Fatalf("exit = %v, want 0\n%s", err, out)
	}
	holdings := bearers.carrying("/v1/ai/sessions/holdings ")
	if len(holdings) == 0 {
		t.Fatal("no holdings requests")
	}
	for _, h := range holdings {
		if !strings.HasSuffix(h, relogin.AccessToken) {
			t.Errorf("holdings after a same-person re-login used %q, want the new session's token", h)
		}
	}
	if got := sentSources(streamLines(t, out)); len(got) != 2 {
		t.Errorf("sent = %v, want both sessions", got)
	}
}

func TestHistoryUploadRetiredSignInIsSignedOutBeforeMismatch(t *testing.T) {
	for _, expect := range []string{"u-1", contractOtherUser} {
		t.Run(expect, func(t *testing.T) {
			fx := newHistoryFixture(t)
			calls := countHTTP(fx)
			if err := auth.MarkRetired(fx.cfgDir, config.DefaultProfile, ""); err != nil {
				t.Fatal(err)
			}
			out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream", "--expect-user", expect)
			if code, ok := exitCodeOf(err); !ok || code != ExitSignedOut {
				t.Fatalf("exit = %v, want %d\n%s", err, ExitSignedOut, out)
			}
			if code, _ := lastError(t, out); code != historyErrSignedOut {
				t.Errorf("code = %q, want %q", code, historyErrSignedOut)
			}
			if n := calls.Load(); n != 0 {
				t.Errorf("made %d HTTP request(s), want 0", n)
			}
		})
	}
}

func sentSources(lines []map[string]any) []string {
	var out []string
	for _, l := range lines {
		if l["type"] == "session_done" {
			out = append(out, l["source_system"].(string))
		}
	}
	return out
}
