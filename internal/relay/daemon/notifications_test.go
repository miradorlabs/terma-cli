package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/notifications"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

const (
	notifyAcct  = "1111111111111111"
	notifyOther = "2222222222222222"
	notifyAuth  = "https://api.example.com"
	notifyRepo  = "github.com/acme/repo"
)

type notifyRig struct {
	t        *testing.T
	stateDir string
	project  string
	now      time.Time
	n        *Notifier
	mu       sync.Mutex
	reqs     []notifications.Request
	answer   func(notifications.Request) (notifications.Response, error)
}

func serverNotesOn(t *testing.T) {
	t.Helper()
	paused := notifications.ServerNotes
	notifications.ServerNotes = true
	t.Cleanup(func() { notifications.ServerNotes = paused })
}

func newNotifyRig(t *testing.T) *notifyRig {
	t.Helper()
	rig := &notifyRig{t: t, stateDir: t.TempDir(), project: "project-a", now: time.Now().UTC().Truncate(time.Second)}
	serverNotesOn(t)
	if err := notifications.OptIn(rig.stateDir, rig.now); err != nil {
		t.Fatal(err)
	}
	if _, err := routing.Create(rig.stateDir, "default", notifyAcct, func(s *routing.State) error {
		_, err := s.Select(routing.Project{OrganizationID: "org-a", AuthURL: notifyAuth, ProjectID: "project-a",
			Policy: config.Policy{Mode: config.ModeRepo, Repositories: []string{notifyRepo}, Revision: 1, FetchedAt: rig.now,
				ProjectID: "project-a", OrganizationID: "org-a", AuthURL: notifyAuth}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{StateDir: rig.stateDir, ProfileName: "default", Account: notifyAcct, AuthURL: notifyAuth}
	clock := func() time.Time { return rig.now }
	d := Deps{LoadConfig: func() (*config.Config, error) { return cfg, nil }}
	d.PendingNotifications = func(_ context.Context, got *config.Config, account string, t routing.Project, req notifications.Request) (notifications.Response, error) {
		if account != notifyAcct || got.ProfileName != "default" || t.ProjectID != rig.project {
			rig.t.Errorf("fetched for %s, %s, %s", account, got.ProfileName, t.ProjectID)
		}
		rig.mu.Lock()
		rig.reqs = append(rig.reqs, req)
		answer := rig.answer
		rig.mu.Unlock()
		if answer == nil {
			return notifications.Response{}, nil
		}
		return answer(req)
	}
	router := NewProjects(cfg, ProjectsDeps{Now: clock})
	rig.n = &Notifier{Deps: d, StateDir: rig.stateDir, Router: router, Now: clock}
	return rig
}

func (r *notifyRig) session(id, account string) notifications.Session {
	r.t.Helper()
	s := notifications.Session{Harness: "agent", ID: id}
	claim.Write(r.stateDir, id, claim.Claim{Kind: claim.KindRepository, Repository: config.Repository{Origin: notifyRepo}, Profile: "default", Account: account}, r.now)
	path := filepath.Join(claim.Dir(r.stateDir), claim.ClaimsDir, id+".json")
	if err := os.Chtimes(path, r.now, r.now); err != nil {
		r.t.Fatal(err)
	}
	notifications.Take(r.stateDir, s, notifications.Owner{Account: account, Project: "project-a"}, r.now)
	return s
}

func (r *notifyRig) pass(advance time.Duration) int {
	r.now = r.now.Add(advance)
	r.mu.Lock()
	before := len(r.reqs)
	r.mu.Unlock()
	r.n.Pass(context.Background())
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.reqs) - before
}

func refuse(refusal notifications.Refusal, after time.Duration) func(notifications.Request) (notifications.Response, error) {
	return func(notifications.Request) (notifications.Response, error) {
		return notifications.Response{}, &notifications.FetchError{Refusal: refusal, RetryAfter: after, Err: errors.New("refused")}
	}
}

func TestNotifierRoundTripsTheCursor(t *testing.T) {
	rig := newNotifyRig(t)
	s := rig.session("sess-1", notifyAcct)
	since := rig.now
	next := `{"session_score":"` + since.Format(time.RFC3339Nano) + `","session_score_run_id":"run-1","session_insights":null,"future_field":{"a":[1,"x"]}}`
	rig.answer = func(notifications.Request) (notifications.Response, error) {
		return notifications.Response{
			Notifications: []notifications.Notification{{ID: "run-1", Type: notifications.TypeSessionScore, CreatedAt: since,
				SessionScore: &notifications.Score{Score: 70}}},
			NextSince: notifications.Cursor(next),
		}, nil
	}
	if n := rig.pass(time.Second); n != 1 {
		t.Fatalf("fetched %d times", n)
	}
	if rig.reqs[0].Since != nil || rig.reqs[0].Harness != "agent" || rig.reqs[0].SessionID != "sess-1" {
		t.Errorf("first request = %+v; want no since without a cursor file", rig.reqs[0])
	}
	owner := notifications.Owner{Account: notifyAcct, Project: rig.project}
	if in, ok := notifications.ReadInbox(rig.stateDir, s, owner); !ok || in.Owner != owner || len(in.Notifications) != 1 {
		t.Errorf("inbox = %+v, %v", in, ok)
	}
	rig.pass(time.Minute)
	if got := string(rig.reqs[1].Since); got != next {
		t.Errorf("second request since = %s, want the first answer's next_since unchanged: %s", got, next)
	}
}

func TestNotifierResumesAfterSwitchingProjects(t *testing.T) {
	rig := newNotifyRig(t)
	const repoB = "github.com/acme/other"
	if _, err := routing.Update(rig.stateDir, "default", routing.Expect{Account: notifyAcct}, func(st *routing.State) error {
		b := st.Projects[0]
		b.ProjectID, b.Policy.ProjectID = "project-b", "project-b"
		b.Policy.Repositories = []string{repoB}
		_, err := st.Select(b)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s := notifications.Session{Harness: "agent", ID: "sess-1"}
	visit := func(project, repo, wantSince string) string {
		t.Helper()
		rig.project = project
		owner := notifications.Owner{Account: notifyAcct, Project: project}
		claim.Write(rig.stateDir, s.ID, claim.Claim{Kind: claim.KindRepository, Repository: config.Repository{Origin: repo}, Profile: "default", Account: notifyAcct}, rig.now)
		if d, ok := notifications.Take(rig.stateDir, s, owner, rig.now); ok {
			t.Fatalf("before fetching %s showed %+v", project, d)
		}
		run := "run-" + project
		next := `{"session_score_run_id":"` + run + `"}`
		rig.answer = func(notifications.Request) (notifications.Response, error) {
			return notifications.Response{
				Notifications: []notifications.Notification{{ID: run, Type: notifications.TypeSessionScore, CreatedAt: rig.now, SessionScore: &notifications.Score{Score: 70}}},
				NextSince:     notifications.Cursor(next),
			}, nil
		}
		if n := rig.pass(time.Minute); n != 1 {
			t.Fatalf("fetched %s %d times", project, n)
		}
		if got := string(rig.reqs[len(rig.reqs)-1].Since); got != wantSince {
			t.Errorf("%s sent since %q, want %q", project, got, wantSince)
		}
		d, ok := notifications.Take(rig.stateDir, s, owner, rig.now)
		if ok != (wantSince == "") || ok && (len(d.IDs) != 1 || d.IDs[0] != run) {
			t.Errorf("after fetching %s showed %+v, %v", project, d, ok)
		}
		return next
	}
	sinceA := visit("project-a", notifyRepo, "")
	visit("project-b", repoB, "")
	if in, ok := notifications.ReadInbox(rig.stateDir, s, notifications.Owner{Account: notifyAcct, Project: "project-a"}); !ok || len(in.Notifications) != 1 {
		t.Errorf("project B displaced A's inbox: %+v", in)
	}
	visit("project-a", notifyRepo, sinceA)
}

func TestNotifierPollsOnlyLiveRecentSessionsOfItsAccount(t *testing.T) {
	rig := newNotifyRig(t)
	rig.session("other", notifyOther)
	if n := rig.pass(time.Second); n != 0 {
		t.Errorf("polled a session of another account: %d", n)
	}
	rig.session("sess-1", notifyAcct)
	if n := rig.pass(3 * time.Hour); n != 0 {
		t.Errorf("polled a session idle for 3h: %d", n)
	}
	rig.session("sess-2", notifyAcct)
	if n := rig.pass(time.Second); n != 1 {
		t.Errorf("polled %d sessions, want the one fresh session", n)
	}
}

func TestNotifierBacksOffAnOlderPlatform(t *testing.T) {
	rig := newNotifyRig(t)
	rig.session("sess-1", notifyAcct)
	rig.answer = refuse(notifications.Unsupported, 0)
	if n := rig.pass(time.Second); n != 1 {
		t.Fatalf("fetched %d", n)
	}
	rig.now = rig.now.Add(5 * time.Hour)
	rig.session("sess-1", notifyAcct)
	if n := rig.pass(0); n != 0 {
		t.Errorf("fetched within 6h of a 404/501: %d", n)
	}
	rig.now = rig.now.Add(61 * time.Minute)
	rig.session("sess-1", notifyAcct)
	if n := rig.pass(0); n != 1 {
		t.Errorf("did not retry after 6h: %d", n)
	}
}

func TestNotifierHonoursRetryAfter(t *testing.T) {
	rig := newNotifyRig(t)
	rig.session("sess-1", notifyAcct)
	rig.answer = refuse(notifications.Throttled, 3*time.Minute)
	rig.pass(time.Second)
	if n := rig.pass(2 * time.Minute); n != 0 {
		t.Errorf("fetched before Retry-After: %d", n)
	}
	if n := rig.pass(2 * time.Minute); n != 1 {
		t.Errorf("did not fetch after Retry-After: %d", n)
	}
}

func TestNotifierRetriesAfterSignInWithUnchangedRouting(t *testing.T) {
	rig := newNotifyRig(t)
	rig.session("sess-1", notifyAcct)
	rig.answer = refuse(notifications.SignedOut, 0)
	if n := rig.pass(time.Second); n != 1 {
		t.Fatalf("initial fetches = %d, want 1", n)
	}
	for attempt := range 2 {
		if n := rig.pass(30*time.Minute - time.Second); n != 0 {
			t.Fatalf("retried early after refusal %d: %d fetches", attempt+1, n)
		}
		if attempt == 1 {
			rig.answer = nil
		}
		if n := rig.pass(time.Second); n != 1 {
			t.Fatalf("fetches at retry deadline after refusal %d = %d, want 1", attempt+1, n)
		}
	}
	if n := rig.pass(time.Minute); n != 1 {
		t.Errorf("fetches after successful retry = %d, want 1", n)
	}
}

func TestNotifierResumesASignedOutProjectEarlyWhenRoutingChanges(t *testing.T) {
	rig := newNotifyRig(t)
	rig.session("sess-1", notifyAcct)
	rig.answer = refuse(notifications.SignedOut, 0)
	rig.pass(time.Second)
	rig.now = rig.now.Add(5 * time.Minute)
	rig.session("sess-1", notifyAcct)
	if n := rig.pass(0); n != 0 {
		t.Errorf("polled a signed-out profile: %d", n)
	}
	update := func(change func(*routing.Project)) {
		if _, err := routing.Update(rig.stateDir, "default", routing.Expect{Account: notifyAcct}, func(s *routing.State) error {
			change(&s.Projects[0])
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	update(func(p *routing.Project) { p.Policy.FetchedAt = rig.now })
	rig.session("sess-1", notifyAcct)
	if n := rig.pass(2 * time.Second); n != 0 {
		t.Errorf("a periodic policy refresh resumed a signed-out profile: %d", n)
	}
	update(func(p *routing.Project) { p.LastError = routing.SignIn })
	rig.session("sess-1", notifyAcct)
	rig.answer = nil
	if n := rig.pass(2 * time.Second); n != 1 {
		t.Errorf("did not resume after routing changed: %d", n)
	}
}

func TestNotifierFetchesAtMostFourAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig := newNotifyRig(t)
		for i := range 9 {
			rig.session(fmt.Sprintf("sess-%d", i), notifyAcct)
		}
		var inFlight, peak atomic.Int32
		rig.answer = func(notifications.Request) (notifications.Response, error) {
			n := inFlight.Add(1)
			for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
			}
			time.Sleep(time.Second)
			inFlight.Add(-1)
			return notifications.Response{}, nil
		}
		if n := rig.pass(time.Second); n != 9 {
			t.Fatalf("fetched %d, want 9", n)
		}
		if p := peak.Load(); p != notificationsFetches {
			t.Errorf("peak in flight %d, want %d", p, notificationsFetches)
		}
	})
}

func TestNotifierFetchesNothingWithoutOptIn(t *testing.T) {
	rig := newNotifyRig(t)
	rig.session("sess-1", notifyAcct)
	if _, err := (notifications.Command{Verb: "off"}).Run(rig.stateDir, rig.now, nil, notifications.InShell); err != nil {
		t.Fatal(err)
	}
	if n := rig.pass(time.Second); n != 0 {
		t.Errorf("fetched %d without opt-in", n)
	}
	if err := notifications.OptIn(rig.stateDir, rig.now); err != nil {
		t.Fatal(err)
	}
	rig.session("sess-1", notifyAcct)
	if n := rig.pass(time.Second); n != 1 {
		t.Errorf("fetched %d after opting in", n)
	}
}

func TestNotifierFetchesNothingWhileServerNotesArePaused(t *testing.T) {
	rig := newNotifyRig(t)
	rig.session("sess-1", notifyAcct)
	notifications.ServerNotes = false
	if n := rig.pass(time.Second); n != 0 {
		t.Errorf("fetched %d while server notes are paused", n)
	}
}

func TestNotifierPollsEvery30To60SecondsWithJitter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig := newNotifyRig(t)
		rig.session("sess-1", notifyAcct)
		var mu sync.Mutex
		var passes []time.Time
		load := rig.n.Deps.LoadConfig
		rig.n.Deps.LoadConfig = func() (*config.Config, error) {
			mu.Lock()
			passes = append(passes, time.Now())
			mu.Unlock()
			return load()
		}
		ctx, cancel := context.WithCancel(context.Background())
		start := time.Now()
		go rig.n.Run(ctx)
		time.Sleep(time.Hour)
		cancel()
		synctest.Wait()
		mu.Lock()
		defer mu.Unlock()
		if len(passes) < 60 || len(passes) > 120 {
			t.Fatalf("%d passes in an hour, want 60 to 120", len(passes))
		}
		waits := map[time.Duration]bool{}
		prev := start
		for _, at := range passes {
			w := at.Sub(prev)
			if w < 30*time.Second || w >= time.Minute {
				t.Errorf("waited %v between passes, want [30s, 60s)", w)
			}
			waits[w] = true
			prev = at
		}
		if len(waits) < 10 {
			t.Errorf("only %d distinct waits in %d passes: not jittered", len(waits), len(passes))
		}
	})
}

func TestNotifierRechecksARouteCachedBeforeAPolicyChange(t *testing.T) {
	rig := newNotifyRig(t)
	rig.session("sess-1", notifyAcct)
	if n := rig.pass(time.Second); n != 1 {
		t.Fatalf("fetched %d times", n)
	}
	if _, err := routing.Update(rig.stateDir, "default", routing.Expect{Account: notifyAcct}, func(s *routing.State) error {
		tm := s.Projects[0]
		p := tm.Policy
		p.Repositories, p.Revision = []string{"github.com/acme/other"}, 2
		_, err := s.ApplyRefresh(routing.Refresh{EnrollmentID: tm.EnrollmentID, Epoch: tm.Epoch, Policy: &p, At: rig.now})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n := rig.pass(0); n != 0 {
		t.Errorf("fetched %d times for a repository the project no longer admits", n)
	}
}

func TestNotifierQueuedFetchesRespectARefusalFromAnEarlierOne(t *testing.T) {
	rig := newNotifyRig(t)
	for i := range notificationsFetches + 1 {
		rig.session(fmt.Sprintf("sess-%d", i), notifyAcct)
	}
	var inFlight atomic.Int32
	all := make(chan struct{})
	rig.answer = func(notifications.Request) (notifications.Response, error) {
		if inFlight.Add(1) == notificationsFetches {
			close(all)
		}
		select {
		case <-all:
		case <-time.After(5 * time.Second):
		}
		return refuse(notifications.Throttled, time.Hour)(notifications.Request{})
	}
	if n := rig.pass(time.Second); n != notificationsFetches {
		t.Errorf("fetched %d times; want %d, then none after the host throttled", n, notificationsFetches)
	}
}

func TestNotifierRejectsAResponseForAnotherSession(t *testing.T) {
	rig := newNotifyRig(t)
	s := rig.session("sess-1", notifyAcct)
	rig.answer = func(notifications.Request) (notifications.Response, error) {
		return notifications.Response{
			Notifications: []notifications.Notification{{ID: "run-1", Type: notifications.TypeSessionScore, Harness: "agent", SessionID: "sess-other",
				CreatedAt: rig.now, SessionScore: &notifications.Score{Score: 70}}},
			NextSince: notifications.Cursor(`{"session_score":"x"}`),
		}, nil
	}
	rig.pass(time.Second)
	owner := notifications.Owner{Account: notifyAcct, Project: rig.project}
	if in, _ := notifications.ReadInbox(rig.stateDir, s, owner); len(in.Notifications) != 0 {
		t.Errorf("inbox = %+v; want another session's notification rejected", in.Notifications)
	}
	if c := notifications.ReadCursor(rig.stateDir, s, owner); c != nil {
		t.Errorf("cursor = %s; want it left alone", c)
	}
}

func TestNotifierQueuedFetchesStopWhenTheMachineOptsOut(t *testing.T) {
	rig := newNotifyRig(t)
	for i := range notificationsFetches + 1 {
		rig.session(fmt.Sprintf("sess-%d", i), notifyAcct)
	}
	var inFlight atomic.Int32
	all := make(chan struct{})
	rig.answer = func(notifications.Request) (notifications.Response, error) {
		if inFlight.Add(1) == notificationsFetches {
			if _, err := (notifications.Command{Verb: "off"}).Run(rig.stateDir, rig.now, nil, notifications.InAgent); err != nil {
				rig.t.Error(err)
			}
			close(all)
		}
		select {
		case <-all:
		case <-time.After(5 * time.Second):
		}
		return notifications.Response{}, nil
	}
	if n := rig.pass(time.Second); n != notificationsFetches {
		t.Errorf("fetched %d times; want %d, then none after terma coach off", n, notificationsFetches)
	}
}
