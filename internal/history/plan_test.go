package history

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

// checkPlanAccounting checks the promise the progress events make: one plan, before any
// session starts, and every session it counts ends in exactly one done, failed or skipped
// event of its own, or in a later team_blocked count.
func checkPlanAccounting(t *testing.T, events []ProgressEvent) *UploadPlan {
	t.Helper()
	var plan *UploadPlan
	ended := map[int]int{}
	blockedAfter := 0
	for _, ev := range events {
		switch ev.Kind {
		case ProgressPlan:
			if plan != nil {
				t.Fatal("two plan events")
			}
			plan = ev.Plan
		case ProgressSessionStart, ProgressSessionDone, ProgressSessionFailed, ProgressSessionSkipped:
			if plan == nil {
				t.Fatalf("%s for %s before the plan", ev.Kind, ev.SessionID)
			}
			if ev.Overall < 1 || ev.Overall > plan.Sessions || ev.OverallTotal != plan.Sessions {
				t.Errorf("%s for %s numbered %d of %d, plan has %d", ev.Kind, ev.SessionID, ev.Overall, ev.OverallTotal, plan.Sessions)
			}
			if ev.Kind != ProgressSessionStart {
				ended[ev.Overall]++
			}
		case ProgressRouteBlocked:
			if plan != nil {
				blockedAfter += ev.Skipped
			}
		}
	}
	if plan == nil {
		t.Fatal("no plan event")
	}
	for i, n := range ended {
		if n != 1 {
			t.Errorf("session %d ended %d times", i, n)
		}
	}
	if got := len(ended) + blockedAfter; got != plan.Sessions {
		t.Errorf("%d sessions ended and %d were blocked, plan counted %d", len(ended), blockedAfter, plan.Sessions)
	}
	return plan
}

// A team that cannot be sent to when it is planned stops whole, with its resumed sessions,
// in one issue and before anything is sent; another team of an organization that refused
// access stops when its turn comes, without its server being asked.
func TestPlanStopsATeamWholeWhenItCannotBeSent(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	repoA := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	repoB := initTestGitRepo(t, "https://github.com/org-a/repo-b.git")
	team := func(id, repo string) routing.Team {
		return routing.Team{
			EnrollmentID: "enr-" + id, TeamID: id, OrganizationID: "org-a", AuthURL: "https://auth.example.com",
			Policy: config.Policy{
				Mode: config.ModeRepo, Repositories: []string{repo}, IncludePrompts: true, IncludeToolContent: true,
				OrganizationID: "org-a", TeamID: id, AuthURL: "https://auth.example.com", FetchedAt: now,
			},
		}
	}
	st := routing.State{Account: "acc1", Teams: []routing.Team{team("team-a", "github.com/org-a/repo-a"), team("team-b", "github.com/org-a/repo-b")}}
	src := &stubHistorySource{
		source: "claude",
		files: []agents.HistoryFile{
			{SourceSystem: "claude", SessionID: "s-resume", ModTime: now.Add(-5 * time.Hour)},
			{SourceSystem: "claude", SessionID: "s-new-1", ModTime: now.Add(-4 * time.Hour)},
			{SourceSystem: "claude", SessionID: "s-new-2", ModTime: now.Add(-3 * time.Hour)},
			{SourceSystem: "claude", SessionID: "s-b", ModTime: now.Add(-3 * time.Hour)},
		},
		segments: map[string][]agents.HistorySegment{
			"s-resume": {makeNativeSegment("claude", "s-resume", repoA, "r", now.Add(-5*time.Hour))},
			"s-new-1":  {makeNativeSegment("claude", "s-new-1", repoA, "n1", now.Add(-4*time.Hour))},
			"s-new-2":  {makeNativeSegment("claude", "s-new-2", repoA, "n2", now.Add(-3*time.Hour))},
			"s-b":      {makeNativeSegment("claude", "s-b", repoB, "b", now.Add(-3*time.Hour))},
		},
	}
	run := func(t *testing.T, holdings HoldingsChecker, reload func() (routing.State, error)) (Summary, []ProgressEvent, int64) {
		t.Helper()
		stateDir := t.TempDir()
		rs := NewRouteState("acc1", "default", "enr-team-a", "team-a")
		rs.MarkInProgress("claude", "s-resume", now.Add(-time.Hour), 1, 100, time.Time{})
		if err := SaveState(stateDir, rs); err != nil {
			t.Fatal(err)
		}
		var sends atomic.Int64
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			sends.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)
		var events []ProgressEvent
		sum, err := Upload(context.Background(), Options{
			StateDir: stateDir, Profile: "default", Account: "acc1", AuthURL: "https://auth.example.com", Version: "test",
			State: st, ReloadState: reload, Sources: []agents.HistorySource{src}, Filter: relay.NewContentFilter(nil), Holdings: holdings,
			Transport:   &Transport{Version: "test", HTTP: srv.Client(), SignIn: &fakeSignIn{account: "acc1", tokens: []string{"t1"}}, BytesPerSec: 1 << 30},
			EndpointFor: func(string) string { return srv.URL },
			PlanFirst:   true,
			Now:         func() time.Time { return now },
			Progress:    func(ev ProgressEvent) { events = append(events, ev) },
		})
		if err != nil {
			t.Fatal(err)
		}
		return sum, events, sends.Load()
	}

	t.Run("recheck fails", func(t *testing.T) {
		t.Parallel()
		calls := 0
		// The first reload is team-a's plan-time recheck; every later one succeeds.
		reload := func() (routing.State, error) {
			if calls++; calls == 1 {
				return routing.State{}, errors.New("team selections changed")
			}
			return st, nil
		}
		sum, events, _ := run(t, stubHoldings{}, reload)
		plan := checkPlanAccounting(t, events)
		if len(sum.TeamIssues) != 1 || sum.TeamIssues[0].TeamID != "team-a" || sum.TeamIssues[0].Skipped != 3 || sum.SkippedSessions[SkipDeselected] != 3 {
			t.Fatalf("issues = %+v skipped = %v, want one team-a issue of all 3 sessions", sum.TeamIssues, sum.SkippedSessions)
		}
		if plan.Sessions != 1 || sum.SentSessions != 1 {
			t.Errorf("plan = %d sessions, sent %d; want team-b's one", plan.Sessions, sum.SentSessions)
		}
	})

	t.Run("organization not accessible", func(t *testing.T) {
		t.Parallel()
		lost := &api.Error{StatusCode: http.StatusForbidden, Reason: api.ReasonOrgNotAccessible, Message: "organization is not accessible"}
		var asked []string
		holdings := checkerFunc(func(team routing.Team) error {
			asked = append(asked, team.TeamID)
			return lost
		})
		sum, events, sends := run(t, holdings, nil)
		plan := checkPlanAccounting(t, events)
		if len(asked) != 1 || asked[0] != "team-a" {
			t.Errorf("holdings asked of %v, want team-a only", asked)
		}
		if sends != 0 || plan.Sessions != 0 {
			t.Errorf("sent %d requests and planned %d sessions, want none", sends, plan.Sessions)
		}
		if len(sum.TeamIssues) != 2 || sum.TeamIssues[0].Skipped != 3 || sum.TeamIssues[1].TeamID != "team-b" || sum.SkippedSessions[SkipOrgAccessLost] != 4 {
			t.Fatalf("issues = %+v skipped = %v, want team-a's 3 and team-b's 1 as org_access_lost", sum.TeamIssues, sum.SkippedSessions)
		}
	})

	// team-b's holdings check finds the organization refusing access after team-a's passed:
	// the whole organization is blocked before the plan is emitted, so neither team is in the
	// plan and nothing is attempted.
	t.Run("organization refuses a later team", func(t *testing.T) {
		t.Parallel()
		lost := &api.Error{StatusCode: http.StatusForbidden, Reason: api.ReasonOrgNotAccessible, Message: "organization is not accessible"}
		holdings := checkerFunc(func(team routing.Team) error {
			if team.TeamID == "team-b" {
				return lost
			}
			return nil
		})
		sum, events, sends := run(t, holdings, nil)
		plan := checkPlanAccounting(t, events)
		if plan.Sessions != 0 || plan.SourceBytes != 0 || sends != 0 {
			t.Errorf("planned %d sessions (%d source bytes) and sent %d requests, want none", plan.Sessions, plan.SourceBytes, sends)
		}
		if len(sum.TeamIssues) != 2 || sum.TeamIssues[0].TeamID != "team-a" || sum.TeamIssues[0].Skipped != 3 ||
			sum.TeamIssues[1].TeamID != "team-b" || sum.TeamIssues[1].Skipped != 1 {
			t.Fatalf("issues = %+v, want team-a (3) and team-b (1) in route order", sum.TeamIssues)
		}
		if sum.SkippedSessions[SkipOrgAccessLost] != 4 || sum.SentSessions != 0 {
			t.Fatalf("skipped = %v sent = %d, want all 4 sessions org_access_lost", sum.SkippedSessions, sum.SentSessions)
		}
	})
}

