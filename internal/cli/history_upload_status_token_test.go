package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

func TestUploadStatusExpiredToken(t *testing.T) {
	for _, scenario := range []string{"new history", "external refresh", "idle"} {
		t.Run(scenario, func(t *testing.T) { testUploadStatusExpiredToken(t, scenario) })
	}
}

func testUploadStatusExpiredToken(t *testing.T, scenario string) {
	fx := newHistoryFixture(t)
	cred, err := auth.LoadCredential(fx.cfgDir, config.DefaultProfile)
	if err != nil {
		t.Fatal(err)
	}
	renewed := *cred
	renewed.AccessToken = "refreshed"
	renewed.RefreshToken = "rotated"
	var refreshes, attempts, delivered atomic.Int32
	fx.answer(func(f *historyFixture) {
		f.refreshStatus = http.StatusOK
		f.refreshBody = fmt.Sprintf(`{"access_token":%q,"refresh_token":%q,"expires_in":3600,"token_type":"Bearer","session_id":%q}`, renewed.AccessToken, renewed.RefreshToken, cred.SessionID)
		f.onRefresh = func(context.Context) { refreshes.Add(1) }
	})
	var first sync.Once
	var original string
	next := fx.srv.Config.Handler
	fx.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/historical/status" {
			next.ServeHTTP(w, r)
			return
		}
		var n uploadNotice
		if err := json.NewDecoder(r.Body).Decode(&n); err != nil {
			t.Error(err)
		}
		if n.Kind == "finished" && r.Header.Get(sendas.ProjectHeader) == "project-a" {
			attempt := attempts.Add(1)
			first.Do(func() { original = n.ID })
			if n.ID != original || n.Sent != 2 {
				t.Error("pending finish changed")
			}
			if scenario == "external refresh" && attempt == 3 {
				if err := auth.UpdateCredential(fx.cfgDir, config.DefaultProfile, &renewed); err != nil {
					t.Error(err)
				}
			}
			if r.Header.Get("Authorization") != "Bearer "+renewed.AccessToken {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			delivered.Add(1)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	run := func(window string) {
		t.Helper()
		if _, _, err := (termaRun{}).exec(t, "history", "upload", "--since", window, "--json-stream"); err != nil {
			t.Fatal(err)
		}
	}
	run("all")
	if attempts.Load() != 2 || refreshes.Load() != 0 {
		t.Fatal("expected a pending finish without refreshing")
	}
	cred.ExpiresAt = time.Now().Add(-time.Hour)
	if err := auth.UpdateCredential(fx.cfgDir, config.DefaultProfile, cred); err != nil {
		t.Fatal(err)
	}
	if scenario == "new history" {
		const sid = "33333333-3333-3333-3333-333333333333"
		at := time.Now().Add(-4 * time.Hour)
		path := filepath.Join(filepath.Dir(fx.ccPath), sid+".jsonl")
		if err := os.WriteFile(path, []byte(makeClaudeTranscript(sid, fx.repoA, at)), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	run("30d")
	wantRefreshes := int32(0)
	if scenario == "new history" {
		wantRefreshes = 1
		if fx.receivedBy("project-a") != 2 {
			t.Error("new session not uploaded")
		}
	}
	if scenario == "external refresh" && attempts.Load() != 4 {
		t.Errorf("expected the next attempt to pick up the external refresh, attempts=%d", attempts.Load())
	}
	if scenario == "idle" {
		current, err := auth.LoadCredential(fx.cfgDir, config.DefaultProfile)
		if err != nil || !current.RetiredAt.IsZero() || current.AccessToken != cred.AccessToken || current.RefreshToken != cred.RefreshToken || delivered.Load() != 0 || attempts.Load() != 5 {
			t.Fatalf("expected unchanged sign-in and pending finish after final attempt, attempts=%d", attempts.Load())
		}
		if err := auth.UpdateCredential(fx.cfgDir, config.DefaultProfile, &renewed); err != nil {
			t.Fatal(err)
		}
		run("30d")
	}
	if delivered.Load() != 1 || refreshes.Load() != wantRefreshes {
		t.Fatalf("delivered=%d refreshes=%d, want 1 and %d", delivered.Load(), refreshes.Load(), wantRefreshes)
	}
}
