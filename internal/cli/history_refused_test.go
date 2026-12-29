package cli

import (
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/history"
	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
)

func supervisedPass(t *testing.T, fx *historyFixture) int {
	t.Helper()
	job, found, err := backfillmeta.LoadJob(fx.stateDir, fx.account, "default")
	if err != nil || !found {
		t.Fatalf("no job: %v", err)
	}
	if err := backfillmeta.SetWait(fx.stateDir, job, "", time.Time{}); err != nil {
		t.Fatal(err)
	}
	_, _, err = termaRun{}.exec(t, "history", "upload", "--background", "--supervised", "--expect-account", fx.account, "--job-gen", "1")
	if err == nil {
		return 0
	}
	code, _ := exitCodeOf(err)
	return code
}

func queueHistory(t *testing.T) {
	t.Helper()
	if _, _, err := (termaRun{}).exec(t, "history", "upload", "--background"); err != nil {
		t.Fatal(err)
	}
}

func refusing(fx *historyFixture, status int, refuses func(path string) bool) *atomic.Bool {
	var on atomic.Bool
	on.Store(true)
	serve := fx.srv.Config.Handler
	fx.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/historical/status":
			http.NotFound(w, r)
		case on.Load() && refuses(r.URL.Path):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":{"code":"DENIED","message":"not now"}}`))
		default:
			serve.ServeHTTP(w, r)
		}
	})
	return &on
}

func TestARefusedHistoryUploadIsTriedAgainEveryHourUntilItIsAccepted(t *testing.T) {
	ingest := func(path string) bool { return strings.HasSuffix(path, "/logs") || strings.HasSuffix(path, "/traces") }
	holdings := func(path string) bool { return strings.HasPrefix(path, "/v1/ai/sessions") }
	for name, tc := range map[string]struct {
		status  int
		refuses func(string) bool
	}{
		"upload 403":   {http.StatusForbidden, ingest},
		"upload 404":   {http.StatusNotFound, ingest},
		"upload 405":   {http.StatusMethodNotAllowed, ingest},
		"holdings 403": {http.StatusForbidden, holdings},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newHistoryFixture(t)
			noBackfillRelay(t)
			on := refusing(fx, tc.status, tc.refuses)
			queueHistory(t)
			if code := supervisedPass(t, fx); code != ExitRetryDeferred {
				t.Errorf("refused, the worker exited %d, want %d", code, ExitRetryDeferred)
			}
			st, err := testApp.historyBackfillStatus(t.Context())
			if wait := time.Until(st.NextAttemptAt); err != nil || !st.Queued || wait < 50*time.Minute || wait > 70*time.Minute || !strings.Contains(st.LastError, "not now") {
				t.Errorf("status = %+v (%v), want another try in an hour", st, err)
			}
			for _, command := range []string{"status", "doctor"} {
				if out, _ := runTerma(t, command); !strings.Contains(out, "history") || !strings.Contains(out, "not now") {
					t.Errorf("%s does not show the refused history upload:\n%s", command, out)
				}
			}
			on.Store(false)
			if code := supervisedPass(t, fx); code != 0 {
				t.Errorf("accepted again, the worker exited %d", code)
			}
			if n := fx.receivedBy("project-a") + fx.receivedBy("project-b"); n != 2 {
				t.Errorf("%d of 2 sessions arrived", n)
			}
			for _, command := range []string{"status", "doctor"} {
				if out, _ := runTerma(t, command); strings.Contains(out, "not now") || strings.Contains(strings.ToLower(out), "history upload") {
					t.Errorf("%s still shows a refused upload:\n%s", command, out)
				}
			}
		})
	}
}

func TestARefusedHistoryUploadStopsAfterAWeekAndSaysSo(t *testing.T) {
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	refusing(fx, http.StatusForbidden, func(path string) bool { return strings.HasSuffix(path, "/logs") || strings.HasSuffix(path, "/traces") })
	queueHistory(t)
	supervisedPass(t, fx)
	refusedForAWeek(t, fx)
	supervisedPass(t, fx)
	got, err := testApp.historyBackfillStatus(t.Context())
	if err != nil || got.Queued || got.State != backfillmeta.StateCompleteWithIssues {
		t.Fatalf("status = %+v (%v), want a stopped upload", got, err)
	}
	for _, command := range []string{"status", "doctor"} {
		if out, _ := runTerma(t, command); !strings.Contains(out, "not now") || !strings.Contains(out, "the same `terma history upload` command") {
			t.Errorf("%s does not show the stopped upload and its way on:\n%s", command, out)
		}
	}
}

