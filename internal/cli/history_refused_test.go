package cli

import (
	"maps"
	"net/http"
	"os"
	"strconv"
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
	_, _, err = termaRun{}.exec(t, "history", "upload", "--background", "--supervised", "--expect-account", fx.account, "--job-gen", strconv.FormatUint(job.Generation, 10))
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

func currentJob(t *testing.T, fx *historyFixture) backfillmeta.Job {
	t.Helper()
	job, found, err := backfillmeta.LoadJob(fx.stateDir, fx.account, "default")
	if err != nil || !found {
		t.Fatalf("no job: %v", err)
	}
	return job
}

func ageRefusals(t *testing.T, fx *historyFixture, by time.Duration) {
	t.Helper()
	job := currentJob(t, fx)
	if len(job.Refused) == 0 {
		t.Fatal("no refusal is on record")
	}
	for key, r := range job.Refused {
		r.Since = r.Since.Add(-by)
		job.Refused[key] = r
	}
	if err := backfillmeta.SetRefused(fx.stateDir, job, job.Refused); err != nil {
		t.Fatal(err)
	}
}

func projectAnswers(fx *historyFixture, answers map[string]int) {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	fx.holdingsStatus, fx.holdingsBody = answers, map[string]string{}
	for project := range answers {
		fx.holdingsBody[project] = `{"error":{"code":"DENIED","message":"not now"}}`
	}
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

func TestARefusedHistoryUploadStopsAfterAWeekAndSaysHowToGoOn(t *testing.T) {
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	projectAnswers(fx, map[string]int{"project-a": http.StatusForbidden, "project-b": http.StatusForbidden})
	if _, _, err := (termaRun{}).exec(t, "history", "upload", "--background", "--since", "30d", "--active-window", "2h"); err != nil {
		t.Fatal(err)
	}
	supervisedPass(t, fx)
	ageRefusals(t, fx, refusedFor-time.Minute)
	supervisedPass(t, fx)
	if st := backgroundStatus(t); !st.Queued {
		t.Fatalf("status = %+v, want another try before the week is over", st)
	}
	ageRefusals(t, fx, 2*time.Minute)
	supervisedPass(t, fx)
	if st := backgroundStatus(t); st.Queued || st.State != backfillmeta.StateCompleteWithIssues {
		t.Fatalf("status = %+v, want a stopped upload", st)
	}
	again := "terma history upload --background --since " + currentJob(t, fx).DesiredSince + " --active-window 2h"
	for _, command := range [][]string{{"status"}, {"doctor"}, {"history", "status"}} {
		if out, _ := runTerma(t, command...); !strings.Contains(out, "not now") || !strings.Contains(out, "stopped after a week") || !strings.Contains(out, again) {
			t.Errorf("%v does not show the stopped upload and `%s`:\n%s", command, again, out)
		}
	}
	projectAnswers(fx, nil)
	if _, _, err := (termaRun{}).exec(t, strings.Fields(again)[1:]...); err != nil {
		t.Fatal(err)
	}
	if h := testApp.refusedHistory(); h != nil {
		t.Errorf("a new upload still shows %+v", h)
	}
}

func TestEachRefusedProjectHasItsOwnWeek(t *testing.T) {
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	projectAnswers(fx, map[string]int{"project-a": http.StatusForbidden})
	modified(t, fx.cxPath, time.Now())
	queueHistory(t)
	supervisedPass(t, fx)
	ageRefusals(t, fx, refusedFor+time.Minute)
	projectAnswers(fx, map[string]int{"project-b": http.StatusForbidden})
	modified(t, fx.cxPath, time.Now().Add(-3*time.Hour))
	if code := supervisedPass(t, fx); code != ExitRetryDeferred {
		t.Errorf("the second project's first refusal made the worker exit %d, want %d", code, ExitRetryDeferred)
	}
	if n := fx.receivedBy("project-a"); n != 1 {
		t.Errorf("%d of 1 sessions of the project that accepts again arrived", n)
	}
	if st, h := backgroundStatus(t), testApp.refusedHistory(); !st.Queued || h == nil || h.Stopped || h.Others != 0 {
		t.Errorf("status = %+v, refusal = %+v; want only the second project, tried for its own week", st, h)
	}
}

func TestARefusedProjectDoesNotStopTheUploadOfAnother(t *testing.T) {
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	projectAnswers(fx, map[string]int{"project-a": http.StatusForbidden})
	modified(t, fx.cxPath, time.Now())
	queueHistory(t)
	supervisedPass(t, fx)
	ageRefusals(t, fx, refusedFor+time.Minute)
	supervisedPass(t, fx)
	if st, h := backgroundStatus(t), testApp.refusedHistory(); !st.Queued || h == nil || !h.Stopped {
		t.Fatalf("status = %+v, refusal = %+v; want the job kept for the active session, and the refusal named", st, h)
	}
	modified(t, fx.cxPath, time.Now().Add(-3*time.Hour))
	supervisedPass(t, fx)
	if n := fx.receivedBy("project-b"); n != 1 {
		t.Errorf("%d of 1 sessions of the other project arrived", n)
	}
	if st := backgroundStatus(t); st.Queued || st.State != backfillmeta.StateCompleteWithIssues {
		t.Errorf("status = %+v, want a stopped upload", st)
	}
}

func TestARefusalIsShownBesideAProjectThatFails(t *testing.T) {
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	projectAnswers(fx, map[string]int{"project-a": http.StatusForbidden, "project-b": http.StatusInternalServerError})
	queueHistory(t)
	if code := supervisedPass(t, fx); code != ExitIncomplete {
		t.Errorf("the worker exited %d, want %d so the failing project keeps its early retry", code, ExitIncomplete)
	}
	since := currentJob(t, fx).Refused
	for _, command := range []string{"status", "doctor"} {
		if out, _ := runTerma(t, command); !strings.Contains(out, "will retry") || !strings.Contains(out, "project-a") && !strings.Contains(out, "not now") {
			t.Errorf("%s does not show the refused project:\n%s", command, out)
		}
	}
	projectAnswers(fx, map[string]int{"project-a": http.StatusInternalServerError, "project-b": http.StatusInternalServerError})
	supervisedPass(t, fx)
	if got := currentJob(t, fx).Refused; len(got) != 1 || !maps.Equal(got, since) {
		t.Errorf("refusals = %+v, want %+v kept while the project's answer is unknown", got, since)
	}
}

func TestARefusalIsTriedAgainInAnHourWhateverTheActiveWindow(t *testing.T) {
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	projectAnswers(fx, map[string]int{"project-a": http.StatusForbidden})
	if _, _, err := (termaRun{}).exec(t, "history", "upload", "--background", "--active-window", "3h"); err != nil {
		t.Fatal(err)
	}
	supervisedPass(t, fx)
	if wait := time.Until(backgroundStatus(t).NextAttemptAt); wait < 50*time.Minute || wait > 70*time.Minute {
		t.Errorf("tried again in %s, want an hour", wait)
	}
}

func TestARefusalThatEndedIsForgottenWhileASessionIsActive(t *testing.T) {
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	projectAnswers(fx, map[string]int{"project-a": http.StatusForbidden})
	modified(t, fx.cxPath, time.Now())
	queueHistory(t)
	supervisedPass(t, fx)
	if testApp.refusedHistory() == nil {
		t.Fatal("the refusal is not shown")
	}
	projectAnswers(fx, nil)
	supervisedPass(t, fx)
	if n := fx.receivedBy("project-a"); n != 1 {
		t.Fatalf("%d of 1 sessions arrived", n)
	}
	if st, h := backgroundStatus(t), testApp.refusedHistory(); !st.Queued || h != nil {
		t.Errorf("status = %+v, refusal shown = %+v; want the job waiting for the active session only", st, h)
	}
}

func TestAPauseStartsANewWeekOfRetries(t *testing.T) {
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	projectAnswers(fx, map[string]int{"project-a": http.StatusForbidden})
	queueHistory(t)
	supervisedPass(t, fx)
	for _, command := range []string{"pause", "resume"} {
		if _, _, err := (termaRun{}).exec(t, "history", command); err != nil {
			t.Fatal(err)
		}
		if got := currentJob(t, fx).Refused; len(got) != 0 {
			t.Errorf("after %s the refusals are %+v, want none", command, got)
		}
	}
}

func TestRefusalsOutliveAPassThatDidNotFinish(t *testing.T) {
	week := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	before := map[string]backfillmeta.Refusal{"a": {Since: week, Reason: "a: old"}}
	refused := func(id string) history.ProjectIssue {
		return history.ProjectIssue{EnrollmentID: id, ProjectLabel: id, Reason: "new", Refused: true}
	}
	busy := history.ProjectIssue{EnrollmentID: "a", ProjectLabel: "a", Reason: "HTTP 503", Retryable: true}
	now := week.Add(time.Hour)
	for name, tc := range map[string]struct {
		issues   []history.ProjectIssue
		complete bool
		want     map[string]backfillmeta.Refusal
	}{
		"refused again":              {[]history.ProjectIssue{refused("a")}, true, map[string]backfillmeta.Refusal{"a": {Since: week, Reason: "a: new"}}},
		"accepted":                   {nil, true, map[string]backfillmeta.Refusal{}},
		"stopped early":              {nil, false, before},
		"stopped after another one":  {[]history.ProjectIssue{refused("b")}, false, map[string]backfillmeta.Refusal{"a": before["a"], "b": {Since: now, Reason: "b: new"}}},
		"no answer from the project": {[]history.ProjectIssue{busy}, true, before},
	} {
		if got := refusals(before, tc.issues, tc.complete, now); !maps.Equal(got, tc.want) {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
}
