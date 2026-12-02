package daemon

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type missingDefaultRig struct {
	t       *testing.T
	cfg     *config.Config
	ingest  *projectIngest
	up      *httptest.Server
	ready   atomic.Bool
	now     time.Time
	outbox  string
	account string
}

func newMissingDefaultRig(t *testing.T) *missingDefaultRig {
	t.Helper()
	rig := &missingDefaultRig{t: t, ingest: &projectIngest{}, now: time.Now().UTC().Truncate(time.Second), outbox: t.TempDir()}
	rig.up = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rig.ingest.mu.Lock()
		rig.ingest.projects = append(rig.ingest.projects, r.Header.Get("X-Mirador-Project"))
		rig.ingest.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(rig.up.Close)
	legacy := activeTeam("e-legacy", "team-legacy", "org-shared", false, rig.now, "github.com/a/r1")
	cfg, _, alice := repairRig(t, legacy)
	cfg.OTLPURL = rig.up.URL
	rig.cfg, rig.account = cfg, alice
	return rig
}

func (rig *missingDefaultRig) start(hold time.Duration) (*relay.Relay, func()) {
	t := rig.t
	t.Helper()
	d := Deps{
		LoadConfig: func() (*config.Config, error) { return rig.cfg, nil },
		AgentName:  func(s string) string { return s },
		RefreshTeam: func(_ context.Context, _ *config.Config, _ string, team routing.Team) (routing.Refresh, error) {
			return routing.Refresh{EnrollmentID: team.EnrollmentID, Epoch: team.Epoch, Failure: routing.Transient, At: time.Now().UTC()}, nil
		},
		LiveAccount: func(*config.Config) string { return rig.account },
		DefaultTeam: func(context.Context, *config.Config, string) (routing.Team, error) {
			if !rig.ready.Load() {
				return routing.Team{}, errors.New("offline")
			}
			return activeTeam("", "team-default", personalOrgID, true, time.Now().UTC()), nil
		},
		RepairEvery: 100 * time.Millisecond, RepairDiscover: 50 * time.Millisecond,
	}
	opts := relay.Options{
		Dir: rig.outbox, Token: "relay-tok", SignIn: &fakeSignIn{account: rig.account}, Hold: hold,
		Correlators: []shape.Correlator{sessionCorrelator{}},
		Lookup: func(session string, _ time.Time) (claim.Claim, bool) {
			if !strings.HasPrefix(session, "s-outside") {
				return claim.Claim{}, false
			}
			return claim.Claim{Profile: "default", Account: rig.account, Kind: claim.KindOutsideGit, Tool: "claude"}, true
		},
	}
	worker, onRelay := BindTeams(d, rig.cfg, &opts)
	r := relay.New(opts)
	onRelay(r)
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	wg.Go(func() { worker(ctx) })
	wg.Go(func() { r.Run(ctx) })
	return r, func() { cancel(); wg.Wait() }
}

func (rig *missingDefaultRig) send(r *relay.Relay, sessions ...string) {
	rig.t.Helper()
	for _, session := range sessions {
		req := httptest.NewRequest(http.MethodPost, "/v1/logs", bytes.NewReader(sessionLogBytes(rig.t, session, "hello", rig.now)))
		req.Header.Set("Authorization", "Bearer relay-tok")
		req.Header.Set("Content-Type", "application/x-protobuf")
		rec := httptest.NewRecorder()
		r.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			rig.t.Fatalf("ingest %s = %d", session, rec.Code)
		}
	}
}

func (rig *missingDefaultRig) waitFor(n int) []string {
	deadline := time.Now().Add(10 * time.Second)
	for len(rig.ingest.seen()) < n && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	return rig.ingest.seen()
}

func dropped(r *relay.Relay) int {
	n := 0
	for k, v := range r.Stats().Snapshot().Counters {
		if strings.HasPrefix(k, "dropped.") {
			n += v
		}
	}
	return n
}

func TestAMissingDefaultIsRepairedBeforeItsHeldRecordsExpire(t *testing.T) {
	t.Parallel()
	rig := newMissingDefaultRig(t)
	r, stop := rig.start(30 * time.Second)
	defer stop()
	rig.send(r, "s-unplaced", "s-outside")
	time.Sleep(time.Second)
	if got := rig.ingest.seen(); len(got) != 0 || dropped(r) != 0 {
		t.Fatalf("before the repair: sent %v, dropped %d; want both held", got, dropped(r))
	}
	rig.ready.Store(true)
	got := rig.waitFor(2)
	if len(got) != 2 || got[0] != "team-default" || got[1] != "team-default" {
		t.Fatalf("after the repair: sent %v (counters %v), want both records in the default project", got, r.Stats().Snapshot().Counters)
	}
}

func TestAMissingDefaultRepairedAfterTheHoldLosesOnlyTheExpiredRecords(t *testing.T) {
	t.Parallel()
	rig := newMissingDefaultRig(t)
	r, stop := rig.start(500 * time.Millisecond)
	defer stop()
	rig.send(r, "s-unplaced", "s-outside")
	deadline := time.Now().Add(10 * time.Second)
	for dropped(r) < 2 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if dropped(r) < 2 || len(rig.ingest.seen()) != 0 {
		t.Fatalf("records held past the hold: dropped %d, sent %v", dropped(r), rig.ingest.seen())
	}
	rig.ready.Store(true)
	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if st, _, _ := routing.Load(rig.cfg.StateDir, "default"); len(st.Teams) == 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	rig.send(r, "s-outside-later")
	if got := rig.waitFor(1); len(got) != 1 || got[0] != "team-default" {
		t.Fatalf("after the repair: sent %v, want only the later record, in the default project", got)
	}
}

func TestAMissingDefaultRepairedAcrossARelayRestart(t *testing.T) {
	t.Parallel()
	rig := newMissingDefaultRig(t)
	r1, stop1 := rig.start(30 * time.Second)
	rig.send(r1, "s-outside-before")
	time.Sleep(500 * time.Millisecond)
	stop1()
	if got := rig.ingest.seen(); len(got) != 0 {
		t.Fatalf("sent %v before the default existed", got)
	}
	rig.ready.Store(true)
	r2, stop2 := rig.start(30 * time.Second)
	defer stop2()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if st, _, _ := routing.Load(rig.cfg.StateDir, "default"); len(st.Teams) == 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	rig.send(r2, "s-outside-after")
	rig.waitFor(1)
	time.Sleep(500 * time.Millisecond)
	if got := rig.ingest.seen(); len(got) != 1 || got[0] != "team-default" {
		t.Fatalf("after a restart and the repair: sent %v, want the new record in the default project (the earlier relay's in-memory hold is gone)", got)
	}
}