type checkerFunc func(team routing.Team) error

func (f checkerFunc) Check(_ context.Context, team routing.Team, _ []string) (HeldSet, error) {
	if err := f(team); err != nil {
		return HeldSet{}, err
	}
	return NewHeldSet(), nil
}

// A planned session that turns out to be in progress when its turn comes ends in a
// session_skipped event with its place in the plan.
func TestPlannedSessionSkippedDuringUploadIsReported(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	repoA := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	st := singleTeamRoutingState(now, "acc1", "org-a", "team-a", "github.com/org-a/repo-a", true, true)
	// Discovery does not mark it active; the uploader's own check, just before reading,
	// finds it changed within the window.
	src := &stubHistorySource{
		source: "claude",
		files:  []agents.HistoryFile{{SourceSystem: "claude", SessionID: "s-live", ModTime: now.Add(-10 * time.Minute)}},
		segments: map[string][]agents.HistorySegment{
			"s-live": {makeNativeSegment("claude", "s-live", repoA, "p", now.Add(-10*time.Minute))},
		},
	}
	var events []ProgressEvent
	sum, err := Upload(context.Background(), Options{
		StateDir: t.TempDir(), Profile: "default", Account: "acc1", AuthURL: "https://auth.example.com", Version: "test",
		State: st, Sources: []agents.HistorySource{src}, Filter: relay.NewContentFilter(nil), Holdings: stubHoldings{},
		Transport: &Transport{Version: "test", HTTP: http.DefaultClient, BytesPerSec: 1 << 30},
		PlanFirst: true,
		Now:       func() time.Time { return now },
		Progress:  func(ev ProgressEvent) { events = append(events, ev) },
	})
	if err != nil {
		t.Fatal(err)
	}
	plan := checkPlanAccounting(t, events)
	last := events[len(events)-1]
	if plan.Sessions != 1 || last.Kind != ProgressSessionSkipped || last.SkipReason != SkipActive || last.Overall != 1 || sum.SkippedSessions[SkipActive] != 1 {
		t.Fatalf("plan %d sessions, last event %+v, skipped %v; want the one planned session skipped as active", plan.Sessions, last, sum.SkippedSessions)
	}
}

// A zero window counts nothing as changed within it, a modification time in the future
// (clock skew, a restored file) included.
func TestChangedWithinZeroWindow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	if changedWithin(now, now.Add(time.Hour), 0) || changedWithin(now, now, 0) {
		t.Error("a zero window counted a file as changed within it")
	}
	if !changedWithin(now, now.Add(-time.Minute), time.Hour) || changedWithin(now, now.Add(-2*time.Hour), time.Hour) {
		t.Error("a one-hour window misjudged a file")
	}
}

