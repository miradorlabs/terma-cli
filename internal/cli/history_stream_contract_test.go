package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/account/secret"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/history"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

// execWith runs `terma args...` with a custom context and stdout writer.
func execWith(t *testing.T, ctx context.Context, out io.Writer, args ...string) (stderr string, err error) {
	t.Helper()
	defer func() { testApp.flags = globalFlags{} }()
	root := testApp.NewRootCommand()
	root.PersistentPostRun = nil
	var errOut bytes.Buffer
	root.SetOut(out)
	root.SetErr(&errOut)
	root.SetArgs(args)
	err = root.ExecuteContext(ctx)
	return errOut.String(), err
}

// checkStreamPlanAccounting checks that every session in plan.sessions reaches exactly one
// terminal outcome (session_done, session_failed, session_skipped, or post-plan team_blocked.skipped).
func checkStreamPlanAccounting(t *testing.T, lines []map[string]any) {
	t.Helper()
	planIdx := -1
	var planned int
	for i, l := range lines {
		if l["type"] == "plan" {
			planIdx = i
			planned = int(l["sessions"].(float64))
			break
		}
	}
	if planIdx < 0 {
		t.Fatalf("no plan line in %s", streamTypes(lines))
	}
	accounted := 0
	for _, l := range lines[planIdx+1:] {
		switch l["type"] {
		case "session_done", "session_failed", "session_skipped":
			accounted++
		case "team_blocked":
			if l["phase"] != "upload" {
				t.Errorf("post-plan team_blocked has phase %q, want %q: %v", l["phase"], "upload", l)
			}
			accounted += int(l["skipped"].(float64))
		}
	}
	if accounted != planned {
		t.Errorf("post-plan outcomes = %d, want plan.sessions = %d (types=%s)", accounted, planned, streamTypes(lines))
	}
}

type hookWriter struct {
	mu  sync.Mutex
	buf bytes.Buffer
	fn  func(p []byte) (int, error)
}

