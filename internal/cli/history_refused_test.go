package cli

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/doctor"
	"github.com/miradorlabs/terma-cli/internal/history"
	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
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
	code, ok := exitCodeOf(err)
	if !ok {
		t.Fatal(err)
	}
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
		flags   []string
	}{
		"upload 403":   {http.StatusForbidden, ingest, nil},
		"upload 404":   {http.StatusNotFound, ingest, nil},
		"upload 405":   {http.StatusMethodNotAllowed, ingest, nil},
		"holdings 403": {http.StatusForbidden, holdings, nil},
		"holdings 404": {http.StatusNotFound, holdings, nil},
		"holdings 405": {http.StatusMethodNotAllowed, holdings, nil},
		"both agents":  {http.StatusForbidden, ingest, []string{"--harness", "claude,codex"}},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newHistoryFixture(t)
			noBackfillRelay(t)
			on := refusing(fx, tc.status, tc.refuses)
			var finished atomic.Int32
			captureNotices(t, fx, func(_ string, n uploadNotice) int {
				if n.Kind == "finished" {
					finished.Add(1)
				}
				if tc.status == http.StatusNotFound {
					return http.StatusNotFound
				}
				return http.StatusNoContent
			})
			if _, _, err := (termaRun{}).exec(t, append([]string{"history", "upload", "--background"}, tc.flags...)...); err != nil {
				t.Fatal(err)
			}
			if code := supervisedPass(t, fx); code != ExitRetryDeferred {
				t.Errorf("refused, the worker exited %d, want %d", code, ExitRetryDeferred)
			}
			if _, _, err := (termaRun{}).exec(t, "history", "upload"); err == nil {
				t.Error("a refused foreground upload succeeded")
			}
			if n := finished.Load(); n != 0 {
				t.Errorf("%d projects were told that a refused upload finished", n)
			}
			st, err := testApp.historyBackfillStatus(t.Context())
			if wait := time.Until(st.NextAttemptAt); err != nil || !st.Queued || wait < 50*time.Minute || wait > 70*time.Minute || !strings.Contains(st.LastError, "not now") {
				t.Errorf("status = %+v (%v), want another try in an hour", st, err)
			}
			at := st.NextAttemptAt.Local().Format(time.Kitchen)
			for _, args := range [][]string{{"status"}, {"doctor"}, {"history", "status"}} {
				if out, _ := runTerma(t, args...); !strings.Contains(out, "not now") || !strings.Contains(out, at) {
					t.Errorf("%v does not show the refused history upload and its next try at %s:\n%s", args, at, out)
				}
			}
			on.Store(false)
			if code := supervisedPass(t, fx); code != 0 {
				t.Errorf("accepted again, the worker exited %d", code)
			}
			if n := finished.Load(); n != 2 {
				t.Errorf("%d of 2 projects were told that the upload finished", n)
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

func TestASignInThatCannotBeRenewedIsNotAProjectsRefusal(t *testing.T) {
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	queueHistory(t)
	cred := storedSession(&fakeAuth{srv: fx.srv})
	cred.ExpiresAt = time.Now().Add(-time.Hour)
	if err := saveSignIn(fx.cfgDir, cred); err != nil {
		t.Fatal(err)
	}
	var asked atomic.Bool
	serve := fx.srv.Config.Handler
	fx.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/auth/user/token" {
			serve.ServeHTTP(w, r)
			return
		}
		asked.Store(true)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"DENIED","message":"not now"}}`))
	})
	supervisedPass(t, fx)
	if got := currentJob(t, fx).Refused; !asked.Load() || !got.Since.IsZero() {
		t.Errorf("renewal asked = %v, refusals = %+v; want no project blamed", asked.Load(), got)
	}
}

func TestARequestTheServerCallsInvalidIsNotRetriedForAWeek(t *testing.T) {
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	projectAnswers(fx, map[string]int{"project-a": http.StatusBadRequest, "project-b": http.StatusBadRequest})
	queueHistory(t)
	supervisedPass(t, fx)
	if st := backgroundStatus(t); st.Queued || st.State != backfillmeta.StateCompleteWithIssues || !currentJob(t, fx).Refused.Since.IsZero() {
		t.Errorf("status = %+v, want it ended with issues as before", st)
	}
}

func TestAnUploadFromAnotherHomeEndsWhateverWasRefused(t *testing.T) {
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	projectAnswers(fx, map[string]int{"project-a": http.StatusForbidden})
	queueHistory(t)
	supervisedPass(t, fx)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	supervisedPass(t, fx)
	if st, h := backgroundStatus(t), refusedNow(t); st.Queued || h != nil {
		t.Errorf("status = %+v, refusal = %+v; want the job ended until a new upload is asked for", st, h)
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
	if refusedNow(t) == nil {
		t.Fatal("the refusal is not shown")
	}
	projectAnswers(fx, nil)
	supervisedPass(t, fx)
	if n := fx.receivedBy("project-a"); n != 1 {
		t.Fatalf("%d of 1 sessions arrived", n)
	}
	if st, h := backgroundStatus(t), refusedNow(t); !st.Queued || h != nil {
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
		if got := currentJob(t, fx).Refused; !got.Since.IsZero() || got.Reason != "" {
			t.Errorf("after %s the refusals are %+v, want none", command, got)
		}
	}
}

func ageRefusal(t *testing.T, fx *historyFixture, by time.Duration) {
	t.Helper()
	job := currentJob(t, fx)
	if job.Refused.Since.IsZero() {
		t.Fatal("no refusal is on record")
	}
	job.Refused.Since = job.Refused.Since.Add(-by)
	if err := backfillmeta.SetRefused(fx.stateDir, job, job.Refused, false); err != nil {
		t.Fatal(err)
	}
}

func TestARefusedHistoryUploadPausesAfterAWeekAndSaysHowToGoOn(t *testing.T) {
	for _, again := range []string{"resume", "upload --background"} {
		t.Run(again, func(t *testing.T) {
			fx := newHistoryFixture(t)
			noBackfillRelay(t)
			projectAnswers(fx, map[string]int{"project-a": http.StatusForbidden})
			queueHistory(t)
			supervisedPass(t, fx)
			ageRefusal(t, fx, refusedFor-time.Minute)
			supervisedPass(t, fx)
			if st := backgroundStatus(t); st.State != backfillmeta.StateDeferredRetry {
				t.Fatalf("status = %+v, want another try before the week is over", st)
			}
			ageRefusal(t, fx, 2*time.Minute)
			supervisedPass(t, fx)
			if st := backgroundStatus(t); st.State != backfillmeta.StatePaused {
				t.Fatalf("status = %+v, want a paused upload", st)
			}
			for _, command := range [][]string{{"status"}, {"doctor"}, {"history", "status"}} {
				if out, _ := runTerma(t, command...); !strings.Contains(out, "not now") || !strings.Contains(out, "paused after a week") || !strings.Contains(out, "resume --profile default`") {
					t.Errorf("%v does not show the paused upload and how to go on:\n%s", command, out)
				}
			}
			projectAnswers(fx, nil)
			if _, _, err := (termaRun{}).exec(t, append([]string{"history"}, strings.Fields(again)...)...); err != nil {
				t.Fatal(err)
			}
			if h := refusedNow(t); h != nil {
				t.Errorf("after %s the refusal is still shown: %+v", again, h)
			}
			supervisedPass(t, fx)
			if n := fx.receivedBy("project-a") + fx.receivedBy("project-b"); n != 2 {
				t.Errorf("%d of 2 sessions arrived", n)
			}
			if st := backgroundStatus(t); again == "resume" && st.SessionsDone != 2 {
				t.Errorf("status = %+v, want both sessions counted", st)
			}
		})
	}
}

