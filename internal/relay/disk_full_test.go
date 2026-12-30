package relay

import (
	"context"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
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
			lostAt := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
			var now atomic.Pointer[time.Time]
			now.Store(&lostAt)
			r, srv := startProjectRelay(t, Options{
				Now: func() time.Time { return *now.Load() },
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
			recovered := lostAt.Add(13 * 24 * time.Hour)
			now.Store(&recovered)
			for range 2 {
				r.sweep()
			}
			losses, err := ReadOutboxLosses(dir)
			if err != nil || losses.Counts["outbox_write_failed"] != 6 {
				t.Fatalf("losses %+v (%v), want the 6 records counted once", losses, err)
			}
			if !losses.Last.Equal(lostAt) {
				t.Fatalf("last loss at %v, want %v, when the records were lost", losses.Last, lostAt)
			}
		})
	}
}

func TestLossesAddToWhatTheFileAlreadyHolds(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		file string
		want map[string]int
	}{
		"earlier losses are kept":     {`{"counts":{"outbox_full":3},"last":"2026-12-01T08:00:00Z"}`, map[string]int{"outbox_full": 3, lostUnwritten: 2}},
		"a later loss keeps its time": {`{"counts":{"outbox_full":3},"last":"2026-12-01T10:00:00Z"}`, map[string]int{"outbox_full": 3, lostUnwritten: 2}},
		"a torn file starts over":     {`{"counts":{"outbox_full":3`, map[string]int{lostUnwritten: 2}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := filepath.Join(dir, lossesFile)
			if err := os.WriteFile(path, []byte(tc.file), 0o600); err != nil {
				t.Fatal(err)
			}
			before, _ := ReadOutboxLosses(dir)
			r := newRelay(Options{Dir: dir, Token: token})
			r.noteLosses(map[string]int{lostUnwritten: 1}, start.Add(-time.Minute))
			r.noteLosses(map[string]int{lostUnwritten: 1}, start)
			if data, err := os.ReadFile(path); err != nil || string(data) != tc.file {
				t.Fatalf("the file became %q (%v) before a flush", data, err)
			}
			r.flushLosses()
			r.flushLosses()
			last := start
			if before.Last.After(last) {
				last = before.Last
			}
			got, err := ReadOutboxLosses(dir)
			if err != nil || !maps.Equal(got.Counts, tc.want) || !got.Last.Equal(last) {
				t.Fatalf("losses %+v (%v), want %v, last at %v", got, err, tc.want, last)
			}
		})
	}
}

func TestAnExportIsAnsweredWhileTheLossesFileIsBusy(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		account  string
		diskFull bool
		lost     string
	}{
		"signed out":  {"", false, lostSignedOut},
		"a full disk": {accountA, true, lostUnwritten},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "outbox")
			if tc.diskFull {
				if err := os.WriteFile(dir, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			r, srv := startProjectRelay(t, Options{
				Dir: dir, SignIn: &testSignIn{account: tc.account}, Router: &stubRouter{active: true,
					routeFn: func(rec Record) Routed {
						return Routed{Outcome: Send, Queued: Queued{Enrollment: "enr_a", Project: "proj_a", Account: rec.Account, Kind: "repository"}}
					},
					resolveFn: func(_, _, account string) (Policy, error) {
						return Policy{Endpoint: "http://127.0.0.1:1", Account: account}, nil
					},
				},
			})
			r.lossFileMu.Lock()
			unlock := sync.OnceFunc(r.lossFileMu.Unlock)
			defer unlock()
			answered := exportAsync(srv, logsOf("A", 2))
			select {
			case err := <-answered:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(10 * time.Second):
				unlock()
				<-answered
				t.Fatal("the agent waits for the losses file")
			}
			r.lossMu.Lock()
			defer r.lossMu.Unlock()
			if r.unwritten.Counts[tc.lost] != 2 {
				t.Fatalf("noted %v, want 2 %s", r.unwritten.Counts, tc.lost)
			}
		})
	}
}

func TestSavedLossesSurviveAFileThatCannotBeUpdated(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("file permissions stop nothing here")
	}
	for name, block := range map[string]func(dir string) (path string, blocked, restored os.FileMode){
		"unreadable":    func(dir string) (string, os.FileMode, os.FileMode) { return filepath.Join(dir, lossesFile), 0, 0o600 },
		"not writeable": func(dir string) (string, os.FileMode, os.FileMode) { return dir, 0o500, 0o700 },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			r := newRelay(Options{Dir: dir, Token: token})
			r.recordLosses(map[string]int{"outbox_full": 3}, time.Now())
			path, blocked, restored := block(dir)
			if err := os.Chmod(path, blocked); err != nil {
				t.Fatal(err)
			}
			r.recordLosses(map[string]int{lostUnwritten: 2}, time.Now())
			if err := os.Chmod(path, restored); err != nil {
				t.Fatal(err)
			}
			if got, err := ReadOutboxLosses(dir); err != nil || !maps.Equal(got.Counts, map[string]int{"outbox_full": 3}) {
				t.Fatalf("losses became %+v (%v) while blocked", got, err)
			}
			r.flushLosses()
			want := map[string]int{"outbox_full": 3, lostUnwritten: 2}
			if got, err := ReadOutboxLosses(dir); err != nil || !maps.Equal(got.Counts, want) {
				t.Fatalf("losses %+v (%v), want %v", got, err, want)
			}
		})
	}
}

func TestLossesThatWaitedForTheDiskKeepTheQuietWindow(t *testing.T) {
	t.Parallel()
	saved := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		lost []time.Duration
		want int
	}{
		"the first is within the window of the saved ones": {[]time.Duration{lossWindow - time.Minute, lossWindow + time.Minute}, 5},
		"the first is past the window":                     {[]time.Duration{lossWindow + time.Minute, lossWindow + 2*time.Minute}, 2},
		"the later one is reported first":                  {[]time.Duration{lossWindow + time.Minute, lossWindow - time.Minute}, 5},
		"a quiet window between them":                      {[]time.Duration{time.Minute, lossWindow + 2*time.Minute}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "outbox")
			if err := writeLosses(dir, OutboxLosses{}, lossesAt(map[string]int{lostUnwritten: 3}, saved)); err != nil {
				t.Fatal(err)
			}
			r := newRelay(Options{Dir: dir, Token: token})
			if err := os.Rename(dir, dir+".away"); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dir, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			for _, after := range tc.lost {
				r.recordLosses(map[string]int{lostUnwritten: 1}, saved.Add(after))
			}
			if err := os.Remove(dir); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(dir+".away", dir); err != nil {
				t.Fatal(err)
			}
			r.flushLosses()
			if got, err := ReadOutboxLosses(dir); err != nil || got.Counts[lostUnwritten] != tc.want {
				t.Fatalf("losses %+v (%v), want %d", got, err, tc.want)
			}
		})
	}
}

func TestLossesNotedDuringShutdownAreSaved(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	r := newRelay(Options{Dir: dir, Token: token})
	r.wg.Go(func() {
		<-r.stopping
		r.noteLosses(map[string]int{lostUnwritten: 2}, time.Now())
	})
	cancel()
	r.Run(ctx)
	if got, err := ReadOutboxLosses(dir); err != nil || got.Counts[lostUnwritten] != 2 {
		t.Fatalf("losses %+v (%v), want the 2 records lost while stopping", got, err)
	}
}