func (w *hookWriter) Write(p []byte) (int, error) {
	if w.fn != nil {
		return w.fn(p)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *hookWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// withStreamAfterCtx injects a test clock into ctx so cancel-grace tests run
// deterministically without mutating package state or sleeping against wall time.
func withStreamAfterCtx(ctx context.Context, fn streamAfterFunc) context.Context {
	return context.WithValue(ctx, streamAfterKey{}, fn)
}

// assertSummaryInterrupted checks the literal JSON wire key "interrupted" (not only the
// Go struct field) on the stream's final summary line.
func assertSummaryInterrupted(t *testing.T, rawOut string, want bool) {
	t.Helper()
	raw := strings.TrimRight(rawOut, "\n")
	lastRaw := raw[strings.LastIndex(raw, "\n")+1:]
	var obj map[string]any
	if err := json.Unmarshal([]byte(lastRaw), &obj); err != nil {
		t.Fatalf("parse summary line %q: %v", lastRaw, err)
	}
	if obj["type"] != "summary" {
		t.Fatalf("last line type = %v, want summary (%s)", obj["type"], lastRaw)
	}
	sumObj, ok := obj["summary"].(map[string]any)
	if !ok {
		t.Fatalf("summary object missing in %s", lastRaw)
	}
	got, present := sumObj["interrupted"]
	if want {
		if !present || got != true || !strings.Contains(lastRaw, `"interrupted":true`) {
			t.Errorf("summary wire line missing literal \"interrupted\":true: %s", lastRaw)
		}
	} else if present && got != false {
		t.Errorf("summary wire line has unexpected interrupted=%v: %s", got, lastRaw)
	}
}

// D2 + R3: Single writer with per-submission bounded grace after cancel; ack wins over
// timer; signal exit code beats exitWith(1) when cancel prevents the final line; non-cancel
// write errors stop the upload; process never exits 0 without a complete final line.
func TestHistoryUploadJSONStreamD2WriterContract(t *testing.T) {
	t.Run("cancel during write still ends on complete summary when reader drains within grace", func(t *testing.T) {
		fx := newHistoryFixture(t)
		graceStarted := make(chan struct{}, 4)
		graceCh := make(chan time.Time)
		ctx, cancel := context.WithCancel(withStreamAfterCtx(context.Background(), func(time.Duration) (<-chan time.Time, func()) {
			select {
			case graceStarted <- struct{}{}:
			default:
			}
			return graceCh, func() {}
		}))
		defer cancel()

		var w hookWriter
		blocked := false
		w.fn = func(p []byte) (int, error) {
			if !blocked && bytes.Contains(p, []byte(`"type":"session_start"`)) {
				blocked = true
				cancel()
				<-graceStarted
			}
			w.mu.Lock()
			defer w.mu.Unlock()
			return w.buf.Write(p)
		}
		_, err := execWith(t, ctx, &w, "history", "upload", "--json-stream")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled\nstdout:\n%s", err, w.String())
		}
		lines := streamLines(t, w.String())
		if last := lines[len(lines)-1]; last["type"] != "summary" {
			t.Fatalf("last line = %v, want complete summary (types=%s)", last, streamTypes(lines))
		}
		assertSummaryInterrupted(t, w.String(), true)
		// Never hit /v1/logs because cancel happened during session_start write.
		if fx.receivedBy("team-a") != 0 {
			t.Errorf("received team-a = %d, want 0", fx.receivedBy("team-a"))
		}
	})

	t.Run("session whose last request succeeded before cancel emits session_done matching summary", func(t *testing.T) {
		fx := newHistoryFixture(t)
		graceStarted := make(chan struct{}, 4)
		graceCh := make(chan time.Time)
		ctx, cancel := context.WithCancel(withStreamAfterCtx(context.Background(), func(time.Duration) (<-chan time.Time, func()) {
			select {
			case graceStarted <- struct{}{}:
			default:
			}
			return graceCh, func() {}
		}))
		defer cancel()

		var w hookWriter
		cancelled := false
		w.fn = func(p []byte) (int, error) {
			// Cancel right as session_done is about to be written (after HTTP 200 completed)
			// and drain once the grace timer is armed.
			if !cancelled && bytes.Contains(p, []byte(`"type":"session_done"`)) {
				cancelled = true
				cancel()
				<-graceStarted
			}
			w.mu.Lock()
			defer w.mu.Unlock()
			return w.buf.Write(p)
		}
		_, err := execWith(t, ctx, &w, "history", "upload", "--json-stream")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled\nstdout:\n%s", err, w.String())
		}
		lines := streamLines(t, w.String())
		var doneCount int
		var doneBytes float64
		for _, l := range lines {
			if l["type"] == "session_done" {
				doneCount++
				doneBytes += l["sent_bytes"].(float64)
			}
		}
		if last := lines[len(lines)-1]; last["type"] != "summary" {
			t.Fatalf("last line = %v, want summary (types=%s)", last, streamTypes(lines))
		}
		assertSummaryInterrupted(t, w.String(), true)
		var sum history.Summary
		if err := json.Unmarshal([]byte(summaryOf(t, w.String())), &sum); err != nil {
			t.Fatal(err)
		}
		if sum.SentSessions != 1 || doneCount != 1 || float64(sum.SentBytes) != doneBytes || !sum.Interrupted {
			t.Errorf("reconcile mismatch: doneCount=%d doneBytes=%v sum=%+v (received=%d)", doneCount, doneBytes, sum, fx.receivedBy("team-a"))
		}
	})

	t.Run("reader that never drains after cancel gets non-zero exit and releases lock", func(t *testing.T) {
		fx := newHistoryFixture(t)
		graceCh := make(chan time.Time)
		ctx, cancel := context.WithCancel(withStreamAfterCtx(context.Background(), func(time.Duration) (<-chan time.Time, func()) {
			return graceCh, func() {}
		}))
		defer cancel()

		unblock := make(chan struct{})
		defer close(unblock)
		var w hookWriter
		w.fn = func(p []byte) (int, error) {
			if bytes.Contains(p, []byte(`"type":"summary"`)) {
				cancel()
				close(graceCh)
				<-unblock
				return 0, io.ErrClosedPipe
			}
			w.mu.Lock()
			defer w.mu.Unlock()
			return w.buf.Write(p)
		}
		_, err := execWith(t, ctx, &w, "history", "upload", "--json-stream")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled when summary write times out after cancel", err)
		}
		if _, coded := exitCodeOf(err); coded {
			t.Errorf("err = %v unexpectedly carries exitCode (would mask signal exit code)", err)
		}
		unlock, lockErr := history.LockUpload(fx.stateDir, fx.account, config.DefaultProfile)
		if lockErr != nil {
			t.Fatalf("upload.lock still held after blocked stdout gave up: %v", lockErr)
		}
		unlock()
	})

	t.Run("existing exitWith(1) does not mask signal code when cancel prevents writing summary", func(t *testing.T) {
		fx := newHistoryFixture(t)
		fx.answer(func(f *historyFixture) {
			f.logsStatus = map[string]int{"team-a": http.StatusBadRequest}
		})
		graceCh := make(chan time.Time)
		ctx, cancel := context.WithCancel(withStreamAfterCtx(context.Background(), func(time.Duration) (<-chan time.Time, func()) {
			return graceCh, func() {}
		}))
		defer cancel()

		unblock := make(chan struct{})
		defer close(unblock)
		var w hookWriter
		w.fn = func(p []byte) (int, error) {
			if bytes.Contains(p, []byte(`"type":"summary"`)) {
				cancel()
				close(graceCh)
				<-unblock
				return 0, io.ErrClosedPipe
			}
			w.mu.Lock()
			defer w.mu.Unlock()
			return w.buf.Write(p)
		}
		_, err := execWith(t, ctx, &w, "history", "upload", "--json-stream")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled (not exitWith(1)) when cancel prevented final summary", err)
		}
		if _, coded := exitCodeOf(err); coded {
			t.Errorf("err = %v carries exitCode, want uncoded context.Canceled so Execute exits 130/143", err)
		}
	})

	t.Run("writer ack wins over already-ready grace timer so delivered summary exits 0", func(t *testing.T) {
		// Pin the ack-vs-timer tie-break deterministically across 1000 iterations with both
		// channels ready simultaneously.
		for range 1000 {
			done := make(chan error, 1)
			done <- nil
			deadline := make(chan time.Time, 1)
			deadline <- time.Now()
			if err, timedOut := awaitWriteOrGrace(done, deadline); err != nil || timedOut {
				t.Fatalf("awaitWriteOrGrace(ready done, ready deadline) = (%v, %v), want (nil, false)", err, timedOut)
			}
		}

		// End-to-end: cancelling right after plan in a dry run still writes the final
		// summary cleanly and exits 0 (non-interrupted).
		newHistoryFixture(t)
		graceCh := make(chan time.Time)
		ctx, cancel := context.WithCancel(withStreamAfterCtx(context.Background(), func(time.Duration) (<-chan time.Time, func()) {
			return graceCh, func() {}
		}))
		defer cancel()

		var w hookWriter
		w.fn = func(p []byte) (int, error) {
			w.mu.Lock()
			n, err := w.buf.Write(p)
			w.mu.Unlock()
			if bytes.Contains(p, []byte(`"type":"plan"`)) {
				cancel()
			}
			return n, err
		}
		_, err := execWith(t, ctx, &w, "history", "upload", "--dry-run", "--json-stream")
		if err != nil {
			t.Fatalf("err = %v, want nil when non-interrupted summary bytes were fully delivered\nstdout:\n%s", err, w.String())
		}
		lines := streamLines(t, w.String())
		if last := lines[len(lines)-1]; last["type"] != "summary" {
			t.Fatalf("last line = %v, want complete summary", last)
		}
		assertSummaryInterrupted(t, w.String(), false)
	})

	t.Run("delayed refresh interrupt still gives final summary its own attempt", func(t *testing.T) {
		fx := newHistoryFixture(t)
		cred := storedSession(&fakeAuth{srv: fx.srv})
		cred.ExpiresAt = time.Now().Add(-time.Hour)
		if err := saveSignIn(fx.cfgDir, cred); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var (
			refreshReturned atomic.Bool
			afterCalls      atomic.Int32
			startedBefore   atomic.Bool
		)
		clockCtx := withStreamAfterCtx(ctx, func(d time.Duration) (<-chan time.Time, func()) {
			if d != cancelGracePeriod {
				t.Errorf("after(%v), want %v", d, cancelGracePeriod)
			}
			afterCalls.Add(1)
			if !refreshReturned.Load() {
				startedBefore.Store(true)
			}
			ch := make(chan time.Time)
			return ch, func() {}
		})

		fx.answer(func(f *historyFixture) {
			f.refreshStatus = http.StatusOK
			f.refreshBody = fmt.Sprintf(`{"access_token":"tok-refreshed","refresh_token":"rt-2","expires_in":3600,"token_type":"Bearer","session_id":%q}`, cred.SessionID)
			f.onRefresh = func(_ context.Context) {
				cancel()
				refreshReturned.Store(true)
			}
		})

		var w hookWriter
		_, err := execWith(t, clockCtx, &w, "history", "upload", "--json-stream")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled\nstdout:\n%s", err, w.String())
		}
		if startedBefore.Load() {
			t.Errorf("grace timer started before refresh returned; summary must get a fresh attempt measured from submission")
		}
		if got := afterCalls.Load(); got != 1 {
			t.Errorf("after calls = %d, want 1 (for final summary)", got)
		}
		lines := streamLines(t, w.String())
		if got := streamTypes(lines); got != "start discover holdings summary" {
			t.Fatalf("lines = %q, want %q\nstdout:\n%s", got, "start discover holdings summary", w.String())
		}
		assertSummaryInterrupted(t, w.String(), true)
	})

	t.Run("late signal when no upload remains is a normal completion", func(t *testing.T) {
		fx := newHistoryFixture(t)
		fx.answer(func(f *historyFixture) {
			f.held = map[string][]map[string]any{
				"team-b": {{"source_system": "codex", "session_id": "22222222-2222-2222-2222-222222222222"}},
			}
		})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var w hookWriter
		w.fn = func(p []byte) (int, error) {
			w.mu.Lock()
			n, err := w.buf.Write(p)
			w.mu.Unlock()
			// Team A's sole planned upload just finished; team B has nothing to send.
			if bytes.Contains(p, []byte(`"type":"session_done"`)) {
				cancel()
			}
			return n, err
		}
		_, err := execWith(t, ctx, &w, "history", "upload", "--json-stream")
		if err != nil {
			t.Fatalf("err = %v, want nil (normal completion when nothing remained)\nstdout:\n%s", err, w.String())
		}
		lines := streamLines(t, w.String())
		if last := lines[len(lines)-1]; last["type"] != "summary" {
			t.Fatalf("last line = %v, want summary (types=%s)", last, streamTypes(lines))
		}
		assertSummaryInterrupted(t, w.String(), false)
		if fx.receivedBy("team-a") != 1 || fx.receivedBy("team-b") != 0 {
			t.Errorf("received team-a=%d team-b=%d, want 1/0", fx.receivedBy("team-a"), fx.receivedBy("team-b"))
		}
	})

	t.Run("non-cancel stdout write error on first write stops uploads and exits non-zero", func(t *testing.T) {
		fx := newHistoryFixture(t)
		var w hookWriter
		w.fn = func([]byte) (int, error) {
			return 0, io.ErrClosedPipe
		}
		_, err := execWith(t, context.Background(), &w, "history", "upload", "--json-stream")
		if !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("err = %v, want io.ErrClosedPipe", err)
		}
		if fx.holdingsCalls() != 0 || fx.receivedBy("team-a") != 0 || fx.receivedBy("team-b") != 0 {
			t.Errorf("upload continued after stdout write error: holdings=%d team-a=%d team-b=%d",
				fx.holdingsCalls(), fx.receivedBy("team-a"), fx.receivedBy("team-b"))
		}
	})

	t.Run("short write or write error on summary never exits 0", func(t *testing.T) {
		for _, mode := range []string{"write_error", "short_write"} {
			t.Run(mode, func(t *testing.T) {
				newHistoryFixture(t)
				var w hookWriter
				w.fn = func(p []byte) (int, error) {
					if bytes.Contains(p, []byte(`"type":"summary"`)) {
						if mode == "short_write" {
							return len(p) / 2, nil
						}
						return 0, io.ErrClosedPipe
					}
					w.mu.Lock()
					defer w.mu.Unlock()
					return w.buf.Write(p)
				}
				_, err := execWith(t, context.Background(), &w, "history", "upload", "--dry-run", "--json-stream")
				if err == nil {
					t.Fatalf("%s: err = nil, want non-nil error (must never exit 0 without complete final line)", mode)
				}
			})
		}
	})
}

