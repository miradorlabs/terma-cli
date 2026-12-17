package history

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func TestFinishDelivery(t *testing.T) {
	for scenario, want := range map[string]int32{"blocked": 1, "empty": 1, "forbidden": 2, "expired": 0, "unchanged": 3, "switched": 1, "uncollected": 0, "foreign": 0} {
		t.Run(scenario, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				if scenario == "forbidden" || scenario == "unchanged" && calls.Load() <= 2 {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer srv.Close()
			now := storeNow
			opts := uploadOpts(t.TempDir(), twoOrgState(now, false), srv, now)
			opts.store = openTestStore(t, opts.StateDir)
			opts.Now = func() time.Time { return now }
			opts.StatusOutcome = func(Summary, error, backfillmeta.Status) (bool, bool) { return true, false }
			switched := scenario == "switched"
			opts.StatusAuth = func(context.Context, bool) (routing.State, string, error) {
				if switched {
					return routing.State{Account: "other"}, "other", nil
				}
				if scenario == "forbidden" && len(opts.Transport.SignIn.(*fakeSignIn).refused) > 0 {
					return opts.State, "new", nil
				}
				return opts.State, "token", nil
			}
			opts.State.Projects = opts.State.Projects[:1]
			project := opts.State.Projects[0]
			switch scenario {
			case "uncollected":
				opts.State.Projects[0].Policy.CollectsNothing = true
			case "foreign":
				opts.AuthURL = "https://elsewhere.example"
				opts.State.Projects[0].AuthURL = "https://other.example"
			case "empty":
				opts.State.Projects = nil
			case "blocked", "expired":
				opts.State.Projects[0].SignInNeeded = true
			}
			s := uploadStatus{ID: "upload", Started: now.Add(-8 * 24 * time.Hour)}
			pending := s.finish(t.Context(), opts, &Summary{}, nil, nil, nil)
			switched = false
			if scenario == "unchanged" {
				if !pending || calls.Load() != 2 {
					t.Fatal("dropped finish after reusing the refused token")
				}
			} else if scenario == "uncollected" || scenario == "foreign" {
				if pending || calls.Load() != 0 {
					t.Fatal("waited for an ineligible project")
				}
			} else if scenario == "forbidden" {
				if pending || calls.Load() != 2 || len(opts.Transport.SignIn.(*fakeSignIn).refused) != 1 {
					t.Fatal("expected one refresh and permanent refusal")
				}
			} else if !pending || calls.Load() != 0 {
				t.Fatal("finish lost or posted before the project was active")
			}
			if scenario == "expired" {
				now = now.Add(7*24*time.Hour + time.Second)
			}
			project.Policy.FetchedAt = now
			opts.State.Projects = []routing.Project{project}
			for range 2 {
				if open, pending := beginUploadStatus(t.Context(), opts); open != nil || !pending.IsZero() || calls.Load() != want {
					t.Fatalf("expected closed upload after %d posts, got %d", want, calls.Load())
				}
			}
			if scenario == "expired" {
				dir, _ := daemon.Dir(opts.StateDir)
				output, err := os.ReadFile(filepath.Join(dir, daemon.LogFile))
				if err != nil || strings.Count(string(output), "dropped pending finish after 7 days") != 1 {
					t.Fatalf("unexpected log %q, err=%v", output, err)
				}
			}
		})
	}
}
