package cli

import (
	"net/http"
	"os"
	"path/filepath"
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
	store, err := history.OpenStoreForUpload(fx.stateDir, fx.account, "default")
	if err != nil {
		t.Fatal(err)
	}
	st, _, err := store.ReadBackfillStatus(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if st.DeferredPasses != 1 {
		t.Fatalf("passes = %d, want 1", st.DeferredPasses)
	}
	st.DeferredPasses = 7*24 - 1
	if err := store.WriteBackfillStatus(t.Context(), st); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	supervisedPass(t, fx)
	got, err := testApp.historyBackfillStatus(t.Context())
	if err != nil || got.Queued || got.State != backfillmeta.StateCompleteWithIssues {
		t.Fatalf("status = %+v (%v), want a stopped upload", got, err)
	}
	for _, command := range []string{"status", "doctor"} {
		if out, _ := runTerma(t, command); !strings.Contains(out, "not now") || !strings.Contains(out, "terma history upload --background") {
			t.Errorf("%s does not show the stopped upload and its way on:\n%s", command, out)
		}
	}
}

func TestADamagedHistoryLedgerIsSetAsideAndRebuilt(t *testing.T) {
	for name, damage := range map[string]func(t *testing.T, path string){
		"not a database": func(t *testing.T, path string) { overwriteLedger(t, path, []byte(strings.Repeat("damaged ", 1024))) },
		"emptied":        func(t *testing.T, path string) { overwriteLedger(t, path, nil) },
		"cut short": func(t *testing.T, path string) {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			overwriteLedger(t, path, data[:len(data)/2])
		},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newHistoryFixture(t)
			noBackfillRelay(t)
			queueHistory(t)
			if code := supervisedPass(t, fx); code != 0 {
				t.Fatalf("the first upload exited %d", code)
			}
			path, err := history.DBPath(fx.stateDir, fx.account, "default")
			if err != nil {
				t.Fatal(err)
			}
			damage(t, path)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := (termaRun{}).exec(t, "history", "upload"); err != nil {
				t.Fatalf("an upload over a damaged ledger: %v", err)
			}
			kept, err := filepath.Glob(path + ".damaged-*")
			if err != nil || len(kept) != 1 {
				t.Fatalf("set aside = %v (%v), want the damaged ledger", kept, err)
			}
			if data, err := os.ReadFile(kept[0]); err != nil || len(before) > 0 && string(data) != string(before) {
				t.Errorf("the ledger set aside is not the damaged one (%v)", err)
			}
			if _, err := testApp.historyBackfillStatus(t.Context()); err != nil {
				t.Errorf("history status after the rebuild: %v", err)
			}
		})
	}
}

func overwriteLedger(t *testing.T, path string, data []byte) {
	t.Helper()
	for _, suffix := range []string{"-wal", "-shm"} {
		_ = os.Remove(path + suffix)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