// D3: Already-retired sign-in is caught up front in stream mode (even with nothing to send),
// and "no token at send" through the CLI distinguishes lost sign-in (signed_out, exit 6)
// from an environment mismatch (send_failed, exit 1).
func TestHistoryUploadJSONStreamD3SignInUpFrontAndNoTokenAtSend(t *testing.T) {
	t.Run("retired identity with nothing to send fails up front in stream mode", func(t *testing.T) {
		fx := newHistoryFixture(t)
		if err := os.Remove(fx.ccPath); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(fx.cxPath); err != nil {
			t.Fatal(err)
		}
		if err := auth.MarkRetired(fx.cfgDir, config.DefaultProfile, ""); err != nil {
			t.Fatal(err)
		}

		// Stream mode: only error signed_out, exit 6 (no start, no summary).
		out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream")
		if code, ok := exitCodeOf(err); !ok || code != 6 {
			t.Fatalf("stream exit = %v, want 6\n%s", err, out)
		}
		lines := streamLines(t, out)
		if got := streamTypes(lines); got != "error" {
			t.Fatalf("lines = %q, want %q\n%s", got, "error", out)
		}
		if code, _ := lastError(t, out); code != "signed_out" {
			t.Errorf("error code = %q, want %q", code, "signed_out")
		}

		// Text mode keeps main's behavior (D1): nothing to send succeeds cleanly.
		textOut, _, textErr := termaRun{}.exec(t, "history", "upload")
		if textErr != nil {
			t.Fatalf("text mode err = %v, want nil\n%s", textErr, textOut)
		}
	})

	t.Run("no token at send due to lost sign-in emits summary then signed_out exit 6", func(t *testing.T) {
		fx := newHistoryFixture(t)
		if err := os.Remove(fx.cxPath); err != nil {
			t.Fatal(err)
		}
		// Resume state skips holdings so BeforeAttempt passes and attempt 0 hits
		// Transport.credential -> signIn.Token() -> refresh refused -> ("", nil) -> CheckSignInLost (confirmSignInLost).
		rs := history.NewRouteState(fx.account, config.DefaultProfile, "enr-a", "team-a")
		rs.MarkInProgress("claude", "11111111-1111-1111-1111-111111111111", time.Now().Add(-time.Hour), 3, 100, time.Time{})
		if err := history.SaveState(fx.stateDir, rs); err != nil {
			t.Fatal(err)
		}
		cred := storedSession(&fakeAuth{srv: fx.srv})
		cred.ExpiresAt = time.Now().Add(-time.Hour)
		if err := saveSignIn(fx.cfgDir, cred); err != nil {
			t.Fatal(err)
		}
		fx.answer(func(f *historyFixture) {
			f.refreshStatus = http.StatusUnauthorized
			f.refreshBody = `{"error":{"code":"UNAUTHENTICATED","message":"refresh revoked"}}`
		})
		out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream")
		if code, ok := exitCodeOf(err); !ok || code != 6 {
			t.Fatalf("exit = %v, want 6\n%s", err, out)
		}
		lines := streamLines(t, out)
		if got := streamTypes(lines); got != "start discover plan session_start summary error" {
			t.Fatalf("lines = %q\n%s", got, out)
		}
		if code, _ := lastError(t, out); code != "signed_out" {
			t.Errorf("error code = %q, want %q", code, "signed_out")
		}
	})

	t.Run("no token at send due to auth host mismatch is NOT mapped to signed_out", func(t *testing.T) {
		fx := newHistoryFixture(t)
		if err := os.Remove(fx.cxPath); err != nil {
			t.Fatal(err)
		}
		// Credential is for a different auth host; routing state matches its AccountKey, and
		// resume state skips holdings so send reaches signInSource.Token directly.
		otherAuth := "https://other-auth.example.test"
		cred := storedSession(&fakeAuth{srv: fx.srv})
		cred.AuthURL = otherAuth
		if err := saveSignIn(fx.cfgDir, cred); err != nil {
			t.Fatal(err)
		}
		otherAcct := cred.Account()
		if _, err := routing.Replace(fx.stateDir, config.DefaultProfile, nil, otherAcct, func(s *routing.State) error {
			now := time.Now().UTC()
			s.Teams = []routing.Team{{
				EnrollmentID: "enr-a", TeamID: "team-a", OrganizationID: "org-a", AuthURL: fx.srv.URL,
				Policy: config.Policy{
					Mode: config.ModeRepo, Repositories: []string{"github.com/acme/repo-a"},
					IncludePrompts: true, IncludeToolContent: true,
					OrganizationID: "org-a", TeamID: "team-a", AuthURL: fx.srv.URL, FetchedAt: now,
				},
			}}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		rs := history.NewRouteState(otherAcct, config.DefaultProfile, "enr-a", "team-a")
		rs.MarkInProgress("claude", "11111111-1111-1111-1111-111111111111", time.Now().Add(-time.Hour), 3, 100, time.Time{})
		if err := history.SaveState(fx.stateDir, rs); err != nil {
			t.Fatal(err)
		}

		out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream")
		if code, ok := exitCodeOf(err); !ok || code != 1 {
			t.Fatalf("exit = %v, want 1 (NOT signed_out/6)\n%s", err, out)
		}
		lines := streamLines(t, out)
		if got := streamTypes(lines); got != "start discover plan session_start team_blocked summary" {
			t.Fatalf("lines = %q, want send_failed summary (not error signed_out)\n%s", got, out)
		}
		if b := lines[4]; b["phase"] != "upload" || b["reason_code"] != "send_failed" || b["skipped"] != float64(1) {
			t.Errorf("team_blocked = %v, want upload send_failed skipped=1", b)
		}
	})
}

// R2: Pre-stream flag conflict (--output= with empty value) emits an error line in --json-stream mode.
func TestHistoryUploadJSONStreamD4PreStreamErrors(t *testing.T) {
	t.Run("empty --output= is rejected", func(t *testing.T) {
		newHistoryFixture(t)
		out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream", "--output=")
		if code, ok := exitCodeOf(err); !ok || code != 1 {
			t.Fatalf("exit = %v, want 1\n%s", err, out)
		}
		lines := streamLines(t, out)
		if got := streamTypes(lines); got != "error" {
			t.Fatalf("lines = %q, want %q\n%s", got, "error", out)
		}
		if code, msg := lastError(t, out); code != "failed" || !strings.Contains(msg, "--output") {
			t.Errorf("error = (%q, %q), want failed mentioning --output", code, msg)
		}
	})
}

// D6 + Codex uploader.go:349: An older resumable session outside --since on a
// discovery-blocked team emits team_blocked (phase "discovery") and accounts for it in
// summary.skipped_segments, then resumes and uploads once the team is unblocked.
func TestHistoryUploadJSONStreamOutsideSinceResumableBlocked(t *testing.T) {
	fx := newHistoryFixture(t)
	if err := os.Remove(fx.cxPath); err != nil {
		t.Fatal(err)
	}
	// Age team-a's transcript beyond --since=24h, and mark it in_progress in resume state.
	veryOld := time.Now().UTC().Add(-10 * 24 * time.Hour)
	if err := os.Chtimes(fx.ccPath, veryOld, veryOld); err != nil {
		t.Fatal(err)
	}
	rs := history.NewRouteState(fx.account, config.DefaultProfile, "enr-a", "team-a")
	rs.MarkInProgress("claude", "11111111-1111-1111-1111-111111111111", time.Now().Add(-time.Hour), 3, 100, time.Time{})
	if err := history.SaveState(fx.stateDir, rs); err != nil {
		t.Fatal(err)
	}
	if _, err := routing.Update(fx.stateDir, config.DefaultProfile, routing.Expect{Account: fx.account}, func(s *routing.State) error {
		for i := range s.Teams {
			if s.Teams[i].TeamID == "team-a" {
				s.Teams[i].Refusals = 1
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	out, _, err := termaRun{}.exec(t, "history", "upload", "--since", "24h", "--json-stream")
	if err != nil {
		t.Fatalf("upload: %v\n%s", err, out)
	}
	lines := streamLines(t, out)
	if got := streamTypes(lines); got != "start discover team_blocked plan summary" {
		t.Fatalf("lines = %q, want start discover team_blocked plan summary\n%s", got, out)
	}
	b := lines[2]
	if b["enrollment_id"] != "enr-a" || b["phase"] != "discovery" ||
		b["reason_code"] != "team_blocked:suspended" || b["skipped"] != float64(1) {
		t.Errorf("team_blocked = %v, want enr-a discovery team_blocked:suspended skipped=1", b)
	}
	var sum history.Summary
	if err := json.Unmarshal([]byte(summaryOf(t, out)), &sum); err != nil {
		t.Fatal(err)
	}
	if sum.SkippedSegments["team_blocked:suspended"] != 1 || len(sum.TeamIssues) != 0 {
		t.Errorf("summary = %+v, want skipped_segments[team_blocked:suspended]=1 and empty team_issues", sum)
	}

	// Unblock team-a: the second run resumes and uploads the older session.
	if _, err := routing.Update(fx.stateDir, config.DefaultProfile, routing.Expect{Account: fx.account}, func(s *routing.State) error {
		for i := range s.Teams {
			s.Teams[i].Refusals = 0
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	out2, _, err := termaRun{}.exec(t, "history", "upload", "--since", "24h", "--json-stream")
	if err != nil {
		t.Fatalf("recovery upload: %v\n%s", err, out2)
	}
	if fx.receivedBy("team-a") != 1 {
		t.Errorf("recovery received team-a = %d, want 1", fx.receivedBy("team-a"))
	}
}

// Cancelling a real context during discovery ends on summary (interrupted: true) without
// emitting discover or plan.
func TestHistoryUploadJSONStreamCancelDuringDiscovery(t *testing.T) {
	newHistoryFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var w hookWriter
	w.fn = func(p []byte) (int, error) {
		w.mu.Lock()
		n, err := w.buf.Write(p)
		w.mu.Unlock()
		if bytes.Contains(p, []byte(`"type":"start"`)) {
			// Cancel immediately once start is written so discovery sees a live cancelled context.
			cancel()
		}
		return n, err
	}
	_, err := execWith(t, ctx, &w, "history", "upload", "--json-stream")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled\nstdout:\n%s", err, w.String())
	}
	lines := streamLines(t, w.String())
	if got := streamTypes(lines); got != "start summary" {
		t.Fatalf("lines = %q, want %q\n%s", got, "start summary", w.String())
	}
	var sum history.Summary
	if err := json.Unmarshal([]byte(summaryOf(t, w.String())), &sum); err != nil {
		t.Fatal(err)
	}
	if !sum.Interrupted {
		t.Errorf("summary.Interrupted = false, want true")
	}
}

// Mid-upload team stops (send_failed, org_access_lost on send, and 5 consecutive
// rejections) all emit team_blocked with phase "upload" and reconcile with plan.sessions.
func TestHistoryUploadJSONStreamMidUploadTeamStops(t *testing.T) {
	t.Run("send_failed stops team mid-upload", func(t *testing.T) {
		fx := newHistoryFixture(t)
		fx.answer(func(f *historyFixture) {
			f.logsStatus = map[string]int{"team-a": http.StatusForbidden}
			f.logsBody = map[string]string{"team-a": `{"message":"forbidden"}`}
		})
		out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream")
		if code, ok := exitCodeOf(err); !ok || code != 1 {
			t.Fatalf("exit = %v, want 1\n%s", err, out)
		}
		lines := streamLines(t, out)
		const want = "start discover holdings holdings plan session_start team_blocked session_start session_done summary"
		if got := streamTypes(lines); got != want {
			t.Fatalf("lines = %q, want %q\n%s", got, want, out)
		}
		if b := lines[6]; b["team_id"] != "team-a" || b["phase"] != "upload" || b["reason_code"] != "send_failed" || b["skipped"] != float64(1) {
			t.Errorf("team_blocked = %v, want team-a upload send_failed skipped=1", b)
		}
		checkStreamPlanAccounting(t, lines)
	})

	t.Run("org_access_lost on send stops both teams and second run recovers", func(t *testing.T) {
		fx := newHistoryFixture(t)
		if _, err := routing.Update(fx.stateDir, config.DefaultProfile, routing.Expect{Account: fx.account}, func(s *routing.State) error {
			for i := range s.Teams {
				s.Teams[i].OrganizationID = "org-shared"
				s.Teams[i].Policy.OrganizationID = "org-shared"
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		fx.answer(func(f *historyFixture) {
			f.logsStatus = map[string]int{"team-a": http.StatusForbidden}
			f.logsBody = map[string]string{"team-a": `{"message":"org blocked","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"ORG_NOT_ACCESSIBLE"}]}`}
		})
		out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream")
		if code, ok := exitCodeOf(err); !ok || code != 1 {
			t.Fatalf("exit = %v, want 1\n%s", err, out)
		}
		lines := streamLines(t, out)
		const want = "start discover holdings holdings plan session_start team_blocked team_blocked summary"
		if got := streamTypes(lines); got != want {
			t.Fatalf("lines = %q, want %q\n%s", got, want, out)
		}
		for i, wantTeam := range []string{"team-a", "team-b"} {
			b := lines[6+i]
			if b["team_id"] != wantTeam || b["phase"] != "upload" || b["reason_code"] != "org_access_lost" || b["skipped"] != float64(1) {
				t.Errorf("team_blocked[%d] = %v, want %s upload org_access_lost skipped=1", i, b, wantTeam)
			}
		}
		checkStreamPlanAccounting(t, lines)

		// Restore org access and verify a second run uploads both teams' sessions.
		if _, err := routing.Update(fx.stateDir, config.DefaultProfile, routing.Expect{Account: fx.account}, func(s *routing.State) error {
			for i := range s.Teams {
				s.Teams[i].Refusals = 0
				s.Teams[i].RefusedAt = time.Time{}
				s.Teams[i].LastError = ""
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		fx.answer(func(f *historyFixture) {
			f.logsStatus = nil
			f.logsBody = nil
		})
		out2, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream")
		if err != nil {
			t.Fatalf("recovery upload: %v\n%s", err, out2)
		}
		if fx.receivedBy("team-a") != 1 || fx.receivedBy("team-b") != 1 {
			t.Errorf("recovery received team-a=%d team-b=%d, want 1 each", fx.receivedBy("team-a"), fx.receivedBy("team-b"))
		}
	})

	t.Run("five rejections in a row blocks remaining sessions", func(t *testing.T) {
		fx := newHistoryFixture(t)
		if err := os.Remove(fx.cxPath); err != nil {
			t.Fatal(err)
		}
		oldTime := time.Now().UTC().Add(-4 * time.Hour)
		projectDir := filepath.Dir(fx.ccPath)
		// Add 5 more Claude sessions (total 6 for team-a).
		for i := 2; i <= 6; i++ {
			sid := fmt.Sprintf("11111111-1111-1111-1111-11111111111%d", i)
			p := filepath.Join(projectDir, sid+".jsonl")
			content := strings.Join([]string{
				`{"type":"user","uuid":"u1","promptId":"p1","sessionId":"` + sid + `","cwd":` + jsonQuote(fx.repoA) + `,"version":"2.1.301","timestamp":"` + oldTime.Format(time.RFC3339Nano) + `","message":{"role":"user","content":"prompt"}}`,
				`{"type":"assistant","uuid":"a1","sessionId":"` + sid + `","cwd":` + jsonQuote(fx.repoA) + `,"version":"2.1.301","timestamp":"` + oldTime.Add(time.Second).Format(time.RFC3339Nano) + `","requestId":"req_1","message":{"id":"msg_1","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"reply"}],"usage":{"input_tokens":10,"output_tokens":5}}}`,
			}, "\n") + "\n"
			if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			_ = os.Chtimes(p, oldTime, oldTime)
		}
		fx.answer(func(f *historyFixture) {
			f.logsStatus = map[string]int{"team-a": http.StatusBadRequest}
		})
		out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream")
		if code, ok := exitCodeOf(err); !ok || code != 1 {
			t.Fatalf("exit = %v, want 1\n%s", err, out)
		}
		lines := streamLines(t, out)
		const want = "start discover holdings plan " +
			"session_start session_failed session_start session_failed " +
			"session_start session_failed session_start session_failed " +
			"session_start session_failed team_blocked summary"
		if got := streamTypes(lines); got != want {
			t.Fatalf("lines = %q\nwant    %q\n%s", got, want, out)
		}
		b := lineOf(t, lines, "team_blocked")
		if b["team_id"] != "team-a" || b["phase"] != "upload" || b["reason_code"] != "send_failed" || b["skipped"] != float64(1) {
			t.Errorf("team_blocked = %v, want team-a upload send_failed skipped=1", b)
		}
		checkStreamPlanAccounting(t, lines)
	})
}

// R4: Replacing the sign-in with another valid session for the same user mid-run is NOT
// misclassified as signed_out (exit 6).
func TestHistoryUploadJSONStreamReplacementSignInMidRun(t *testing.T) {
	t.Run("re-login with new session id mid-run continues without signed_out", func(t *testing.T) {
		fx := newHistoryFixture(t)
		fx.answer(func(f *historyFixture) {
			f.onHoldings = func(proj string) {
				if proj == "team-b" {
					replacement := storedSession(&fakeAuth{srv: fx.srv})
					replacement.SessionID = "sess-replacement-mid-run"
					replacement.AccessToken = "tok-replacement"
					_ = saveSignIn(fx.cfgDir, replacement)
				}
			}
		})
		out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream")
		if err != nil {
			t.Fatalf("unexpected error: %v\n%s", err, out)
		}
		lines := streamLines(t, out)
		if last := lines[len(lines)-1]; last["type"] != "summary" {
			t.Fatalf("last line = %v, want summary (not error signed_out)\n%s", last, out)
		}
		checkStreamPlanAccounting(t, lines)
		var sum history.Summary
		if err := json.Unmarshal([]byte(summaryOf(t, out)), &sum); err != nil {
			t.Fatal(err)
		}
		if sum.SentSessions != 2 {
			t.Errorf("sent_sessions = %d, want 2", sum.SentSessions)
		}
	})

	t.Run("session-id mismatch with valid replacement session on disk does not return SignInLostError", func(t *testing.T) {
		fx := newHistoryFixture(t)
		replacement := storedSession(&fakeAuth{srv: fx.srv})
		replacement.SessionID = "sess-replacement-mid-run"
		replacement.AccessToken = "tok-replacement-valid"
		if err := saveSignIn(fx.cfgDir, replacement); err != nil {
			t.Fatal(err)
		}
		// Simulate relay_signin.go returning ("", nil) on a transient session-id mismatch
		// while a valid replacement session is stored on disk; confirmSignInLost must
		// re-read identity/credential and return nil so Transport reports TransientError
		// rather than SignInLostError.
		signIn := &stubEmptySignIn{account: fx.account}
		tr := &history.Transport{
			Version:        "test",
			HTTP:           fx.srv.Client(),
			SignIn:         signIn,
			InitialBackoff: time.Millisecond,
			MaxBackoff:     time.Millisecond,
			Sleep:          func(context.Context, time.Duration) error { return nil },
		}
		err := tr.NewRoutePacer().Send(context.Background(), history.SendRequest{
			Endpoint:         fx.srv.URL,
			TeamID:           "team-a",
			Account:          fx.account,
			Body:             []byte("payload"),
			FailOnSignInLost: true,
			CheckSignInLost:  confirmSignInLost(fx.cfgDir, config.DefaultProfile, fx.srv.URL),
		})
		var lost *history.SignInLostError
		var transient *history.TransientError
		if errors.As(err, &lost) {
			t.Fatalf("Transport.Send = SignInLostError (%v), replacement sign-in must not be classified as signed_out", err)
		}
		if !errors.As(err, &transient) {
			t.Fatalf("Transport.Send = %v, want *history.TransientError", err)
		}
		// Contrast: deleting the credential causes the same hook to report SignInLostError.
		if err := auth.DeleteCredential(fx.cfgDir, config.DefaultProfile); err != nil {
			t.Fatal(err)
		}
		err = tr.NewRoutePacer().Send(context.Background(), history.SendRequest{
			Endpoint:         fx.srv.URL,
			TeamID:           "team-a",
			Account:          fx.account,
			Body:             []byte("payload"),
			FailOnSignInLost: true,
			CheckSignInLost:  confirmSignInLost(fx.cfgDir, config.DefaultProfile, fx.srv.URL),
		})
		if !errors.As(err, &lost) {
			t.Fatalf("after DeleteCredential, Transport.Send = %v, want *history.SignInLostError", err)
		}
	})

	t.Run("confirmSignInLost returns nil when replacement valid session is on disk", func(t *testing.T) {
		fx := newHistoryFixture(t)
		replacement := storedSession(&fakeAuth{srv: fx.srv})
		replacement.SessionID = "sess-replacement-2"
		if err := saveSignIn(fx.cfgDir, replacement); err != nil {
			t.Fatal(err)
		}
		check := confirmSignInLost(fx.cfgDir, config.DefaultProfile, fx.srv.URL)
		if got := check(context.Background(), fx.account); got != nil {
			t.Errorf("confirmSignInLost = %v, want nil for valid replacement session", got)
		}
	})
}

type stubEmptySignIn struct{ account string }

func (s *stubEmptySignIn) Account() string                               { return s.account }
func (s *stubEmptySignIn) Token(context.Context, string) (string, error) { return "", nil }
func (s *stubEmptySignIn) Refused(context.Context, string)               {}
func (s *stubEmptySignIn) Retired(string)                                {}

// R1 + R5: Pin every row of R1's table in --json-stream mode (complementary to
// TestHistoryUploadD1TextAndJSONMatchMain for text and -o json).
func TestHistoryUploadJSONStreamR1Table(t *testing.T) {
	t.Run("row 1 sign-out during team B holdings", func(t *testing.T) {
		fx := newHistoryFixture(t)
		fx.answer(func(f *historyFixture) {
			f.onHoldings = func(proj string) {
				if proj == "team-b" {
					_ = auth.DeleteCredential(fx.cfgDir, config.DefaultProfile)
				}
			}
		})
		out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream")
		if code, ok := exitCodeOf(err); !ok || code != 6 {
			t.Fatalf("exit = %v, want 6\n%s", err, out)
		}
		lines := streamLines(t, out)
		if got := streamTypes(lines); got != "start discover holdings holdings plan summary error" {
			t.Fatalf("lines = %q\n%s", got, out)
		}
		if code, _ := lastError(t, out); code != "signed_out" {
			t.Errorf("code = %q, want signed_out", code)
		}
		if fx.receivedBy("team-a") != 0 || fx.receivedBy("team-b") != 0 {
			t.Errorf("sent team-a=%d team-b=%d, want 0/0 in plan-first stream mode", fx.receivedBy("team-a"), fx.receivedBy("team-b"))
		}
	})

	t.Run("row 2 resumed plus candidate with holdings 503 uploads resumed session", func(t *testing.T) {
		fx := newHistoryFixture(t)
		if err := os.Remove(fx.cxPath); err != nil {
			t.Fatal(err)
		}
		oldTime := time.Now().UTC().Add(-3 * time.Hour)
		p2 := filepath.Join(filepath.Dir(fx.ccPath), "11111111-1111-1111-1111-111111111112.jsonl")
		if err := os.WriteFile(p2, []byte(makeClaudeTranscript("11111111-1111-1111-1111-111111111112", fx.repoA, oldTime)), 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(p2, oldTime, oldTime)
		rs := history.NewRouteState(fx.account, config.DefaultProfile, "enr-a", "team-a")
		rs.MarkInProgress("claude", "11111111-1111-1111-1111-111111111111", time.Now().Add(-time.Hour), 3, 100, time.Time{})
		if err := history.SaveState(fx.stateDir, rs); err != nil {
			t.Fatal(err)
		}
		fx.answer(func(f *historyFixture) {
			f.holdingsStatus = map[string]int{"team-a": http.StatusServiceUnavailable}
		})
		out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream")
		if code, ok := exitCodeOf(err); !ok || code != 1 {
			t.Fatalf("exit = %v, want 1\n%s", err, out)
		}
		lines := streamLines(t, out)
		const want = "start discover holdings team_blocked plan session_start session_done summary"
		if got := streamTypes(lines); got != want {
			t.Fatalf("lines = %q, want %q\n%s", got, want, out)
		}
		if b := lines[3]; b["phase"] != "plan" || b["reason_code"] != "holdings_check_failed" || b["skipped"] != float64(1) {
			t.Errorf("team_blocked = %v, want plan holdings_check_failed skipped=1", b)
		}
		if p := lines[4]; p["sessions"] != float64(1) {
			t.Errorf("plan = %v, want 1 planned (resumed) session", p)
		}
		checkStreamPlanAccounting(t, lines)
		var sum history.Summary
		if err := json.Unmarshal([]byte(summaryOf(t, out)), &sum); err != nil {
			t.Fatal(err)
		}
		if sum.SentSessions != 1 || sum.SkippedSessions["holdings_check_failed"] != 1 {
			t.Errorf("summary = %+v, want sent_sessions=1 holdings_check_failed=1", sum)
		}
	})

	t.Run("row 3 successful two-team upload", func(t *testing.T) {
		newHistoryFixture(t)
		out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream")
		if err != nil {
			t.Fatalf("err = %v\n%s", err, out)
		}
		lines := streamLines(t, out)
		const want = "start discover holdings holdings plan session_start session_done session_start session_done summary"
		if got := streamTypes(lines); got != want {
			t.Fatalf("lines = %q, want %q\n%s", got, want, out)
		}
		checkStreamPlanAccounting(t, lines)
	})

	t.Run("row 4 late ORG_NOT_ACCESSIBLE on team B blocks both teams in plan", func(t *testing.T) {
		fx := newHistoryFixture(t)
		if _, err := routing.Update(fx.stateDir, config.DefaultProfile, routing.Expect{Account: fx.account}, func(s *routing.State) error {
			for i := range s.Teams {
				s.Teams[i].OrganizationID = "org-shared"
				s.Teams[i].Policy.OrganizationID = "org-shared"
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		fx.answer(func(f *historyFixture) {
			f.holdingsStatus = map[string]int{"team-b": http.StatusForbidden}
			f.holdingsBody = map[string]string{"team-b": `{"error":{"code":"PERMISSION_DENIED","reason":"ORG_NOT_ACCESSIBLE","message":"organization is not accessible"}}`}
		})
		out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream")
		if code, ok := exitCodeOf(err); !ok || code != 1 {
			t.Fatalf("exit = %v, want 1\n%s", err, out)
		}
		lines := streamLines(t, out)
		if got := streamTypes(lines); got != "start discover holdings holdings team_blocked team_blocked plan summary" {
			t.Fatalf("lines = %q\n%s", got, out)
		}
		if fx.receivedBy("team-a") != 0 || fx.receivedBy("team-b") != 0 {
			t.Errorf("received team-a=%d team-b=%d, want 0/0", fx.receivedBy("team-a"), fx.receivedBy("team-b"))
		}
		checkStreamPlanAccounting(t, lines)
	})

	t.Run("row 5 team A first send returns SIGN_IN_RETIRED after planning A and B", func(t *testing.T) {
		fx := newHistoryFixture(t)
		fx.answer(func(f *historyFixture) {
			f.logsStatus = map[string]int{"team-a": http.StatusUnauthorized}
			f.logsBody = map[string]string{"team-a": `{"message":"sign-in retired","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"SIGN_IN_RETIRED"}]}`}
		})
		out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream")
		if code, ok := exitCodeOf(err); !ok || code != 6 {
			t.Fatalf("exit = %v, want 6\n%s", err, out)
		}
		lines := streamLines(t, out)
		if got := streamTypes(lines); got != "start discover holdings holdings plan session_start summary error" {
			t.Fatalf("lines = %q\n%s", got, out)
		}
		if code, _ := lastError(t, out); code != "signed_out" {
			t.Errorf("code = %q, want signed_out", code)
		}
		// Plan-first planned both A and B before sending A.
		sumLine := lines[len(lines)-2]["summary"].(map[string]any)
		planned := sumLine["planned"].([]any)
		if len(planned) != 2 {
			t.Errorf("planned len = %d, want 2 (A and B in plan-first stream mode)", len(planned))
		}
	})

	t.Run("row 6 discovery-blocked resumable session outside since", func(t *testing.T) {
		fx := newHistoryFixture(t)
		if err := os.Remove(fx.cxPath); err != nil {
			t.Fatal(err)
		}
		veryOld := time.Now().UTC().Add(-10 * 24 * time.Hour)
		if err := os.Chtimes(fx.ccPath, veryOld, veryOld); err != nil {
			t.Fatal(err)
		}
		rs := history.NewRouteState(fx.account, config.DefaultProfile, "enr-a", "team-a")
		rs.MarkInProgress("claude", "11111111-1111-1111-1111-111111111111", time.Now().Add(-time.Hour), 3, 100, time.Time{})
		if err := history.SaveState(fx.stateDir, rs); err != nil {
			t.Fatal(err)
		}
		if _, err := routing.Update(fx.stateDir, config.DefaultProfile, routing.Expect{Account: fx.account}, func(s *routing.State) error {
			for i := range s.Teams {
				if s.Teams[i].TeamID == "team-a" {
					s.Teams[i].Refusals = 1
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		out, _, err := termaRun{}.exec(t, "history", "upload", "--since", "24h", "--json-stream")
		if err != nil {
			t.Fatalf("err = %v\n%s", err, out)
		}
		lines := streamLines(t, out)
		if got := streamTypes(lines); got != "start discover team_blocked plan summary" {
			t.Fatalf("lines = %q\n%s", got, out)
		}
		var sum history.Summary
		if err := json.Unmarshal([]byte(summaryOf(t, out)), &sum); err != nil {
			t.Fatal(err)
		}
		if sum.SkippedSegments["team_blocked:suspended"] != 1 {
			t.Errorf("skipped_segments = %v, want team_blocked:suspended=1", sum.SkippedSegments)
		}
	})
}

func TestHistoryUploadJSONStreamReplacementSignInOnRetired(t *testing.T) {
	const retiredBody = `{"error":{"code":"PERMISSION_DENIED","reason":"SIGN_IN_RETIRED","message":"sign-in retired"}}`

	replaceSignIn := func(t *testing.T, fx *historyFixture) {
		t.Helper()
		cred := storedSession(&fakeAuth{srv: fx.srv})
		cred.SessionID = "sess-replacement"
		cred.AccessToken = "tok-replacement"
		cred.RefreshToken = "rt-replacement"
		cred.ExpiresAt = time.Now().Add(time.Hour)
		if err := saveSignIn(fx.cfgDir, cred); err != nil {
			t.Errorf("save replacement sign-in: %v", err)
		}
	}

	t.Run("ingest SIGN_IN_RETIRED while replacement sign-in is stored", func(t *testing.T) {
		fx := newHistoryFixture(t)
		fx.answer(func(f *historyFixture) {
			f.logsStatus = map[string]int{"team-a": http.StatusForbidden}
			f.logsBody = map[string]string{"team-a": retiredBody}
			f.onLogs = func(proj string) {
				if proj == "team-a" {
					replaceSignIn(t, fx)
				}
			}
		})
		out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream")
		if code, ok := exitCodeOf(err); !ok || code != 1 {
			t.Fatalf("exit = %v, want exitWith(1) (not signed_out 6)\nstdout:\n%s", err, out)
		}
		lines := streamLines(t, out)
		const want = "start discover holdings holdings plan session_start team_blocked session_start session_done summary"
		if got := streamTypes(lines); got != want {
			t.Fatalf("lines = %q, want %q\nstdout:\n%s", got, want, out)
		}
		if b := lines[6]; b["team_id"] != "team-a" || b["phase"] != "upload" || b["reason_code"] != "send_failed" || b["skipped"] != float64(1) {
			t.Errorf("team-a team_blocked = %v, want upload/send_failed/skipped=1", b)
		}
		if d := lines[8]; d["team_id"] != "team-b" || d["type"] != "session_done" {
			t.Errorf("team-b outcome = %v, want session_done with replacement sign-in", d)
		}
		checkStreamPlanAccounting(t, lines)
		st, found, loadErr := history.LoadState(fx.stateDir, fx.account, config.DefaultProfile, "enr-a", "team-a")
		if loadErr != nil || !found || !st.IsInProgress(history.SessionKey("claude", "11111111-1111-1111-1111-111111111111")) {
			t.Errorf("team-a session state = (found=%v err=%v in_progress=%v), want in_progress so next run resumes", found, loadErr, st.IsInProgress(history.SessionKey("claude", "11111111-1111-1111-1111-111111111111")))
		}
	})

	t.Run("holdings SIGN_IN_RETIRED while replacement sign-in is stored", func(t *testing.T) {
		fx := newHistoryFixture(t)
		if err := os.Remove(fx.cxPath); err != nil {
			t.Fatal(err)
		}
		fx.answer(func(f *historyFixture) {
			f.holdingsStatus = map[string]int{"team-a": http.StatusForbidden}
			f.holdingsBody = map[string]string{"team-a": retiredBody}
			f.onHoldings = func(proj string) {
				if proj == "team-a" {
					replaceSignIn(t, fx)
				}
			}
		})
		out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream")
		if code, ok := exitCodeOf(err); !ok || code != 1 {
			t.Fatalf("exit = %v, want exitWith(1) (not signed_out 6)\nstdout:\n%s", err, out)
		}
		lines := streamLines(t, out)
		const want = "start discover holdings team_blocked plan summary"
		if got := streamTypes(lines); got != want {
			t.Fatalf("lines = %q, want %q\nstdout:\n%s", got, want, out)
		}
		if b := lines[3]; b["team_id"] != "team-a" || b["phase"] != "plan" || b["reason_code"] != "holdings_check_failed" || b["skipped"] != float64(1) {
			t.Errorf("team-a team_blocked = %v, want plan/holdings_check_failed/skipped=1", b)
		}
	})
}

func TestHistoryUploadJSONStreamFinalLineAfterEarlierGiveUp(t *testing.T) {
	t.Run("reader drains during final summary attempt", func(t *testing.T) {
		newHistoryFixture(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		blockedAtStart := make(chan struct{})
		releaseBlock := make(chan struct{})
		timer1 := make(chan time.Time, 1)
		timer2 := make(chan time.Time, 1)
		timer1Started := make(chan struct{})
		timer2Started := make(chan struct{})
		var afterCalls atomic.Int32

		clockCtx := withStreamAfterCtx(ctx, func(d time.Duration) (<-chan time.Time, func()) {
			if d != cancelGracePeriod {
				t.Errorf("after(%v), want %v", d, cancelGracePeriod)
			}
			switch afterCalls.Add(1) {
			case 1:
				close(timer1Started)
				return timer1, func() {}
			case 2:
				close(timer2Started)
				return timer2, func() {}
			default:
				ch := make(chan time.Time, 1)
				ch <- time.Now()
				return ch, func() {}
			}
		})

		var w hookWriter
		var blockedOnce sync.Once
		w.fn = func(p []byte) (int, error) {
			if bytes.Contains(p, []byte(`"type":"session_start"`)) {
				blockedOnce.Do(func() {
					close(blockedAtStart)
					<-releaseBlock
				})
			}
			w.mu.Lock()
			defer w.mu.Unlock()
			return w.buf.Write(p)
		}

		go func() {
			<-blockedAtStart
			cancel()
			<-timer1Started
			timer1 <- time.Now()
			<-timer2Started
			close(releaseBlock)
		}()

		_, err := execWith(t, clockCtx, &w, "history", "upload", "--json-stream")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled\nstdout:\n%s", err, w.String())
		}
		if got := afterCalls.Load(); got != 2 {
			t.Errorf("after calls = %d, want 2 (blocked session_start + final summary)", got)
		}
		lines := streamLines(t, w.String())
		const want = "start discover holdings holdings plan session_start summary"
		if got := streamTypes(lines); got != want {
			t.Fatalf("lines = %q, want %q\nstdout:\n%s", got, want, w.String())
		}
		assertSummaryInterrupted(t, w.String(), true)
	})

	t.Run("reader stays blocked so final summary times out on its own attempt", func(t *testing.T) {
		fx := newHistoryFixture(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		blockedAtStart := make(chan struct{})
		releaseBlock := make(chan struct{})
		t.Cleanup(func() { close(releaseBlock) })
		timer1 := make(chan time.Time, 1)
		timer2 := make(chan time.Time, 1)
		timer1Started := make(chan struct{})
		timer2Started := make(chan struct{})
		var afterCalls atomic.Int32

		clockCtx := withStreamAfterCtx(ctx, func(d time.Duration) (<-chan time.Time, func()) {
			if d != cancelGracePeriod {
				t.Errorf("after(%v), want %v", d, cancelGracePeriod)
			}
			switch afterCalls.Add(1) {
			case 1:
				close(timer1Started)
				return timer1, func() {}
			case 2:
				close(timer2Started)
				return timer2, func() {}
			default:
				ch := make(chan time.Time, 1)
				ch <- time.Now()
				return ch, func() {}
			}
		})

		var w hookWriter
		var blockedOnce sync.Once
		w.fn = func(p []byte) (int, error) {
			if bytes.Contains(p, []byte(`"type":"session_start"`)) {
				blockedOnce.Do(func() {
					close(blockedAtStart)
					<-releaseBlock
				})
			}
			w.mu.Lock()
			defer w.mu.Unlock()
			return w.buf.Write(p)
		}

		go func() {
			<-blockedAtStart
			cancel()
			<-timer1Started
			timer1 <- time.Now()
			<-timer2Started
			timer2 <- time.Now()
		}()

		_, err := execWith(t, clockCtx, &w, "history", "upload", "--json-stream")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled\nstdout:\n%s", err, w.String())
		}
		if got := afterCalls.Load(); got != 2 {
			t.Errorf("after calls = %d, want 2 (blocked session_start + final summary)", got)
		}
		unlock, lockErr := history.LockUpload(fx.stateDir, fx.account, config.DefaultProfile)
		if lockErr != nil {
			t.Fatalf("upload.lock still held after final summary timeout: %v", lockErr)
		}
		unlock()
	})
}

func TestHistoryUploadJSONStreamWriteErrorAfterInterruptKeepsSignalExit(t *testing.T) {
	t.Run("ENOSPC on interrupted summary preserves context.Canceled", func(t *testing.T) {
		newHistoryFixture(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var w hookWriter
		w.fn = func(p []byte) (int, error) {
			if bytes.Contains(p, []byte(`"type":"summary"`)) {
				return 0, syscall.ENOSPC
			}
			w.mu.Lock()
			n, err := w.buf.Write(p)
			w.mu.Unlock()
			if bytes.Contains(p, []byte(`"type":"session_start"`)) {
				cancel()
			}
			return n, err
		}

		_, err := execWith(t, ctx, &w, "history", "upload", "--json-stream")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled (signal exit code must win over post-interrupt ENOSPC)", err)
		}
	})

	t.Run("ENOSPC on non-interrupted summary returns write error", func(t *testing.T) {
		newHistoryFixture(t)
		var w hookWriter
		w.fn = func(p []byte) (int, error) {
			if bytes.Contains(p, []byte(`"type":"summary"`)) {
				return 0, syscall.ENOSPC
			}
			w.mu.Lock()
			defer w.mu.Unlock()
			return w.buf.Write(p)
		}

		_, err := execWith(t, context.Background(), &w, "history", "upload", "--json-stream")
		if !errors.Is(err, syscall.ENOSPC) {
			t.Fatalf("err = %v, want syscall.ENOSPC", err)
		}
		if errors.Is(err, context.Canceled) {
			t.Errorf("err = %v unexpectedly wraps context.Canceled without interrupt", err)
		}
	})
}

func TestHistoryUploadJSONStreamPreflightKeychainTokens(t *testing.T) {
	t.Run("deleted keychain item with no upload work emits signed_out exit 6", func(t *testing.T) {
		fx := newHistoryFixture(t)
		for _, p := range []string{fx.ccPath, fx.cxPath} {
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
		}
		if err := secret.Delete(fx.cfgDir, "user-credential/"+config.DefaultProfile); err != nil {
			t.Fatalf("secret.Delete: %v", err)
		}
		out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream")
		if code, ok := exitCodeOf(err); !ok || code != ExitSignedOut {
			t.Fatalf("exit = %v, want %d (signed_out)\nstdout:\n%s", err, ExitSignedOut, out)
		}
		lines := streamLines(t, out)
		if got := streamTypes(lines); got != "error" {
			t.Fatalf("lines = %q, want %q\nstdout:\n%s", got, "error", out)
		}
		if code, _ := lastError(t, out); code != "signed_out" {
			t.Errorf("error code = %q, want signed_out", code)
		}
	})

	t.Run("unreadable keychain with no upload work emits failed exit 1", func(t *testing.T) {
		fx := newHistoryFixture(t)
		for _, p := range []string{fx.ccPath, fx.cxPath} {
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
		}
		secret.FailForTest(t, fx.cfgDir)
		out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream")
		if code, ok := exitCodeOf(err); !ok || code != 1 {
			t.Fatalf("exit = %v, want exitWith(1)\nstdout:\n%s", err, out)
		}
		lines := streamLines(t, out)
		if got := streamTypes(lines); got != "error" {
			t.Fatalf("lines = %q, want %q\nstdout:\n%s", got, "error", out)
		}
		if code, _ := lastError(t, out); code != "failed" {
			t.Errorf("error code = %q, want failed", code)
		}
	})

	t.Run("retired sign-in with unreadable keychain still emits signed_out exit 6", func(t *testing.T) {
		fx := newHistoryFixture(t)
		for _, p := range []string{fx.ccPath, fx.cxPath} {
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
		}
		ident, err := auth.LoadIdentity(fx.cfgDir, config.DefaultProfile)
		if err != nil {
			t.Fatalf("LoadIdentity: %v", err)
		}
		secret.FailForTest(t, fx.cfgDir)
		if err := auth.MarkRetired(fx.cfgDir, config.DefaultProfile, ident.SessionID); err != nil {
			t.Fatalf("MarkRetired: %v", err)
		}
		out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream")
		if code, ok := exitCodeOf(err); !ok || code != ExitSignedOut {
			t.Fatalf("exit = %v, want %d (signed_out)\nstdout:\n%s", err, ExitSignedOut, out)
		}
		lines := streamLines(t, out)
		if got := streamTypes(lines); got != "error" {
			t.Fatalf("lines = %q, want %q\nstdout:\n%s", got, "error", out)
		}
		if code, msg := lastError(t, out); code != "signed_out" || !strings.Contains(msg, auth.ErrSignInRetired.Error()) {
			t.Errorf("error = (%q, %q), want (signed_out, containing %q)", code, msg, auth.ErrSignInRetired.Error())
		}
	})
}

func TestHistoryUploadJSONStreamFinalWriteBlockedAfterEarlierTimeout(t *testing.T) {
	// Item 2: After an earlier write times out (s.gaveUp = true), the writer unblocks and
	// accepts the final summary write, and then the final write itself blocks. The final
	// write must time out within its own single cancelGracePeriod deadline and never hang.
	newHistoryFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	firstBlocked := make(chan struct{})
	releaseFirst := make(chan struct{})
	finalBlocked := make(chan struct{})
	releaseFinal := make(chan struct{})
	t.Cleanup(func() { close(releaseFinal) })

	timer1 := make(chan time.Time, 1)
	timer2 := make(chan time.Time, 1)
	timer1Started := make(chan struct{})
	timer2Started := make(chan struct{})
	var afterCalls atomic.Int32

	clockCtx := withStreamAfterCtx(ctx, func(d time.Duration) (<-chan time.Time, func()) {
		if d != cancelGracePeriod {
			t.Errorf("after(%v), want %v", d, cancelGracePeriod)
		}
		switch afterCalls.Add(1) {
		case 1:
			close(timer1Started)
			return timer1, func() {}
		case 2:
			close(timer2Started)
			return timer2, func() {}
		default:
			ch := make(chan time.Time, 1)
			ch <- time.Now()
			return ch, func() {}
		}
	})

	var w hookWriter
	var firstOnce, finalOnce sync.Once
	w.fn = func(p []byte) (int, error) {
		if bytes.Contains(p, []byte(`"type":"session_start"`)) {
			firstOnce.Do(func() {
				close(firstBlocked)
				<-releaseFirst
			})
		}
		if bytes.Contains(p, []byte(`"type":"summary"`)) {
			finalOnce.Do(func() {
				close(finalBlocked)
				<-releaseFinal
			})
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.buf.Write(p)
	}

	go func() {
		<-firstBlocked
		cancel()
		<-timer1Started
		timer1 <- time.Now()
		// Wait until summary starts its own grace timer, then release session_start so the
		// writer accepts summary and blocks inside summary's Write; then fire timer2.
		<-timer2Started
		close(releaseFirst)
		<-finalBlocked
		timer2 <- time.Now()
	}()

	done := make(chan error, 1)
	go func() {
		_, err := execWith(t, clockCtx, &w, "history", "upload", "--json-stream")
		done <- err
	}()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("final write hung past its deadline after earlier timeout")
	}
	if got := afterCalls.Load(); got != 2 {
		t.Errorf("after calls = %d, want 2", got)
	}

	t.Run("ready deadline racing s.reqs never drains timer before blocked final Write", func(t *testing.T) {
		for range 25 {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()

			firstEntered := make(chan struct{})
			releaseFirst := make(chan struct{})
			releaseSecond := make(chan struct{})
			var writes atomic.Int32
			var w hookWriter
			w.fn = func(p []byte) (int, error) {
				if writes.Add(1) == 1 {
					close(firstEntered)
					<-releaseFirst
					return len(p), nil
				}
				<-releaseSecond
				return len(p), nil
			}

			timer1 := make(chan time.Time, 1)
			timer1 <- time.Now()
			timer2 := make(chan time.Time, 1)
			timer2 <- time.Now() // single-tick timer already ready when final write submits
			var calls atomic.Int32
			clockCtx := withStreamAfterCtx(ctx, func(time.Duration) (<-chan time.Time, func()) {
				if calls.Add(1) == 1 {
					return timer1, func() {}
				}
				return timer2, func() {}
			})

			s := newHistoryStream(clockCtx, &w, nil)
			if s.write(map[string]string{"type": "progress"}, false) {
				close(releaseFirst)
				close(releaseSecond)
				s.close()
				t.Fatal("first blocked write unexpectedly succeeded")
			}
			// Release first write right as final write runs so s.reqs and timer2 race,
			// while the second write blocks indefinitely in w.Write.
			close(releaseFirst)
			<-firstEntered

			finDone := make(chan bool, 1)
			go func() {
				finDone <- s.write(map[string]string{"type": "summary"}, true)
			}()
			select {
			case ok := <-finDone:
				if ok {
					close(releaseSecond)
					s.close()
					t.Fatal("blocked final write unexpectedly returned true")
				}
			case <-time.After(2 * time.Second):
				close(releaseSecond)
				s.close()
				t.Fatal("final write hung past single-tick deadline")
			}
			close(releaseSecond)
			s.close()
		}
	})
}

func TestHistoryUploadJSONStreamBlockedStartThenDrainingGetsSummary(t *testing.T) {
	// Item 4: If writing `start` blocks and runs out its 250 ms grace after a signal, the
	// run has already started and must still attempt `summary` in its own 250 ms window.
	newHistoryFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	startBlocked := make(chan struct{})
	releaseStart := make(chan struct{})
	timer1 := make(chan time.Time, 1)
	timer2 := make(chan time.Time, 1)
	timer1Started := make(chan struct{})
	timer2Started := make(chan struct{})
	var afterCalls atomic.Int32

	clockCtx := withStreamAfterCtx(ctx, func(d time.Duration) (<-chan time.Time, func()) {
		if d != cancelGracePeriod {
			t.Errorf("after(%v), want %v", d, cancelGracePeriod)
		}
		switch afterCalls.Add(1) {
		case 1:
			close(timer1Started)
			return timer1, func() {}
		case 2:
			close(timer2Started)
			return timer2, func() {}
		default:
			ch := make(chan time.Time, 1)
			ch <- time.Now()
			return ch, func() {}
		}
	})

	var w hookWriter
	var startOnce sync.Once
	w.fn = func(p []byte) (int, error) {
		if bytes.Contains(p, []byte(`"type":"start"`)) {
			startOnce.Do(func() {
				close(startBlocked)
				<-releaseStart
			})
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.buf.Write(p)
	}

	go func() {
		<-startBlocked
		cancel()
		<-timer1Started
		timer1 <- time.Now()
		// Wait until summary starts its own grace window, then drain the reader.
		<-timer2Started
		close(releaseStart)
	}()

	_, err := execWith(t, clockCtx, &w, "history", "upload", "--json-stream")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled\nstdout:\n%s", err, w.String())
	}
	if got := afterCalls.Load(); got != 2 {
		t.Errorf("after calls = %d, want 2 (blocked start + final summary)", got)
	}
	lines := streamLines(t, w.String())
	if got := streamTypes(lines); got != "start summary" {
		t.Fatalf("lines = %q, want %q\nstdout:\n%s", got, "start summary", w.String())
	}
	assertSummaryInterrupted(t, w.String(), true)
}

func TestHistoryUploadJSONStreamServerKeySignInRetired(t *testing.T) {
	// Item 5: A server-key profile has no user sign-in to lose; 403 SIGN_IN_RETIRED on
	// holdings or ingest must never emit signed_out / exit 6 in --json-stream mode.
	setupServerKey := func(t *testing.T) *historyFixture {
		t.Helper()
		fx := newHistoryFixture(t)
		if err := os.Remove(fx.cxPath); err != nil {
			t.Fatal(err)
		}
		if err := auth.DeleteCredential(fx.cfgDir, config.DefaultProfile); err != nil {
			t.Fatalf("DeleteCredential: %v", err)
		}
		if err := keystore.Set(fx.cfgDir, "team-a", testServerKey, keystore.Hosts{}); err != nil {
			t.Fatalf("keystore.Set: %v", err)
		}
		if err := config.UpdateProfile(fx.cfgDir, config.DefaultProfile, func(p *config.Profile) {
			p.ServerKeySignIn = true
			p.ServerKeyAuthURL = fx.srv.URL
			p.Team = "team-a"
			p.OrganizationID = "org-a"
		}); err != nil {
			t.Fatalf("config.UpdateProfile: %v", err)
		}
		now := time.Now().UTC()
		if _, err := routing.Replace(fx.stateDir, config.DefaultProfile, nil, sendas.NoPersonLane, func(s *routing.State) error {
			s.Teams = []routing.Team{
				{
					EnrollmentID:   "enr-a",
					TeamID:         "team-a",
					OrganizationID: "org-a",
					AuthURL:        fx.srv.URL,
					Policy: config.Policy{
						Mode:               config.ModeRepo,
						Repositories:       []string{"github.com/acme/repo-a"},
						IncludePrompts:     true,
						IncludeToolContent: true,
						OrganizationID:     "org-a",
						TeamID:             "team-a",
						AuthURL:            fx.srv.URL,
						FetchedAt:          now,
					},
				},
			}
			return nil
		}); err != nil {
			t.Fatalf("routing.Replace: %v", err)
		}
		return fx
	}

	const retiredBody = `{"error":{"reason":"SIGN_IN_RETIRED","message":"sign-in retired"}}`

	t.Run("holdings 403 SIGN_IN_RETIRED reports team_blocked exit 1 not signed_out", func(t *testing.T) {
		fx := setupServerKey(t)
		fx.answer(func(f *historyFixture) {
			f.holdingsStatus = map[string]int{"": http.StatusForbidden, "team-a": http.StatusForbidden}
			f.holdingsBody = map[string]string{"": retiredBody, "team-a": retiredBody}
		})
		out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream")
		if code, ok := exitCodeOf(err); !ok || code != 1 {
			t.Fatalf("exit = %v, want exitWith(1) (never signed_out/6)\nstdout:\n%s", err, out)
		}
		lines := streamLines(t, out)
		const want = "start discover holdings team_blocked plan summary"
		if got := streamTypes(lines); got != want {
			t.Fatalf("lines = %q, want %q\nstdout:\n%s", got, want, out)
		}
		if b := lines[3]; b["team_id"] != "team-a" || b["phase"] != "plan" || b["reason_code"] != "holdings_check_failed" || b["skipped"] != float64(1) {
			t.Errorf("team_blocked = %v, want team-a plan/holdings_check_failed/skipped=1", b)
		}
	})

	t.Run("ingest 403 SIGN_IN_RETIRED reports team_blocked exit 1 not signed_out", func(t *testing.T) {
		fx := setupServerKey(t)
		fx.answer(func(f *historyFixture) {
			f.holdingsStatus = map[string]int{"": http.StatusOK}
			f.holdingsBody = map[string]string{"": `{"project_id":"team-a","sessions":[],"pagination":{"page":1,"per_page":200,"total":0,"total_pages":1}}`}
			f.logsStatus = map[string]int{"": http.StatusForbidden, "team-a": http.StatusForbidden}
			f.logsBody = map[string]string{"": retiredBody, "team-a": retiredBody}
		})
		out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream")
		if code, ok := exitCodeOf(err); !ok || code != 1 {
			t.Fatalf("exit = %v, want exitWith(1) (never signed_out/6)\nstdout:\n%s", err, out)
		}
		lines := streamLines(t, out)
		const want = "start discover holdings plan session_start team_blocked summary"
		if got := streamTypes(lines); got != want {
			t.Fatalf("lines = %q, want %q\nstdout:\n%s", got, want, out)
		}
		if b := lines[5]; b["team_id"] != "team-a" || b["phase"] != "upload" || b["reason_code"] != "send_failed" || b["skipped"] != float64(1) {
			t.Errorf("team_blocked = %v, want team-a upload/send_failed/skipped=1", b)
		}
	})
}