func TestARefusalKeepsTheRetriesOfAnUnreadableSession(t *testing.T) {
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	if _, _, err := (termaRun{}).exec(t, "history", "upload", "--background", "--active-window", "3h"); err != nil {
		t.Fatal(err)
	}
	job := currentJob(t, fx)
	store, err := history.OpenStoreForUpload(fx.stateDir, fx.account, "default")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	sum := history.Summary{
		SkippedSessions: map[string]int{history.SkipUnreadable: 1},
		ProjectIssues:   []history.ProjectIssue{{ProjectLabel: "a", Reason: "not now", RefusedAt: time.Now()}},
	}
	pass := func() backfillmeta.Job {
		s := &supervisedRun{app: testApp, job: job, account: job.Account, profile: job.Profile}
		if err := backfillmeta.SetWait(fx.stateDir, job, "", time.Time{}); err != nil {
			t.Fatal(err)
		}
		if err := s.finish(t.Context(), store, sum, nil); err != nil {
			t.Fatal(err)
		}
		job = currentJob(t, fx)
		return job
	}
	for n := 1; n < deferredConvergePasses; n++ {
		if wait := time.Until(pass().NextAttemptAt); wait < 170*time.Minute {
			t.Errorf("pass %d: tried again in %s, want the usual 3 hours for the unreadable session", n, wait)
		}
	}
	if wait := time.Until(pass().NextAttemptAt); wait < 50*time.Minute || wait > 70*time.Minute {
		t.Errorf("tried again in %s once only the refusal is left, want an hour", wait)
	}
}

