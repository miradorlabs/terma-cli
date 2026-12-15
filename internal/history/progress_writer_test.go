package history

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func TestProgressWriterIsCumulativeWithinAJobAndReportsWireRate(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	s, err := OpenStoreForUpload(stateDir, "acc1", "default")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	clock := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	var wire int64
	read := func() backfillmeta.Status {
		t.Helper()
		st, ok, err := s.ReadBackfillStatus(context.Background())
		if err != nil || !ok {
			t.Fatalf("status ok=%v err=%v", ok, err)
		}
		return st
	}

	p := newProgressWriter(s, backfillmeta.Job{Generation: 5, FirstGeneration: 5}, 1, now, func() int64 { return wire })
	p.observe(&Summary{SentSessions: 2, SentBytes: 10}, 7, true)
	wire = 4000
	clock = clock.Add(2 * time.Second)
	p.tick()
	if st := read(); st.SessionsDone != 2 || st.SessionsRemaining != 7 || st.WireBytesSent != 4000 || st.CurrentRateBps != 2000 {
		t.Fatalf("first run status = %+v, want 2 done, 7 remaining, 4000 wire bytes at 2000 B/s", st)
	}
	p.setPause(PauseStateOffline)
	if st := read(); st.State != backfillmeta.StateOffline {
		t.Fatalf("state = %q, want offline", st.State)
	}
	p.setPause(PauseStateRunning)
	if st := read(); st.State != backfillmeta.StateRunning {
		t.Fatalf("state = %q, want running again", st.State)
	}

	wire = 0
	again := newProgressWriter(s, backfillmeta.Job{Generation: 5, FirstGeneration: 5}, 2, now, func() int64 { return wire })
	again.observe(&Summary{SentSessions: 1, SentBytes: 5, Failed: []FailedSession{{Previously: true}, {}}}, 3, true)
	if st := read(); st.SessionsDone != 3 || st.BytesSent != 15 || st.SessionsFailed != 1 || st.WireBytesSent != 4000 {
		t.Fatalf("same job after a restart = %+v, want counts carried over", st)
	}

	resumed := newProgressWriter(s, backfillmeta.Job{Generation: 6, FirstGeneration: 5}, 3, now, nil)
	resumed.observe(&Summary{SentSessions: 1}, -1, true)
	if st := read(); st.SessionsDone != 4 || st.WireBytesSent != 4000 || st.SessionsRemaining != 3 {
		t.Fatalf("after pause and resume = %+v, want counts and remaining carried over", st)
	}

	done := read()
	done.State = backfillmeta.StateComplete
	if err := s.WriteBackfillStatus(context.Background(), done); err != nil {
		t.Fatal(err)
	}
	fresh := newProgressWriter(s, backfillmeta.Job{Generation: 7, FirstGeneration: 7}, 4, now, nil)
	fresh.observe(&Summary{SentSessions: 1}, 0, true)
	if st := read(); st.SessionsDone != 1 || st.WireBytesSent != 0 {
		t.Fatalf("new job after a completed one = %+v, want counts restarted", st)
	}
}

func TestSupervisedWavesReportRemainingSessions(t *testing.T) {
	t.Parallel()
	repo := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	base := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := base
	srv, _ := orderServer(t)
	stateDir := t.TempDir()
	opts := uploadOpts(stateDir, singleProjectRoutingState(base, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true), srv, base, numberedSessions(repo, 3, base))
	opts.Now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		clock = clock.Add(3 * time.Second)
		return clock
	}
	opts.Supervised, opts.JobGeneration = true, 1
	var remaining []int
	done := 0
	opts.Progress = func(ev ProgressEvent) {
		if ev.Kind != ProgressSessionDone {
			return
		}
		if done++; done == 2 {
			st, ok, err := ReadBackfillStatus(context.Background(), stateDir, "acc1", "default")
			if err != nil || !ok {
				t.Errorf("status ok=%v err=%v", ok, err)
				return
			}
			remaining = append(remaining, st.SessionsRemaining)
		}
	}
	sum, err := Upload(context.Background(), opts)
	if err != nil || sum.SentSessions != 3 {
		t.Fatalf("sent=%d err=%v", sum.SentSessions, err)
	}
	if len(remaining) != 1 || remaining[0] != 2 {
		t.Fatalf("remaining after the first session = %v, want [2]", remaining)
	}
	st, ok, err := ReadBackfillStatus(context.Background(), stateDir, "acc1", "default")
	if err != nil || !ok || st.SessionsDone != 3 || st.WireBytesSent == 0 {
		t.Fatalf("final status = %+v ok=%v err=%v, want 3 done and wire bytes counted", st, ok, err)
	}
}

