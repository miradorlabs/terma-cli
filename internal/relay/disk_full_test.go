package relay

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
)

func TestRecordsTheDiskHadNoRoomForAreCountedOnceItHas(t *testing.T) {
	t.Parallel()
	routers := map[string]Router{
		"pre-routing": nil,
		"routed": &stubRouter{active: true,
			routeFn: func(rec Record) Routed {
				return Routed{Outcome: Send, Queued: Queued{Enrollment: "enr_a", Project: "proj_a", Account: rec.Account, Kind: "repository"}}
			},
			resolveFn: func(_, _, account string) (Policy, error) {
				return Policy{Endpoint: "http://127.0.0.1:1", Account: account}, nil
			},
		},
	}
	for name, router := range routers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "outbox")
			if err := os.WriteFile(dir, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			r, srv := startProjectRelay(t, Options{
				Dir: dir, SignIn: &testSignIn{account: accountA}, Router: router,
				Resolve: func(claim.Claim) (Policy, error) {
					return Policy{Endpoint: "http://127.0.0.1:1", Account: accountA}, nil
				},
				Lookup: func(string, time.Time) (claim.Claim, bool) {
					return claim.Claim{ProjectID: "p1", Tool: "claude-code", Kind: claim.KindRepository, Repository: config.Repository{Origin: "github.com/a/r1"}}, true
				},
			})
			for range 3 {
				body, err := proto.Marshal(logsOf("A", 2))
				if err != nil {
					t.Fatal(err)
				}
				if code := post(t, srv, "/v1/logs", body, "application/x-protobuf", token, false); code != http.StatusOK {
					t.Fatalf("answered %d, which makes an agent wait at its exit; want 200", code)
				}
			}
			r.sweep()
			if n := r.Stats().Snapshot().Counters["dropped.outbox_write_failed.logs"]; n != 6 {
				t.Fatalf("%d records counted as unwritten, want 6", n)
			}

			if err := os.Remove(dir); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				r.sweep()
			}
			losses, err := ReadOutboxLosses(dir)
			if err != nil || losses.Counts["outbox_write_failed"] != 6 || losses.Last.IsZero() {
				t.Fatalf("losses %+v (%v), want the 6 records counted once", losses, err)
			}
		})
	}
}