func refusedNow(t *testing.T) *doctor.History {
	t.Helper()
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	return testApp.refusedHistory(cfg)
}

func TestARefusedProjectDoesNotStopTheUploadOfAnother(t *testing.T) {
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	projectAnswers(fx, map[string]int{"project-a": http.StatusForbidden})
	modified(t, fx.cxPath, time.Now())
	queueHistory(t)
	supervisedPass(t, fx)
	ageRefusal(t, fx, refusedFor+time.Minute)
	supervisedPass(t, fx)
	if st := backgroundStatus(t); st.State != backfillmeta.StateDeferredRetry {
		t.Fatalf("status = %+v, want the job kept for the active session", st)
	}
	modified(t, fx.cxPath, time.Now().Add(-3*time.Hour))
	supervisedPass(t, fx)
	if n := fx.receivedBy("project-b"); n != 1 {
		t.Errorf("%d of 1 sessions of the other project arrived", n)
	}
	if st := backgroundStatus(t); st.State != backfillmeta.StatePaused {
		t.Errorf("status = %+v, want a paused upload", st)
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
	for _, command := range []string{"status", "doctor"} {
		if out, _ := runTerma(t, command); !strings.Contains(out, "will retry") || !strings.Contains(out, "not now") {
			t.Errorf("%s does not show the refused project:\n%s", command, out)
		}
	}

	projectAnswers(fx, map[string]int{"project-b": http.StatusInternalServerError})
	supervisedPass(t, fx)
	if fx.receivedBy("project-a") != 1 {
		t.Fatal("the recovered project got no session")
	}
	for _, command := range []string{"status", "doctor"} {
		if out, _ := runTerma(t, command); strings.Contains(out, "not now") {
			t.Errorf("%s still shows a refusal by a project that took its history:\n%s", command, out)
		}
	}
}

func TestARefusedPartOfTheHistoryDoesNotKeepAFullUploadOpen(t *testing.T) {
	for _, part := range [][]string{{"--since", "87600h"}, {"--harness", "claude"}} {
		t.Run(part[0], func(t *testing.T) { refusedPart(t, part) })
	}
}

func refusedPart(t *testing.T, part []string) {
	t.Helper()
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	refusing(fx, http.StatusForbidden, func(path string) bool { return strings.HasSuffix(path, "/logs") || strings.HasSuffix(path, "/traces") })
	var finished atomic.Int32
	captureNotices(t, fx, func(_ string, n uploadNotice) int {
		if n.Kind == "finished" {
			finished.Add(1)
		}
		return http.StatusNoContent
	})
	if _, _, err := (termaRun{}).exec(t, append([]string{"history", "upload", "--background"}, part...)...); err != nil {
		t.Fatal(err)
	}
	supervisedPass(t, fx)
	if currentJob(t, fx).Refused.Since.IsZero() {
		t.Fatal("the background upload was not refused")
	}
	if n := finished.Load(); n != 0 {
		t.Errorf("a part of the history told %d projects that it finished", n)
	}
	_, _, _ = termaRun{}.exec(t, "history", "upload")
	if n := finished.Load(); n != 2 {
		t.Errorf("%d of 2 projects were told that the full upload ended", n)
	}
}

func TestTheStatusLeavesOutAnUploadOfAnotherSetup(t *testing.T) {
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	refusing(fx, http.StatusForbidden, func(path string) bool { return strings.HasSuffix(path, "/logs") || strings.HasSuffix(path, "/traces") })
	queueHistory(t)
	supervisedPass(t, fx)
	if _, err := backfillmeta.UpdateJob(fx.stateDir, fx.account, "default", func(j *backfillmeta.Job, _ bool) error {
		j.Environment = "another"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if out, _ := runTerma(t, "history", "status"); strings.Contains(out, "not now") || strings.Contains(out, "resume") || !strings.Contains(out, "No background upload") {
		t.Errorf("history status shows an upload the relay will not run:\n%s", out)
	}
}

func TestAnotherSetupDoesNotShowTheRefusal(t *testing.T) {
	cfg := &config.Config{Environment: "dev", ServerKeySignIn: true, Project: "project-a", ServerKeyAuthURL: "https://one.invalid"}
	for name, change := range map[string]func(*backfillmeta.Job){
		"":                    func(*backfillmeta.Job) {},
		"another project":     func(j *backfillmeta.Job) { j.ServerKeyProject = "project-b" },
		"another auth host":   func(j *backfillmeta.Job) { j.ServerKeyAuthURL = "https://two.invalid" },
		"another environment": func(j *backfillmeta.Job) { j.Environment = "prod" },
		"a person's sign-in":  func(j *backfillmeta.Job) { j.ServerKey = false },
	} {
		job := backfillmeta.Job{Environment: "dev", ServerKey: true, ServerKeyProject: "project-a", ServerKeyAuthURL: "https://one.invalid"}
		change(&job)
		if got := jobSetupChanged(job, cfg, sendas.NoPersonLane); got != (name != "") {
			t.Errorf("%q: setup changed = %v", name, got)
		}
	}
}

func TestAnUploadOfAllAgentsStillFinishesOnceAnotherHasHistory(t *testing.T) {
	for _, way := range []string{"retry", "resume", "queued again", "unreadable", "manual upload"} {
		t.Run(way, func(t *testing.T) {
			fx := newHistoryFixture(t)
			noBackfillRelay(t)
			on := refusing(fx, http.StatusForbidden, func(path string) bool { return strings.HasSuffix(path, "/logs") || strings.HasSuffix(path, "/traces") })
			var finished atomic.Int32
			captureNotices(t, fx, func(_ string, n uploadNotice) int {
				if n.Kind == "finished" {
					finished.Add(1)
				}
				return http.StatusNoContent
			})
			later := fx.cxPath + ".later"
			if err := os.Rename(fx.cxPath, later); err != nil {
				t.Fatal(err)
			}
			if _, _, err := (termaRun{}).exec(t, "history", "upload", "--background", "--harness", "claude"); err != nil {
				t.Fatal(err)
			}
			supervisedPass(t, fx)
			if !currentJob(t, fx).Refused.Whole {
				t.Fatal("not refused as an upload of the whole history")
			}
			if err := os.Rename(later, fx.cxPath); err != nil {
				t.Fatal(err)
			}
			if way == "unreadable" {
				if runtime.GOOS == "windows" {
					t.Skip("no unreadable folders here")
				}
				dir := filepath.Dir(filepath.Dir(fx.ccPath))
				if err := os.Chmod(dir, 0); err != nil {
					t.Fatal(err)
				}
				defer func() { _ = os.Chmod(dir, 0o700) }()
				if _, err := os.ReadDir(dir); err == nil {
					t.Skip("this user reads every folder")
				}
				on.Store(false)
				supervisedPass(t, fx)
				_, _, _ = termaRun{}.exec(t, "history", "upload")
				if n := finished.Load(); n != 0 {
					t.Errorf("%d projects were told that an unread upload finished", n)
				}
				if err := os.Chmod(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			on.Store(false)
			if way == "resume" {
				if _, _, err := (termaRun{}).exec(t, "history", "pause"); err != nil {
					t.Fatal(err)
				}
				if _, _, err := (termaRun{}).exec(t, "history", "resume"); err != nil {
					t.Fatal(err)
				}
			}
			if way == "queued again" {
				t.Chdir(t.TempDir())
				if _, _, err := (termaRun{}).exec(t, "history", "upload", "--background", "--harness", "claude"); err != nil {
					t.Fatal(err)
				}
			}
			if way == "manual upload" {
				if _, _, err := (termaRun{}).exec(t, "history", "upload"); err != nil {
					t.Fatal(err)
				}
				if n := finished.Load(); n != 0 {
					t.Errorf("a manual upload closed the report of the queued one for %d projects", n)
				}
			}
			supervisedPass(t, fx)
			if n := finished.Load(); n != 2 {
				t.Errorf("%d of 2 projects were told that the upload finished", n)
			}
		})
	}
}

func TestARefusalIsNotSavedOnceSetupIsLost(t *testing.T) {
	for last, refused := range map[string]bool{"then an answer": false, "then a refusal": true} {
		t.Run(last, func(t *testing.T) {
			fx := newHistoryFixture(t)
			noBackfillRelay(t)
			var asked atomic.Int32
			refusing(fx, http.StatusForbidden, func(path string) bool {
				if !strings.HasPrefix(path, "/v1/ai/sessions") {
					return false
				}
				if asked.Add(1) == 2 {
					if err := os.WriteFile(filepath.Join(fx.stateDir, config.StateFormatFile), []byte("invalid"), 0o600); err != nil {
						t.Error(err)
					}
					return refused
				}
				return true
			})
			queueHistory(t)
			job := currentJob(t, fx)
			_, _, err := termaRun{}.exec(t, "history", "upload", "--background", "--supervised", "--expect-account", fx.account, "--job-gen", "1")
			if code, _ := exitCodeOf(err); code != ExitNotSetUp || asked.Load() != 2 {
				t.Errorf("exit %v after %d checks, want lost setup after 2", err, asked.Load())
			}
			if after := currentJob(t, fx); after.UpdatedAtNS != job.UpdatedAtNS || !after.Refused.Since.IsZero() || after.WaitState != "" || !after.NextAttemptAt.IsZero() {
				t.Errorf("job rewritten without setup: %+v", after)
			}
		})
	}
}

func TestAnotherProjectsRejectionsEndTheUpload(t *testing.T) {
	first := time.Now().Add(-6 * 24 * time.Hour)
	before := backfillmeta.Refusal{Since: first, Reason: "a: not now", By: map[string]string{"enr-a": "a: not now"}}
	sum := history.Summary{ProjectIssues: []history.ProjectIssue{
		{EnrollmentID: "enr-a", ProjectLabel: "a", Reason: "not now", RefusedAt: time.Now()}, {EnrollmentID: "enr-b", ProjectLabel: "b", Rejected: true},
	}}
	s := &supervisedRun{job: backfillmeta.Job{Refused: before}}
	ended := supervisedOutcome{idle: true}
	if after, pause := s.afterRefusal(&ended, sum, nil, true); !ended.idle || pause || !after.Since.IsZero() {
		t.Errorf("outcome %+v, refusal %+v, want the upload ended", ended, after)
	}
	waiting := supervisedOutcome{state: backfillmeta.StateDeferredRetry}
	if after, _ := s.afterRefusal(&waiting, sum, nil, true); !reflect.DeepEqual(after, before) {
		t.Errorf("refusal %+v while another project still waits, want its first day kept", after)
	}
}

func TestAWeekOfRefusalsIsCountedFromTheFirst(t *testing.T) {
	first := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	now := first.Add(time.Hour)
	before, none := backfillmeta.Refusal{Since: first, Reason: "a: old", By: map[string]string{"enr-a": "a: old"}}, backfillmeta.Refusal{}
	both := backfillmeta.Refusal{Since: first, Reason: "a: old", By: map[string]string{"enr-a": "a: old", "enr-b": "b: old"}}
	refused := history.ProjectIssue{EnrollmentID: "enr-a", ProjectLabel: "a", Reason: "new", RefusedAt: now}
	busy := history.ProjectIssue{EnrollmentID: "enr-b", ProjectLabel: "b", Reason: "HTTP 503", Retryable: true}
	silent := history.ProjectIssue{EnrollmentID: "enr-a", ProjectLabel: "a", Reason: "HTTP 503", Retryable: true}
	for name, tc := range map[string]struct {
		before   backfillmeta.Refusal
		issues   []history.ProjectIssue
		complete bool
		want     backfillmeta.Refusal
	}{
		"first refusal":              {none, []history.ProjectIssue{busy, refused}, true, backfillmeta.Refusal{Since: now, Reason: "a: new", By: map[string]string{"enr-a": "a: new"}}},
		"refused again":              {before, []history.ProjectIssue{refused}, true, backfillmeta.Refusal{Since: first, Reason: "a: new", By: map[string]string{"enr-a": "a: new"}}},
		"nothing refused":            {before, nil, true, none},
		"stopped early":              {before, nil, false, before},
		"no answer from the project": {before, []history.ProjectIssue{silent}, true, before},
		"another project fails":      {before, []history.ProjectIssue{busy}, true, none},
		"one of two has recovered":   {both, []history.ProjectIssue{busy}, true, backfillmeta.Refusal{Since: first, Reason: "b: old", By: map[string]string{"enr-b": "b: old"}}},
	} {
		if got, _ := refusal(tc.before, history.Summary{ProjectIssues: tc.issues}, tc.complete); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
}

func TestAStreamedUploadBesideABlockedProjectLeavesTheRefusedReportOpen(t *testing.T) {
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	projectAnswers(fx, map[string]int{"project-a": http.StatusForbidden})
	var finished atomic.Int32
	captureNotices(t, fx, func(_ string, n uploadNotice) int {
		if n.Kind == "finished" {
			finished.Add(1)
		}
		return http.StatusNoContent
	})
	queueHistory(t)
	supervisedPass(t, fx)
	if _, err := routing.Update(fx.stateDir, config.DefaultProfile, routing.Expect{Account: fx.account}, func(s *routing.State) error {
		for i := range s.Projects {
			if s.Projects[i].ProjectID == "project-a" {
				s.Projects[i].Refusals = 1
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	out, _, _ := termaRun{}.exec(t, "history", "upload", "--json-stream")
	if !strings.Contains(out, "project_blocked") {
		t.Fatalf("the stream does not name the blocked project:\n%s", out)
	}
	if n := finished.Load(); n != 0 {
		t.Errorf("%d projects were told that the upload finished while project-a waits", n)
	}
}

func TestARefusalWaitingForASignInAsksForIt(t *testing.T) {
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	projectAnswers(fx, map[string]int{"project-a": http.StatusForbidden})
	queueHistory(t)
	supervisedPass(t, fx)
	if _, err := backfillmeta.UpdateJob(fx.stateDir, fx.account, "default", func(j *backfillmeta.Job, _ bool) error {
		j.WaitState, j.NextAttemptAt = backfillmeta.StatePausedAuth, time.Now().Add(time.Minute)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"status"}, {"doctor"}, {"history", "status"}} {
		out, _ := runTerma(t, args...)
		if !strings.Contains(out, "not now") || strings.Contains(out, "will retry") || !strings.Contains(out, "terma setup --profile default") {
			t.Errorf("%v promises a retry that needs a sign-in:\n%s", args, out)
		}
	}
}

func TestAnUploadFromOtherFoldersLeavesTheRefusedReportOpen(t *testing.T) {
	for _, readable := range []bool{true, false} {
		t.Run(fmt.Sprintf("job readable %v", readable), func(t *testing.T) {
			fx := newHistoryFixture(t)
			noBackfillRelay(t)
			projectAnswers(fx, map[string]int{"project-a": http.StatusForbidden, "project-b": http.StatusForbidden})
			var finished atomic.Int32
			captureNotices(t, fx, func(_ string, n uploadNotice) int {
				if n.Kind == "finished" {
					finished.Add(1)
				}
				return http.StatusNoContent
			})
			queueHistory(t)
			supervisedPass(t, fx)
			if !readable {
				root, err := backfillmeta.Root(fx.stateDir, fx.account, "default")
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, backfillmeta.JobFile), []byte("invalid"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
			t.Setenv("CODEX_HOME", t.TempDir())
			if out, _, err := (termaRun{}).exec(t, "history", "upload"); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if n := finished.Load(); n != 0 {
				t.Errorf("%d projects were told that the upload finished from empty folders", n)
			}
		})
	}
}

func TestResumeLeavesAnUploadOfAnotherSetupAlone(t *testing.T) {
	fx := newHistoryFixture(t)
	noBackfillRelay(t)
	queueHistory(t)
	job, err := backfillmeta.UpdateJob(fx.stateDir, fx.account, "default", func(j *backfillmeta.Job, _ bool) error {
		j.Environment, j.DesiredState = "elsewhere", backfillmeta.DesiredPaused
		j.Refused = backfillmeta.Refusal{Since: time.Now().Add(-8 * 24 * time.Hour), Reason: "not now"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	out, _, err := termaRun{}.exec(t, "history", "resume")
	if err != nil || !strings.Contains(out, "No background upload") {
		t.Errorf("resume says (%v):\n%s", err, out)
	}
	if after := currentJob(t, fx); after.UpdatedAtNS != job.UpdatedAtNS {
		t.Errorf("an upload queued for another setup was changed: %+v", after)
	}
}

func TestTheSameHistoryMeansTheSameFolders(t *testing.T) {
	a := backfillmeta.Job{FullWindow: true, Harnesses: []string{"claude"}, DiscoveryEnv: map[string]string{"CODEX_HOME": ".codex"}, DiscoveryHome: "/h", DiscoveryCwd: "/a"}
	b := a
	if !sameHistory(a, b, true) {
		t.Error("an equal upload is not the same history")
	}
	if b.DiscoveryCwd = "/b"; !sameHistory(a, b, false) || sameHistory(a, b, true) {
		t.Error("the folder of the command counts only for relative agent folders")
	}
}

func TestARefusedReportStaysOpenWhileASessionIsActive(t *testing.T) {
	sum := history.Summary{
		ProjectIssues:   []history.ProjectIssue{{ProjectLabel: "a", RefusedAt: time.Now()}, {ProjectLabel: "b", Rejected: true}},
		SkippedSessions: map[string]int{history.SkipActive: 1},
	}
	if done, _ := (&supervisedRun{}).statusOutcome(sum, nil, backfillmeta.Status{}); done {
		t.Error("reported as finished, but the upload is tried again for the active session")
	}
	sum.SkippedSessions = nil
	if done, _ := (&supervisedRun{}).statusOutcome(sum, nil, backfillmeta.Status{}); !done {
		t.Error("not reported as finished when the rejections end it")
	}
}