// A server-key profile without the team's key stops the team whole while planning, in one
// send_failed issue, without asking its server what it holds.
func TestPlanStopsATeamWithoutItsServerKey(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	repoA := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	st := singleTeamRoutingState(now, "no_person", "org-a", "team-a", "github.com/org-a/repo-a", true, true)
	stateDir := t.TempDir()
	rs := NewRouteState("no_person", "default", "enr-team-a", "team-a")
	rs.MarkInProgress("claude", "s-resume", now.Add(-time.Hour), 1, 100, time.Time{})
	if err := SaveState(stateDir, rs); err != nil {
		t.Fatal(err)
	}
	src := &stubHistorySource{
		source: "claude",
		files: []agents.HistoryFile{
			{SourceSystem: "claude", SessionID: "s-resume", ModTime: now.Add(-5 * time.Hour)},
			{SourceSystem: "claude", SessionID: "s-new", ModTime: now.Add(-4 * time.Hour)},
		},
		segments: map[string][]agents.HistorySegment{
			"s-resume": {makeNativeSegment("claude", "s-resume", repoA, "r", now.Add(-5*time.Hour))},
			"s-new":    {makeNativeSegment("claude", "s-new", repoA, "n", now.Add(-4*time.Hour))},
		},
	}
	var asked []string
	var events []ProgressEvent
	sum, err := Upload(context.Background(), Options{
		StateDir: stateDir, Profile: "default", Account: "no_person", AuthURL: "https://auth.example.com", Version: "test",
		ServerKey: true, ServerKeyTeam: "team-a", ServerKeyAuthURL: "https://auth.example.com",
		ServerKeyFor: func(string) (string, error) { return "", nil },
		State:        st, Sources: []agents.HistorySource{src}, Filter: relay.NewContentFilter(nil),
		Holdings:  checkerFunc(func(team routing.Team) error { asked = append(asked, team.TeamID); return nil }),
		Transport: &Transport{Version: "test", HTTP: http.DefaultClient, BytesPerSec: 1 << 30},
		PlanFirst: true,
		Now:       func() time.Time { return now },
		Progress:  func(ev ProgressEvent) { events = append(events, ev) },
	})
	if err != nil {
		t.Fatal(err)
	}
	plan := checkPlanAccounting(t, events)
	if len(asked) != 0 || plan.Sessions != 0 {
		t.Errorf("holdings asked of %v and %d sessions planned, want neither", asked, plan.Sessions)
	}
	if len(sum.TeamIssues) != 1 || sum.TeamIssues[0].Skipped != 2 || sum.SkippedSessions[SkipSendFailed] != 2 ||
		sum.TeamIssues[0].Reason != "no server key available for this team" {
		t.Fatalf("issues = %+v skipped = %v, want one send_failed issue of both sessions", sum.TeamIssues, sum.SkippedSessions)
	}
}

type cancelDiscoverSource struct {
	*stubHistorySource
}

func (s *cancelDiscoverSource) DiscoverHistory(_ context.Context, _ agents.HistoryDiscoverOptions) ([]agents.HistoryFile, error) {
	return nil, context.Canceled
}

