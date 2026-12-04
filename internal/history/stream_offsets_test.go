package history

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

type offsetSource struct {
	consentingSource
	opts     agents.HistoryReadOptions
	offsets  []map[string]int64
	admitted map[string]bool
	probe    []string
}

func (s *offsetSource) ReadHistory(ctx context.Context, file agents.HistoryFile, opts agents.HistoryReadOptions, emit func(agents.HistorySegment) error) error {
	if !opts.IncludeSupplemental {
		return s.consentingSource.ReadHistory(ctx, file, opts, emit)
	}
	s.opts = opts
	for _, p := range s.probe {
		s.admitted[p] = opts.AdmitPath != nil && opts.AdmitPath(filepath.Dir(p), p, false)
	}
	i := 0
	return s.consentingSource.ReadHistory(ctx, file, opts, func(seg agents.HistorySegment) error {
		seg.StreamOffsets = s.offsets[min(i, len(s.offsets)-1)]
		i++
		return emit(seg)
	})
}

func TestUploadRecordsStreamOffsetsAndPassesItsBoundaries(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	repoA := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	repoB := initTestGitRepo(t, "https://github.com/org-b/repo-b.git")
	st := singleProjectRoutingState(now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true)
	old := now.Add(-5 * time.Hour)
	seg := supplementalSegment(repoA, old, supplementalRecord(semconv.TermaSessionStartEvent, old, nil))
	other := supplementalSegment(repoB, old, supplementalRecord(semconv.TermaSessionStartEvent, old, nil))
	src := &offsetSource{admitted: map[string]bool{}, probe: []string{filepath.Join(repoA, "a.go"), filepath.Join(repoB, "b.go")}}
	for _, p := range src.probe {
		if err := os.WriteFile(p, []byte("made-up\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	src.source = "agentx"
	src.files = []agents.HistoryFile{{SourceSystem: "agentx", SessionID: "s1", ModTime: old}}
	src.segments = map[string][]agents.HistorySegment{"s1": {seg, other, seg}}
	src.offsets = []map[string]int64{{"": 10}, {"": 999, "c": 999}, {"": 30, "c": 5}}
	srv, _ := captureServer(t)
	stateDir := t.TempDir()
	opts := uploadOpts(stateDir, st, srv, now, src)
	opts.ConsentFor = selectedAgents("agentx")
	if _, err := Upload(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if !src.opts.MaxRecordTime.IsZero() {
		t.Errorf("a first upload capped records at %v", src.opts.MaxRecordTime)
	}
	if !src.admitted[src.probe[0]] || src.admitted[src.probe[1]] {
		t.Errorf("admitted %v, want only the routed repository's path", src.admitted)
	}
	got, ok := DoneBoundary(stateDir, "acc1", "default", "enr-project-a", "agentx", "s1")
	if !ok || !maps.Equal(got, map[string]int64{"": 30, "c": 5}) {
		t.Fatalf("done offsets %v, %v; want the max over the segments sent to this project", got, ok)
	}
	if _, ok := DoneBoundary(stateDir, "acc1", "default", "enr-project-a", "agentx", "s2"); ok {
		t.Error("offsets for a session never uploaded")
	}
	if _, ok := DoneBoundary(stateDir, "acc2", "default", "enr-project-a", "agentx", "s1"); ok {
		t.Error("offsets read under another account")
	}
}

func TestAResumedUploadCapsRecordsAtTheFirstAttempt(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	repoA := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	st := singleProjectRoutingState(now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true)
	old := now.Add(-5 * time.Hour)
	src := &offsetSource{admitted: map[string]bool{}, offsets: []map[string]int64{{"": 7}}}
	src.source = "agentx"
	src.files = []agents.HistoryFile{{SourceSystem: "agentx", SessionID: "s1", ModTime: old}}
	src.segments = map[string][]agents.HistorySegment{"s1": {supplementalSegment(repoA, old.Add(-time.Hour), supplementalRecord(semconv.TermaSessionStartEvent, old.Add(-time.Hour), nil))}}
	stateDir := t.TempDir()
	rs := NewRouteState("acc1", "default", "enr-project-a", "project-a")
	rs.MarkInProgress("agentx", "s1", old, 1, 1, old.Add(-30*time.Minute))
	if err := SaveState(stateDir, rs); err != nil {
		t.Fatal(err)
	}
	srv, _ := captureServer(t)
	opts := uploadOpts(stateDir, st, srv, now, src)
	opts.ConsentFor = selectedAgents("agentx")
	if _, err := Upload(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if want := old.Add(-30 * time.Minute); !src.opts.MaxRecordTime.Equal(want) {
		t.Fatalf("max record time %v, want the first attempt's %v", src.opts.MaxRecordTime, want)
	}
}

func TestAFullyFilteredSegmentStillMovesTheOffset(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	repoA := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	st := singleProjectRoutingState(now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", false, false)
	old := now.Add(-5 * time.Hour)
	start := supplementalSegment(repoA, old, supplementalRecord(semconv.TermaSessionStartEvent, old, nil))
	reply := supplementalSegment(repoA, old, supplementalRecord(semconv.TermaAssistantMessageEvent, old, nil))
	src := &offsetSource{admitted: map[string]bool{}, offsets: []map[string]int64{{"": 10}, {"": 40}}}
	src.source = "agentx"
	src.files = []agents.HistoryFile{{SourceSystem: "agentx", SessionID: "s1", ModTime: old}}
	src.segments = map[string][]agents.HistorySegment{"s1": {start, reply}}
	srv, _ := captureServer(t)
	stateDir := t.TempDir()
	opts := uploadOpts(stateDir, st, srv, now, src)
	opts.ConsentFor = selectedAgents("agentx")
	if _, err := Upload(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if got, ok := DoneBoundary(stateDir, "acc1", "default", "enr-project-a", "agentx", "s1"); !ok || got[""] != 40 {
		t.Fatalf("done offsets %v, %v; want past the reply the policy withheld", got, ok)
	}
}

func TestASessionWithOffsetsIsSavedBeforeTheBatchFills(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	st := RouteState{Account: "acc1", Profile: "default", Enrollment: "enr-a", ProjectID: "p-a"}
	sum := newSummary(false)
	b := &routeBucket{project: routing.Project{EnrollmentID: "enr-a", ProjectID: "p-a"}, label: "a"}
	l := newRouteLedger(Options{StateDir: stateDir}, &st, b, func(ProgressEvent) {}, map[string]string{}, &sum)
	at := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	plain := &routeSessionPlan{key: SessionKey("claude", "plain"), file: agents.HistoryFile{SourceSystem: "claude", SessionID: "plain"}}
	if err := l.done(plain, 1, 2, 1, 1, nil, at); err != nil {
		t.Fatal(err)
	}
	if _, ok := DoneBoundary(stateDir, "acc1", "default", "enr-a", "claude", "plain"); ok {
		t.Fatal("a session without offsets has a boundary")
	}
	sp := &routeSessionPlan{key: SessionKey("muse", "s1"), file: agents.HistoryFile{SourceSystem: "muse", SessionID: "s1"}}
	if err := l.done(sp, 2, 2, 1, 1, map[string]int64{"": 42}, at); err != nil {
		t.Fatal(err)
	}
	got, ok := DoneBoundary(stateDir, "acc1", "default", "enr-a", "muse", "s1")
	if !ok || got[""] != 42 {
		t.Fatalf("boundary %v, %v before a flush; want it on disk at once so live hooks skip what history sent", got, ok)
	}
}
