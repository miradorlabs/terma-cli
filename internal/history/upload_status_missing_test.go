package history

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

func TestFinishWaitsForAServerThatHasTheRoute(t *testing.T) {
	const day = 24 * time.Hour
	for name, tc := range map[string]struct {
		upgradeAfter time.Duration
		delivered    bool
	}{
		"next day":       {day, true},
		"after 29 days":  {29 * day, true},
		"after a month":  {30 * day, false},
		"never upgraded": {0, false},
	} {
		t.Run(name, func(t *testing.T) {
			now := storeNow
			state := twoOrgState(now, false)
			var mu sync.Mutex
			upgraded, restarting := false, false
			posts := map[string][]statusEvent{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				var e statusEvent
				if err := json.NewDecoder(r.Body).Decode(&e); err != nil {
					t.Error(err)
				}
				project := r.Header.Get(sendas.ProjectHeader)
				posts[project] = append(posts[project], e)
				if project == state.Projects[0].ProjectID && restarting {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				if project == state.Projects[0].ProjectID && !upgraded {
					http.NotFound(w, r)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer srv.Close()
			opts := uploadOpts(t.TempDir(), state, srv, now)
			opts.store = openTestStore(t, opts.StateDir)
			opts.Now = func() time.Time { return now }
			opts.StatusOutcome = func(Summary, error, backfillmeta.Status) (bool, bool) { return true, false }
			opts.StatusAuth = func(bool) (routing.State, string, error) { return opts.State, "token", nil }
			missing := func() []statusEvent { return posts[state.Projects[0].ProjectID] }
			next := func(wantPosts int) {
				t.Helper()
				if open, pending := beginUploadStatus(t.Context(), opts); open != nil || !pending.IsZero() {
					t.Fatal("the upload waits for a server without the route")
				}
				if len(missing()) != wantPosts {
					t.Fatalf("finish posts = %d, want %d", len(missing()), wantPosts)
				}
			}

			s := uploadStatus{ID: "upload", Started: now}
			if s.finish(t.Context(), opts, &Summary{}, nil, nil, nil) || len(missing()) != 1 {
				t.Fatalf("finish posts = %d, want one and no wait", len(missing()))
			}
			next(2)
			restarting = true
			next(3)
			restarting = false
			now = now.Add(tc.upgradeAfter)
			upgraded = tc.upgradeAfter > 0
			if !upgraded {
				now = now.Add(30 * day)
			}
			want := 3
			if tc.delivered {
				want = 4
			}
			for range 2 {
				state.Projects[0].Policy.FetchedAt = now
				next(want)
			}
			if last := missing()[want-1]; last.ID != "upload" || last.Kind != "finished" || last.Started != storeNow.UTC() {
				t.Fatalf("resent finish = %+v", last)
			}
			if got := len(posts[state.Projects[1].ProjectID]); got != 1 {
				t.Fatalf("the project that accepted the finish got it %d times", got)
			}
			dir, err := daemon.Dir(opts.StateDir)
			if err != nil {
				t.Fatal(err)
			}
			log, _ := os.ReadFile(filepath.Join(dir, daemon.LogFile))
			if dropped := strings.Contains(string(log), "dropped pending finish after 30 days"); dropped == tc.delivered {
				t.Fatalf("log = %q", log)
			}
		})
	}
}