func TestUploadInterruptDuringDiscovery(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	st := singleTeamRoutingState(now, "acc1", "org-a", "team-a", "github.com/org-a/repo-a", true, true)
	src := &cancelDiscoverSource{stubHistorySource: &stubHistorySource{source: "claude"}}

	t.Run("plan-first stream mode marks interrupted", func(t *testing.T) {
		sum, err := Upload(context.Background(), Options{
			StateDir: t.TempDir(), Profile: "default", Account: "acc1", AuthURL: "https://auth.example.com", Version: "test",
			State: st, Sources: []agents.HistorySource{src}, Filter: relay.NewContentFilter(nil), Holdings: stubHoldings{},
			Transport: &Transport{Version: "test", HTTP: http.DefaultClient, BytesPerSec: 1 << 30},
			PlanFirst: true,
			Now:       func() time.Time { return now },
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if err.Error() != "context canceled" {
			t.Errorf("err.Error() = %q, want %q", err.Error(), "context canceled")
		}
		if !sum.Interrupted {
			t.Errorf("summary.Interrupted = false, want true when discovery is interrupted in plan-first mode")
		}
	})

	t.Run("legacy mode matches main", func(t *testing.T) {
		sum, err := Upload(context.Background(), Options{
			StateDir: t.TempDir(), Profile: "default", Account: "acc1", AuthURL: "https://auth.example.com", Version: "test",
			State: st, Sources: []agents.HistorySource{src}, Filter: relay.NewContentFilter(nil), Holdings: stubHoldings{},
			Transport: &Transport{Version: "test", HTTP: http.DefaultClient, BytesPerSec: 1 << 30},
			Now:       func() time.Time { return now },
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want wrapped context.Canceled", err)
		}
		if err.Error() != "discover claude history: context canceled" {
			t.Errorf("err.Error() = %q, want %q", err.Error(), "discover claude history: context canceled")
		}
		if sum.Interrupted {
			t.Errorf("summary.Interrupted = true, want false in legacy mode")
		}
	})
}

func TestUploadPlanFirstUnfinishedIncludesPrevFailed(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	repoA := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	repoB := initTestGitRepo(t, "https://github.com/org-b/repo-b.git")
	st := routing.State{
		Account: "acc1",
		Teams: []routing.Team{
			{
				EnrollmentID: "enr-a", TeamID: "team-a", OrganizationID: "org-a", AuthURL: "https://auth.example.com",
				Policy: config.Policy{Mode: config.ModeRepo, Repositories: []string{"github.com/org-a/repo-a"}, IncludePrompts: true, IncludeToolContent: true, OrganizationID: "org-a", TeamID: "team-a", AuthURL: "https://auth.example.com", FetchedAt: now},
			},
			{
				EnrollmentID: "enr-b", TeamID: "team-b", OrganizationID: "org-b", AuthURL: "https://auth.example.com",
				Policy: config.Policy{Mode: config.ModeRepo, Repositories: []string{"github.com/org-b/repo-b"}, IncludePrompts: true, IncludeToolContent: true, OrganizationID: "org-b", TeamID: "team-b", AuthURL: "https://auth.example.com", FetchedAt: now},
			},
		},
	}
	stateDir := t.TempDir()
	pathA := filepath.Join(t.TempDir(), "a.jsonl")
	pathB := filepath.Join(t.TempDir(), "b.jsonl")
	oldMod := now.Add(-2 * time.Hour)
	for _, p := range []string{pathA, pathB} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, oldMod, oldMod); err != nil {
			t.Fatal(err)
		}
	}
	// Team B already has a stored permanent failure from an earlier run.
	rsB := NewRouteState("acc1", "default", "enr-b", "team-b")
	rsB.MarkFailed("claude", "sess-b", now.Add(-time.Hour), "HTTP 400: bad payload", 2)
	if err := SaveState(stateDir, rsB); err != nil {
		t.Fatal(err)
	}
	src := &stubHistorySource{
		source: "claude",
		files: []agents.HistoryFile{
			{SourceSystem: "claude", SessionID: "sess-a", Path: pathA, ModTime: oldMod},
			{SourceSystem: "claude", SessionID: "sess-b", Path: pathB, ModTime: oldMod},
		},
		segments: map[string][]agents.HistorySegment{
			"sess-a": {makeNativeSegment("claude", "sess-a", repoA, "part a", oldMod)},
			"sess-b": {makeNativeSegment("claude", "sess-b", repoB, "part b", oldMod)},
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sum, err := Upload(ctx, Options{
		StateDir: stateDir, Profile: "default", Account: "acc1", AuthURL: "https://auth.example.com", Version: "test",
		State: st, Sources: []agents.HistorySource{src}, Filter: relay.NewContentFilter(nil), Holdings: stubHoldings{},
		Transport: &Transport{Version: "test", HTTP: http.DefaultClient, BytesPerSec: 1 << 30},
		PlanFirst: true,
		Now:       func() time.Time { return now },
		Progress: func(ev ProgressEvent) {
			if ev.Kind == ProgressSessionStart {
				cancel()
			}
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if !sum.Interrupted {
		t.Errorf("summary.Interrupted = false, want true")
	}
	if sum.SkippedSessions["failed_previously"] != 1 {
		t.Fatalf("skipped_sessions = %v, want failed_previously=1", sum.SkippedSessions)
	}
	if len(sum.Failed) != 1 || sum.Failed[0].SessionID != "sess-b" || !sum.Failed[0].Previously || sum.Failed[0].TeamID != "team-b" {
		t.Fatalf("summary.Failed = %+v, want team-b's stored failure sess-b (Previously=true)", sum.Failed)
	}
}

func TestUploadSplitTranscriptDeduplicatesSourceBytes(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	repoA := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	repoB := initTestGitRepo(t, "https://github.com/org-b/repo-b.git")
	st := routing.State{
		Account: "acc1",
		Teams: []routing.Team{
			{
				EnrollmentID: "enr-a", TeamID: "team-a", OrganizationID: "org-a", AuthURL: "https://auth.example.com",
				Policy: config.Policy{Mode: config.ModeRepo, Repositories: []string{"github.com/org-a/repo-a"}, IncludePrompts: true, IncludeToolContent: true, OrganizationID: "org-a", TeamID: "team-a", AuthURL: "https://auth.example.com", FetchedAt: now},
			},
			{
				EnrollmentID: "enr-b", TeamID: "team-b", OrganizationID: "org-b", AuthURL: "https://auth.example.com",
				Policy: config.Policy{Mode: config.ModeRepo, Repositories: []string{"github.com/org-b/repo-b"}, IncludePrompts: true, IncludeToolContent: true, OrganizationID: "org-b", TeamID: "team-b", AuthURL: "https://auth.example.com", FetchedAt: now},
			},
		},
	}
	transcriptPath := filepath.Join(t.TempDir(), "split.jsonl")
	payload := make([]byte, 4321)
	if err := os.WriteFile(transcriptPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	oldMod := now.Add(-4 * time.Hour)
	if err := os.Chtimes(transcriptPath, oldMod, oldMod); err != nil {
		t.Fatal(err)
	}
	src := &stubHistorySource{
		source: "claude",
		files: []agents.HistoryFile{
			{SourceSystem: "claude", SessionID: "s-split", Path: transcriptPath, ModTime: now.Add(-4 * time.Hour)},
		},
		segments: map[string][]agents.HistorySegment{
			"s-split": {
				makeNativeSegment("claude", "s-split", repoA, "part a", now.Add(-4*time.Hour)),
				makeNativeSegment("claude", "s-split", repoB, "part b", now.Add(-4*time.Hour+time.Minute)),
			},
		},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	var events []ProgressEvent
	sum, err := Upload(context.Background(), Options{
		StateDir: t.TempDir(), Profile: "default", Account: "acc1", AuthURL: "https://auth.example.com", Version: "test",
		State: st, Sources: []agents.HistorySource{src}, Filter: relay.NewContentFilter(nil), Holdings: stubHoldings{},
		Transport:   &Transport{Version: "test", HTTP: srv.Client(), SignIn: &fakeSignIn{account: "acc1", tokens: []string{"t-split"}}, BytesPerSec: 1 << 30},
		EndpointFor: func(string) string { return srv.URL },
		PlanFirst:   true,
		Now:         func() time.Time { return now },
		Progress:    func(ev ProgressEvent) { events = append(events, ev) },
	})
	if err != nil {
		t.Fatal(err)
	}
	plan := checkPlanAccounting(t, events)
	if plan.Sessions != 2 || plan.SourceBytes != int64(len(payload)) {
		t.Fatalf("plan = (sessions=%d, source_bytes=%d), want (2, %d)", plan.Sessions, plan.SourceBytes, len(payload))
	}
	var doneBytes int64
	doneCount := 0
	for _, ev := range events {
		if ev.Kind == ProgressSessionDone {
			doneCount++
			doneBytes += ev.Bytes
		}
	}
	if doneCount != 2 || sum.SentSessions != 2 || sum.SentBytes != doneBytes {
		t.Fatalf("doneCount=%d sum.SentSessions=%d sum.SentBytes=%d doneBytes=%d", doneCount, sum.SentSessions, sum.SentBytes, doneBytes)
	}
}

func TestUploadTeamBlockedAtDiscoveryEmitsRouteBlocked(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	repoA := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	st := singleTeamRoutingState(now, "acc1", "org-a", "team-a", "github.com/org-a/repo-a", true, true)
	st.Teams[0].Refusals = 1
	src := &stubHistorySource{
		source: "claude",
		files: []agents.HistoryFile{
			{SourceSystem: "claude", SessionID: "s1", ModTime: now.Add(-5 * time.Hour)},
			{SourceSystem: "claude", SessionID: "s2", ModTime: now.Add(-4 * time.Hour)},
		},
		segments: map[string][]agents.HistorySegment{
			"s1": {makeNativeSegment("claude", "s1", repoA, "one", now.Add(-5*time.Hour))},
			"s2": {makeNativeSegment("claude", "s2", repoA, "two", now.Add(-4*time.Hour))},
		},
	}
	var events []ProgressEvent
	sum, err := Upload(context.Background(), Options{
		StateDir: t.TempDir(), Profile: "default", Account: "acc1", AuthURL: "https://auth.example.com", Version: "test",
		State: st, Sources: []agents.HistorySource{src}, Filter: relay.NewContentFilter(nil), Holdings: stubHoldings{},
		Transport: &Transport{Version: "test", HTTP: http.DefaultClient, BytesPerSec: 1 << 30},
		PlanFirst: true,
		Now:       func() time.Time { return now },
		Progress:  func(ev ProgressEvent) { events = append(events, ev) },
	})
	if err != nil {
		t.Fatal(err)
	}
	plan := checkPlanAccounting(t, events)
	if plan.Sessions != 0 {
		t.Fatalf("plan.Sessions = %d, want 0", plan.Sessions)
	}
	var blocked []ProgressEvent
	discoverIdx, blockedIdx, planIdx := -1, -1, -1
	for i, ev := range events {
		switch ev.Kind {
		case ProgressDiscover:
			discoverIdx = i
		case ProgressRouteBlocked:
			blockedIdx = i
			blocked = append(blocked, ev)
		case ProgressPlan:
			planIdx = i
		}
	}
	if len(blocked) != 1 || blocked[0].TeamID != "team-a" || blocked[0].EnrollmentID != "enr-team-a" ||
		blocked[0].Phase != BlockPhaseDiscovery ||
		blocked[0].Skipped != 2 || blocked[0].SkipReason != "team_blocked:suspended" {
		t.Fatalf("blocked events = %+v, want one discovery team-a event with 2 skipped", blocked)
	}
	if discoverIdx >= blockedIdx || blockedIdx >= planIdx {
		t.Fatalf("order discover=%d blocked=%d plan=%d, want discover < blocked < plan", discoverIdx, blockedIdx, planIdx)
	}
	if len(sum.TeamIssues) != 0 {
		t.Errorf("sum.TeamIssues = %+v, want empty to preserve -o json compatibility", sum.TeamIssues)
	}
}

func TestUploadDiscoveryBlockedTwoTeamsSorted(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	repoA := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	repoB := initTestGitRepo(t, "https://github.com/org-b/repo-b.git")
	stA := singleTeamRoutingState(now, "acc1", "org-a", "team-a", "github.com/org-a/repo-a", true, true)
	stB := singleTeamRoutingState(now, "acc1", "org-b", "team-b", "github.com/org-b/repo-b", true, true)
	stA.Teams[0].Refusals = 1
	stB.Teams[0].Refusals = 1
	// Place team-b before team-a in state and discovery so emission order must come from sorting.
	st := routing.State{Account: "acc1", Teams: []routing.Team{stB.Teams[0], stA.Teams[0]}}
	src := &stubHistorySource{
		source: "claude",
		files: []agents.HistoryFile{
			{SourceSystem: "claude", SessionID: "sb1", ModTime: now.Add(-5 * time.Hour)},
			{SourceSystem: "claude", SessionID: "sa1", ModTime: now.Add(-4 * time.Hour)},
			{SourceSystem: "claude", SessionID: "sa2", ModTime: now.Add(-3 * time.Hour)},
		},
		segments: map[string][]agents.HistorySegment{
			"sb1": {makeNativeSegment("claude", "sb1", repoB, "b1", now.Add(-5*time.Hour))},
			"sa1": {makeNativeSegment("claude", "sa1", repoA, "a1", now.Add(-4*time.Hour))},
			"sa2": {makeNativeSegment("claude", "sa2", repoA, "a2", now.Add(-3*time.Hour))},
		},
	}
	for range 8 {
		var blocked []ProgressEvent
		_, err := Upload(context.Background(), Options{
			StateDir: t.TempDir(), Profile: "default", Account: "acc1", AuthURL: "https://auth.example.com", Version: "test",
			State: st, Sources: []agents.HistorySource{src}, Filter: relay.NewContentFilter(nil), Holdings: stubHoldings{},
			Transport: &Transport{Version: "test", HTTP: http.DefaultClient, BytesPerSec: 1 << 30},
			PlanFirst: true,
			Now:       func() time.Time { return now },
			Progress: func(ev ProgressEvent) {
				if ev.Kind == ProgressRouteBlocked {
					blocked = append(blocked, ev)
				}
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(blocked) != 2 ||
			blocked[0].EnrollmentID != "enr-team-a" || blocked[0].Skipped != 2 || blocked[0].Phase != BlockPhaseDiscovery ||
			blocked[1].EnrollmentID != "enr-team-b" || blocked[1].Skipped != 1 || blocked[1].Phase != BlockPhaseDiscovery {
			t.Fatalf("blocked = %+v, want [enr-team-a(2), enr-team-b(1)] in sorted enrollment_id order", blocked)
		}
	}
}

func TestUploadDiscoveryBlockedResumableOutsideSince(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	repoA := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	src := &stubHistorySource{
		source: "claude",
		files: []agents.HistoryFile{
			{SourceSystem: "claude", SessionID: "s-old-resume", ModTime: now.Add(-100 * 24 * time.Hour), OutsideSince: true},
		},
		segments: map[string][]agents.HistorySegment{
			"s-old-resume": {makeNativeSegment("claude", "s-old-resume", repoA, "old unfinished", now.Add(-100*24*time.Hour))},
		},
	}

	for _, tc := range []struct {
		name      string
		planFirst bool
	}{
		{name: "stream mode records discovery block", planFirst: true},
		{name: "legacy mode matches main without skipped segment", planFirst: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stateDir := t.TempDir()
			st := singleTeamRoutingState(now, "acc1", "org-a", "team-a", "github.com/org-a/repo-a", true, true)
			st.Teams[0].Refusals = 1
			rs := NewRouteState("acc1", "default", "enr-team-a", "team-a")
			rs.MarkInProgress("claude", "s-old-resume", now.Add(-48*time.Hour), 1, 100, time.Time{})
			if err := SaveState(stateDir, rs); err != nil {
				t.Fatal(err)
			}

			var blocked []ProgressEvent
			sum, err := Upload(context.Background(), Options{
				StateDir: stateDir, Profile: "default", Account: "acc1", AuthURL: "https://auth.example.com", Version: "test",
				State: st, Sources: []agents.HistorySource{src}, Filter: relay.NewContentFilter(nil), Holdings: stubHoldings{},
				Transport: &Transport{Version: "test", HTTP: http.DefaultClient, BytesPerSec: 1 << 30},
				PlanFirst: tc.planFirst,
				Now:       func() time.Time { return now },
				Progress: func(ev ProgressEvent) {
					if ev.Kind == ProgressRouteBlocked {
						blocked = append(blocked, ev)
					}
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if tc.planFirst {
				if len(blocked) != 1 || blocked[0].EnrollmentID != "enr-team-a" || blocked[0].Phase != BlockPhaseDiscovery ||
					blocked[0].SkipReason != "team_blocked:suspended" || blocked[0].Skipped != 1 {
					t.Fatalf("blocked = %+v, want one discovery team_blocked:suspended event skipping 1", blocked)
				}
				if sum.SkippedSegments["team_blocked:suspended"] != 1 {
					t.Errorf("SkippedSegments = %v, want team_blocked:suspended=1", sum.SkippedSegments)
				}
			} else {
				if len(blocked) != 0 {
					t.Fatalf("legacy mode emitted blocked = %+v, want none", blocked)
				}
				if len(sum.SkippedSegments) != 0 {
					t.Errorf("legacy mode SkippedSegments = %v, want empty to match main", sum.SkippedSegments)
				}
			}
			if len(sum.TeamIssues) != 0 {
				t.Errorf("TeamIssues = %+v, want empty for discovery-phase hold", sum.TeamIssues)
			}
			after, found, err := LoadState(stateDir, "acc1", "default", "enr-team-a", "team-a")
			if err != nil || !found || !after.IsInProgress(SessionKey("claude", "s-old-resume")) {
				t.Fatalf("resume state not preserved while blocked: found=%v err=%v", found, err)
			}

			// Once the team is unblocked, a second run resumes and uploads the older session.
			st.Teams[0].Refusals = 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
			defer srv.Close()
			sum2, err := Upload(context.Background(), Options{
				StateDir: stateDir, Profile: "default", Account: "acc1", AuthURL: "https://auth.example.com", Version: "test",
				State: st, Sources: []agents.HistorySource{src}, Filter: relay.NewContentFilter(nil), Holdings: stubHoldings{},
				Transport:   &Transport{Version: "test", HTTP: srv.Client(), SignIn: &fakeSignIn{tokens: []string{"tok"}, account: "acc1"}, BytesPerSec: 1 << 30},
				EndpointFor: func(string) string { return srv.URL },
				PlanFirst:   tc.planFirst,
				Now:         func() time.Time { return now },
			})
			if err != nil {
				t.Fatal(err)
			}
			if sum2.SentSessions != 1 {
				t.Errorf("second run SentSessions = %d, want 1", sum2.SentSessions)
			}
		})
	}
}

func TestUploadResumedStillUploadsWhenHoldingsFails(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	repoA := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	st := singleTeamRoutingState(now, "acc1", "org-a", "team-a", "github.com/org-a/repo-a", true, true)
	src := &stubHistorySource{
		source: "claude",
		files: []agents.HistoryFile{
			{SourceSystem: "claude", SessionID: "s-resume", ModTime: now.Add(-5 * time.Hour)},
			{SourceSystem: "claude", SessionID: "s-new", ModTime: now.Add(-4 * time.Hour)},
		},
		segments: map[string][]agents.HistorySegment{
			"s-resume": {makeNativeSegment("claude", "s-resume", repoA, "r", now.Add(-5*time.Hour))},
			"s-new":    {makeNativeSegment("claude", "s-new", repoA, "n", now.Add(-4*time.Hour))},
		},
	}

	for _, tc := range []struct {
		name      string
		planFirst bool
	}{
		{name: "legacy mode", planFirst: false},
		{name: "stream mode", planFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stateDir := t.TempDir()
			rs := NewRouteState("acc1", "default", "enr-team-a", "team-a")
			rs.MarkInProgress("claude", "s-resume", now.Add(-time.Hour), 1, 100, time.Time{})
			if err := SaveState(stateDir, rs); err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			}))
			defer srv.Close()
			var events []ProgressEvent
			sum, err := Upload(context.Background(), Options{
				StateDir: stateDir, Profile: "default", Account: "acc1", AuthURL: "https://auth.example.com", Version: "test",
				State: st, Sources: []agents.HistorySource{src}, Filter: relay.NewContentFilter(nil),
				Holdings:    checkerFunc(func(routing.Team) error { return errors.New("backend 503") }),
				Transport:   &Transport{Version: "test", HTTP: srv.Client(), SignIn: &fakeSignIn{account: "acc1", tokens: []string{"t1"}}, BytesPerSec: 1 << 30},
				EndpointFor: func(string) string { return srv.URL },
				PlanFirst:   tc.planFirst,
				Now:         func() time.Time { return now },
				Progress:    func(ev ProgressEvent) { events = append(events, ev) },
			})
			if err != nil {
				t.Fatal(err)
			}
			if sum.SentSessions != 1 {
				t.Errorf("SentSessions = %d, want 1 (resumed session uploads even when holdings fails)", sum.SentSessions)
			}
			if len(sum.TeamIssues) != 1 || sum.TeamIssues[0].Skipped != 1 || sum.SkippedSessions[SkipHoldingsFailed] != 1 {
				t.Fatalf("issues = %+v skipped = %v, want 1 TeamIssue skipping only the 1 new candidate", sum.TeamIssues, sum.SkippedSessions)
			}
			if tc.planFirst {
				plan := checkPlanAccounting(t, events)
				if plan.Sessions != 1 {
					t.Errorf("plan.Sessions = %d, want 1 (the resumed session)", plan.Sessions)
				}
			}
		})
	}
}

func TestUploadLateCancelAfterAllWorkDoneIsNotInterrupted(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	repoA := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	repoB := initTestGitRepo(t, "https://github.com/org-b/repo-b.git")
	stA := singleTeamRoutingState(now, "acc1", "org-a", "team-a", "github.com/org-a/repo-a", true, true)
	stB := singleTeamRoutingState(now, "acc1", "org-b", "team-b", "github.com/org-b/repo-b", true, true)
	st := routing.State{Account: "acc1", Teams: []routing.Team{stA.Teams[0], stB.Teams[0]}}
	src := &stubHistorySource{
		source: "claude",
		files: []agents.HistoryFile{
			{SourceSystem: "claude", SessionID: "sa1", ModTime: now.Add(-4 * time.Hour)},
			{SourceSystem: "claude", SessionID: "sb1", ModTime: now.Add(-3 * time.Hour)},
		},
		segments: map[string][]agents.HistorySegment{
			"sa1": {makeNativeSegment("claude", "sa1", repoA, "a", now.Add(-4*time.Hour))},
			"sb1": {makeNativeSegment("claude", "sb1", repoB, "b", now.Add(-3*time.Hour))},
		},
	}
	// Team B's only session is already held, so team B has nothing to upload after team A finishes.
	holdings := holdingsFunc(func(_ context.Context, team routing.Team, _ []string) (HeldSet, error) {
		hs := NewHeldSet()
		if team.TeamID == "team-b" {
			hs.Add("claude", "sb1")
		}
		return hs, nil
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var events []ProgressEvent
	sum, err := Upload(ctx, Options{
		StateDir: t.TempDir(), Profile: "default", Account: "acc1", AuthURL: "https://auth.example.com", Version: "test",
		State: st, Sources: []agents.HistorySource{src}, Filter: relay.NewContentFilter(nil), Holdings: holdings,
		Transport:   &Transport{Version: "test", HTTP: srv.Client(), SignIn: &fakeSignIn{account: "acc1", tokens: []string{"t1"}}, BytesPerSec: 1 << 30},
		EndpointFor: func(string) string { return srv.URL },
		PlanFirst:   true,
		Now:         func() time.Time { return now },
		Progress: func(ev ProgressEvent) {
			events = append(events, ev)
			if ev.Kind == ProgressSessionDone {
				cancel()
			}
		},
	})
	if err != nil {
		t.Fatalf("err = %v, want nil when cancel arrives with no upload remaining", err)
	}
	if sum.Interrupted {
		t.Errorf("sum.Interrupted = true, want false when no upload remained for team B")
	}
	if sum.SentSessions != 1 {
		t.Errorf("sum.SentSessions = %d, want 1", sum.SentSessions)
	}
	plan := checkPlanAccounting(t, events)
	if plan.Sessions != 1 {
		t.Errorf("plan.Sessions = %d, want 1", plan.Sessions)
	}
}

type holdingsFunc func(context.Context, routing.Team, []string) (HeldSet, error)

func (f holdingsFunc) Check(ctx context.Context, team routing.Team, ids []string) (HeldSet, error) {
	return f(ctx, team, ids)
}

func TestUploadSignInLostPaths(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	repoA := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	st := singleTeamRoutingState(now, "acc1", "org-a", "team-a", "github.com/org-a/repo-a", true, true)
	makeSrc := func() *stubHistorySource {
		return &stubHistorySource{
			source: "claude",
			files:  []agents.HistoryFile{{SourceSystem: "claude", SessionID: "s1", ModTime: now.Add(-4 * time.Hour)}},
			segments: map[string][]agents.HistorySegment{
				"s1": {makeNativeSegment("claude", "s1", repoA, "p", now.Add(-4*time.Hour))},
			},
		}
	}

	t.Run("holdings returns ErrNotLoggedIn in stream mode", func(t *testing.T) {
		t.Parallel()
		_, err := Upload(context.Background(), Options{
			StateDir: t.TempDir(), Profile: "default", Account: "acc1", AuthURL: "https://auth.example.com", Version: "test",
			State: st, Sources: []agents.HistorySource{makeSrc()}, Filter: relay.NewContentFilter(nil),
			Holdings:         checkerFunc(func(routing.Team) error { return auth.ErrNotLoggedIn }),
			Transport:        &Transport{Version: "test", HTTP: http.DefaultClient, BytesPerSec: 1 << 30},
			PlanFirst:        true,
			FailOnSignInLost: true,
			Now:              func() time.Time { return now },
		})
		if _, ok := errors.AsType[*SignInLostError](err); !ok {
			t.Fatalf("err = %v, want *SignInLostError", err)
		}
	})

	t.Run("holdings returns ErrNotLoggedIn with replacement sign-in is not SignInLostError", func(t *testing.T) {
		t.Parallel()
		sum, err := Upload(context.Background(), Options{
			StateDir: t.TempDir(), Profile: "default", Account: "acc1", AuthURL: "https://auth.example.com", Version: "test",
			State: st, Sources: []agents.HistorySource{makeSrc()}, Filter: relay.NewContentFilter(nil),
			Holdings:         checkerFunc(func(routing.Team) error { return auth.ErrNotLoggedIn }),
			Transport:        &Transport{Version: "test", HTTP: http.DefaultClient, BytesPerSec: 1 << 30},
			PlanFirst:        true,
			FailOnSignInLost: true,
			CheckSignInLost:  func(context.Context, string) error { return nil },
			Now:              func() time.Time { return now },
		})
		if err != nil {
			t.Fatalf("err = %v, want nil (holdings_check_failed, not SignInLostError)", err)
		}
		if len(sum.TeamIssues) != 1 || sum.SkippedSessions[SkipHoldingsFailed] != 1 {
			t.Fatalf("issues = %+v skipped = %v, want 1 holdings_check_failed issue", sum.TeamIssues, sum.SkippedSessions)
		}
	})

	t.Run("holdings returns ErrNotLoggedIn in non-stream mode keeps main TeamIssue", func(t *testing.T) {
		t.Parallel()
		sum, err := Upload(context.Background(), Options{
			StateDir: t.TempDir(), Profile: "default", Account: "acc1", AuthURL: "https://auth.example.com", Version: "test",
			State: st, Sources: []agents.HistorySource{makeSrc()}, Filter: relay.NewContentFilter(nil),
			Holdings:  checkerFunc(func(routing.Team) error { return auth.ErrNotLoggedIn }),
			Transport: &Transport{Version: "test", HTTP: http.DefaultClient, BytesPerSec: 1 << 30},
			Now:       func() time.Time { return now },
		})
		if err != nil {
			t.Fatalf("err = %v, want nil with TeamIssue", err)
		}
		if len(sum.TeamIssues) != 1 || !strings.Contains(sum.TeamIssues[0].Reason, "holdings check failed") || sum.SkippedSessions[SkipHoldingsFailed] != 1 {
			t.Fatalf("issues = %+v skipped = %v, want holdings check failed issue", sum.TeamIssues, sum.SkippedSessions)
		}
	})

	t.Run("recheck returns ErrNotLoggedIn in stream mode", func(t *testing.T) {
		t.Parallel()
		calls := 0
		_, err := Upload(context.Background(), Options{
			StateDir: t.TempDir(), Profile: "default", Account: "acc1", AuthURL: "https://auth.example.com", Version: "test",
			State: st, Sources: []agents.HistorySource{makeSrc()}, Filter: relay.NewContentFilter(nil),
			Holdings: stubHoldings{},
			ReloadState: func() (routing.State, error) {
				calls++
				if calls == 1 {
					return st, nil
				}
				return routing.State{}, auth.ErrNotLoggedIn
			},
			Transport:        &Transport{Version: "test", HTTP: http.DefaultClient, BytesPerSec: 1 << 30},
			PlanFirst:        true,
			FailOnSignInLost: true,
			Now:              func() time.Time { return now },
		})
		if _, ok := errors.AsType[*SignInLostError](err); !ok {
			t.Fatalf("err = %v, want *SignInLostError", err)
		}
	})

	t.Run("recheck returns ErrNotLoggedIn in non-stream mode keeps deselected TeamIssue", func(t *testing.T) {
		t.Parallel()
		calls := 0
		sum, err := Upload(context.Background(), Options{
			StateDir: t.TempDir(), Profile: "default", Account: "acc1", AuthURL: "https://auth.example.com", Version: "test",
			State: st, Sources: []agents.HistorySource{makeSrc()}, Filter: relay.NewContentFilter(nil),
			Holdings: stubHoldings{},
			ReloadState: func() (routing.State, error) {
				calls++
				if calls == 1 {
					return st, nil
				}
				return routing.State{}, auth.ErrNotLoggedIn
			},
			Transport: &Transport{Version: "test", HTTP: http.DefaultClient, BytesPerSec: 1 << 30},
			Now:       func() time.Time { return now },
		})
		if err != nil {
			t.Fatalf("err = %v, want nil with deselected TeamIssue", err)
		}
		if len(sum.TeamIssues) != 1 || sum.SkippedSessions[SkipDeselected] != 1 {
			t.Fatalf("issues = %+v skipped = %v, want 1 deselected TeamIssue", sum.TeamIssues, sum.SkippedSessions)
		}
	})

	t.Run("send has missing token in stream mode with sign-in lost", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()
		_, err := Upload(context.Background(), Options{
			StateDir: t.TempDir(), Profile: "default", Account: "acc1", AuthURL: "https://auth.example.com", Version: "test",
			State: st, Sources: []agents.HistorySource{makeSrc()}, Filter: relay.NewContentFilter(nil),
			Holdings: stubHoldings{},
			Transport: &Transport{
				Version:     "test",
				HTTP:        srv.Client(),
				SignIn:      &fakeSignIn{account: "acc1"},
				BytesPerSec: 1 << 30,
			},
			PlanFirst:        true,
			FailOnSignInLost: true,
			CheckSignInLost:  func(context.Context, string) error { return &SignInLostError{Err: auth.ErrNotLoggedIn} },
			EndpointFor:      func(string) string { return srv.URL },
			Now:              func() time.Time { return now },
		})
		if _, ok := errors.AsType[*SignInLostError](err); !ok {
			t.Fatalf("err = %v, want *SignInLostError", err)
		}
	})

	t.Run("send has missing token without sign-in loss is not mapped to SignInLostError", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()
		sum, err := Upload(context.Background(), Options{
			StateDir: t.TempDir(), Profile: "default", Account: "acc1", AuthURL: "https://auth.example.com", Version: "test",
			State: st, Sources: []agents.HistorySource{makeSrc()}, Filter: relay.NewContentFilter(nil),
			Holdings: stubHoldings{},
			Transport: &Transport{
				Version:        "test",
				HTTP:           srv.Client(),
				SignIn:         &fakeSignIn{account: "acc1"},
				BytesPerSec:    1 << 30,
				InitialBackoff: time.Millisecond,
				MaxRetries:     1,
			},
			PlanFirst:        true,
			FailOnSignInLost: true,
			CheckSignInLost:  func(context.Context, string) error { return nil },
			EndpointFor:      func(string) string { return srv.URL },
			Now:              func() time.Time { return now },
		})
		if err != nil {
			t.Fatalf("err = %v, want nil (send_failed TeamIssue, not SignInLostError)", err)
		}
		if len(sum.TeamIssues) != 1 || sum.SkippedSessions[SkipSendFailed] != 1 {
			t.Fatalf("issues = %+v skipped = %v, want 1 send_failed TeamIssue", sum.TeamIssues, sum.SkippedSessions)
		}
	})
}