func editHistoryStatus(t *testing.T, fx *historyFixture, edit func(st *backfillmeta.Status)) {
	t.Helper()
	store, err := history.OpenStoreForUpload(fx.stateDir, fx.account, "default")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	st, _, err := store.ReadBackfillStatus(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	edit(&st)
	if err := store.WriteBackfillStatus(t.Context(), st); err != nil {
		t.Fatal(err)
	}
}

func refusedForAWeek(t *testing.T, fx *historyFixture) {
	t.Helper()
	editHistoryStatus(t, fx, func(st *backfillmeta.Status) {
		st.DeferredFingerprint = backfillmeta.RefusedFingerprint(time.Now().Add(-7*24*time.Hour - time.Minute))
	})
}

func oneProjectRefused(t *testing.T) *historyFixture {
	t.Helper()
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	fx.holdingsStatus = map[string]int{"project-a": http.StatusForbidden}
	fx.holdingsBody = map[string]string{"project-a": `{"error":{"code":"DENIED","message":"not now"}}`}
	return fx
}

func backgroundStatus(t *testing.T) historyBackfillStatus {
	t.Helper()
	st, err := testApp.historyBackfillStatus(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func modified(t *testing.T, path string, at time.Time) {
	t.Helper()
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func TestARefusedProjectDoesNotStopTheUploadOfAnother(t *testing.T) {
	fx := oneProjectRefused(t)
	modified(t, fx.cxPath, time.Now())
	queueHistory(t)
	supervisedPass(t, fx)
	refusedForAWeek(t, fx)
	supervisedPass(t, fx)
	if st := backgroundStatus(t); !st.Queued || !strings.Contains(st.LastError, "not now") {
		t.Fatalf("status = %+v, want the job kept for the active session, and the refusal named", st)
	}
	modified(t, fx.cxPath, time.Now().Add(-3*time.Hour))
	supervisedPass(t, fx)
	if n := fx.receivedBy("project-b"); n != 1 {
		t.Errorf("%d of 1 sessions of the other project arrived", n)
	}
	if st := backgroundStatus(t); st.Queued || st.State != backfillmeta.StateCompleteWithIssues || !strings.Contains(st.LastError, "not now") {
		t.Errorf("status = %+v, want a stopped upload that names the refusal", st)
	}
}

func TestTheWeekOfRefusalsIsNotMovedByAnotherProject(t *testing.T) {
	fx := oneProjectRefused(t)
	modified(t, fx.cxPath, time.Now())
	queueHistory(t)
	supervisedPass(t, fx)
	refusedForAWeek(t, fx)
	modified(t, fx.cxPath, time.Now().Add(-3*time.Hour))
	supervisedPass(t, fx)
	if n := fx.receivedBy("project-b"); n != 1 {
		t.Fatalf("%d of 1 sessions of the other project arrived", n)
	}
	if st := backgroundStatus(t); st.Queued || st.State != backfillmeta.StateCompleteWithIssues {
		t.Errorf("status = %+v, want the week over although another project's session arrived", st)
	}
}

func TestARefusalIsTriedAgainInAnHourWhateverTheActiveWindow(t *testing.T) {
	fx := oneProjectRefused(t)
	if _, _, err := (termaRun{}).exec(t, "history", "upload", "--background", "--active-window", "3h"); err != nil {
		t.Fatal(err)
	}
	supervisedPass(t, fx)
	if wait := time.Until(backgroundStatus(t).NextAttemptAt); wait < 50*time.Minute || wait > 70*time.Minute {
		t.Errorf("tried again in %s, want an hour", wait)
	}
}

func TestARefusalThatEndedIsForgottenWhileASessionIsActive(t *testing.T) {
	fx := oneProjectRefused(t)
	modified(t, fx.cxPath, time.Now())
	queueHistory(t)
	supervisedPass(t, fx)
	if testApp.refusedHistory(t.Context()) == nil {
		t.Fatal("the refusal is not shown")
	}
	fx.mu.Lock()
	fx.holdingsStatus = nil
	fx.mu.Unlock()
	supervisedPass(t, fx)
	if n := fx.receivedBy("project-a"); n != 1 {
		t.Fatalf("%d of 1 sessions arrived", n)
	}
	if st, h := backgroundStatus(t), testApp.refusedHistory(t.Context()); !st.Queued || h != nil {
		t.Errorf("status = %+v, refusal shown = %+v; want the job waiting for the active session only", st, h)
	}
}

func TestARefusalBesideOtherWorkKeepsItsWeekAndTheJob(t *testing.T) {
	refused := history.ProjectIssue{ProjectLabel: "a", Reason: "not now", Refused: true}
	busy := history.ProjectIssue{ProjectLabel: "b", Reason: "HTTP 503", Retryable: true}
	unreadable := map[string]int{history.SkipUnreadable: 1}

	first := decideSupervisedOutcome(history.Summary{ProjectIssues: []history.ProjectIssue{busy, refused}}, nil, false, backfillmeta.Status{}, false, 1)
	if _, ok := (backfillmeta.Status{DeferredFingerprint: first.fingerprint}).RefusedSince(); !ok || first.state != backfillmeta.StateRetryBackoff {
		t.Errorf("a refusal beside a busy project = %+v, want its week started and an early retry", first)
	}

	over := backfillmeta.RefusedFingerprint(time.Now().Add(-refusedFor - time.Minute))
	sum := history.Summary{ProjectIssues: []history.ProjectIssue{refused}, SkippedSessions: unreadable}
	prev := backfillmeta.Status{Generation: 1, DeferredFingerprint: over}
	for pass := 1; pass <= deferredConvergePasses; pass++ {
		got := decideSupervisedOutcome(sum, nil, false, prev, true, 1)
		if got.idle != (pass == deferredConvergePasses) || got.fingerprint != over || got.lastError != "a: not now" {
			t.Errorf("pass %d with an unreadable session after the week = %+v", pass, got)
		}
		prev.DeferredFingerprint, prev.DeferredPasses = got.fingerprint, got.passes
	}
}