func TestWaveProgressExcludesPreviouslySettledSessionsAtLookup(t *testing.T) {
	now := time.Now()
	repo := initTestGitRepo(t, confRemoteA)
	src := numberedSessions(repo, 20, now)
	srv, _ := captureServer(t)
	opts := uploadOpts(t.TempDir(), twoOrgState(now, false), srv, now, src)
	sum, err := Upload(t.Context(), opts)
	if err != nil || sum.SentSessions != 20 {
		t.Fatalf("first upload: %+v err=%v", sum, err)
	}
	opts.Supervised = true
	opts.JobGeneration = 1
	previous := NewRouteState(opts.Account, opts.Profile, "enr-b", "project-b")
	previous.MarkFailed("claude", "s-22", now, "declined", 1)
	if err := SaveState(opts.StateDir, previous); err != nil {
		t.Fatal(err)
	}
	src = numberedSessions(repo, 22, now)
	src.segments["s-22"][0].Cwd = initTestGitRepo(t, confRemoteB)
	opts.Sources = []agents.HistorySource{src}
	opts.Holdings = holdingsFunc(func(ctx context.Context, _ routing.Project, ids []string) (HeldSet, error) {
		st, found, err := ReadBackfillStatus(ctx, opts.StateDir, opts.Account, opts.Profile)
		if err != nil || !found || st.SessionsRemaining != 1 || len(ids) != 1 || ids[0] != "s-21" {
			t.Errorf("status during lookup: %+v, IDs=%v, err=%v", st, ids, err)
		}
		return NewHeldSet(), nil
	})
	sum, err = Upload(t.Context(), opts)
	if err != nil || sum.SentSessions != 1 || sum.SkippedSessions[SkipAlreadyDone] != 20 || sum.SkippedSessions[SkipFailedPreviously] != 1 {
		t.Fatalf("repeat upload: %+v err=%v", sum, err)
	}
}

func TestWaveProgressExcludesSettledSessionsInLaterWaves(t *testing.T) {
	now := time.Now()
	src := numberedSessions(initTestGitRepo(t, confRemoteA), defaultWaveFamilies+3, now)
	srv, _ := captureServer(t)
	opts := uploadOpts(t.TempDir(), twoOrgState(now, false), srv, now, src)
	opts.Supervised, opts.JobGeneration = true, 1
	previous := NewRouteState(opts.Account, opts.Profile, "enr-a", "project-a")
	for _, f := range src.files[1 : len(src.files)-2] {
		previous.MarkDone(f.SourceSystem, f.SessionID, now, 1, 1)
	}
	previous.MarkFailed("claude", src.files[len(src.files)-2].SessionID, now, "declined", 1)
	if err := SaveState(opts.StateDir, previous); err != nil {
		t.Fatal(err)
	}
	want := 2
	opts.Holdings = holdingsFunc(func(ctx context.Context, _ routing.Project, ids []string) (HeldSet, error) {
		st, found, err := ReadBackfillStatus(ctx, opts.StateDir, opts.Account, opts.Profile)
		if err != nil || !found || st.SessionsRemaining != want || len(ids) != 1 {
			t.Errorf("expected %d left: status=%+v IDs=%v err=%v", want, st, ids, err)
		}
		want--
		return NewHeldSet(), nil
	})
	sum, err := Upload(t.Context(), opts)
	if err != nil || want != 0 || sum.SentSessions != 2 || sum.SkippedSessions[SkipAlreadyDone] != defaultWaveFamilies || sum.SkippedSessions[SkipFailedPreviously] != 1 {
		t.Fatalf("repeat across waves: %+v err=%v", sum, err)
	}
}

func TestPendingByWaveExcludesKnownSkips(t *testing.T) {
	files := []agents.HistoryFile{
		{SourceSystem: "claude", SessionID: "active", Active: true},
		{SourceSystem: "claude", SessionID: "child", ParentSessionID: "active"},
		{SourceSystem: "claude", SessionID: "old", OutsideSince: true},
		{SourceSystem: "claude", SessionID: "resume", OutsideSince: true},
		{SourceSystem: "claude", SessionID: "new"},
	}
	waves := [][]historyFamily{{{files: files[:2]}}, {{files: files[2:]}}}
	resume := map[string]bool{SessionKey("claude", "resume"): true}
	if got := (&Options{}).pendingByWave(waves, nil, resume); got[0] != 2 || got[1] != 2 || got[2] != 0 {
		t.Errorf("remaining = %v, want [2 2 0]", got)
	}
}
