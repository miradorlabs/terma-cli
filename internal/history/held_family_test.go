package history

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

type heldFamilyCase struct {
	name      string
	files     []agents.HistoryFile
	held      []string
	done      []string
	resuming  []string
	failed    []string
	retry     bool
	wantSent  []string
	wantHeld  int
	wantAsked []string
}

func runHeldFamilyCase(t *testing.T, tc heldFamilyCase, planFirst bool) {
	t.Helper()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	repoA := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	st := singleProjectRoutingState(now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true)
	src := &parentProbeSource{present: map[string]bool{}}
	src.source = "agentx"
	src.files = tc.files
	src.segments = map[string][]agents.HistorySegment{}
	for _, f := range tc.files {
		seg := supplementalSegment(repoA, f.ModTime, supplementalRecord(semconv.TermaSessionStartEvent, f.ModTime, nil))
		seg.SessionID = f.SessionID
		src.segments[f.SessionID] = []agents.HistorySegment{seg}
	}
	stateDir := t.TempDir()
	if len(tc.done)+len(tc.resuming)+len(tc.failed) > 0 {
		rs := NewRouteState("acc1", "default", "enr-project-a", "project-a")
		for _, id := range tc.done {
			rs.MarkDone("agentx", id, now.Add(-time.Hour), 1, 10)
		}
		for _, id := range tc.resuming {
			rs.MarkInProgress("agentx", id, now.Add(-time.Hour), 1, 10)
		}
		for _, id := range tc.failed {
			rs.MarkFailed("agentx", id, now.Add(-time.Hour), "made-up rejection", 1)
		}
		if err := SaveState(stateDir, rs); err != nil {
			t.Fatal(err)
		}
	}
	held := NewHeldSet()
	for _, id := range tc.held {
		held.Add("agentx", id)
	}
	var mu sync.Mutex
	asked := map[string][]string{}
	var sent []string
	src.onRead = func(id string) {
		mu.Lock()
		sent = append(sent, id)
		mu.Unlock()
	}
	srv, _ := captureServer(t)
	opts := uploadOpts(stateDir, st, srv, now, src)
	opts.PlanFirst, opts.ConsentFor, opts.RetryFailed = planFirst, selectedAgents("agentx"), tc.retry
	opts.Since = now.Add(-48 * time.Hour)
	opts.Holdings = stubHoldings{heldByProject: map[string]HeldSet{"project-a": held}, mu: &mu, calls: &asked}
	sum, err := Upload(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(sent)
	if !slices.Equal(sent, tc.wantSent) || sum.SkippedSessions[SkipAlreadyHeld] != tc.wantHeld {
		t.Errorf("plan first %v: uploaded %v, already_held %d; want %v, %d (summary %+v)", planFirst, sent, sum.SkippedSessions[SkipAlreadyHeld], tc.wantSent, tc.wantHeld, sum)
	}
	if slices.Contains(tc.done, "parent") && slices.Contains(tc.wantSent, "child") && !src.present["child"] {
		t.Errorf("plan first %v: the resumed child did not see its parent as present", planFirst)
	}
	for _, id := range tc.wantAsked {
		if !slices.Contains(asked["project-a"], id) {
			t.Errorf("plan first %v: holdings asked %v, want %s among them", planFirst, asked["project-a"], id)
		}
	}
}

func TestAChildFoldedIntoAHeldParentIsAlreadyHeld(t *testing.T) {
	old := time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC)
	file := func(id, parent string, oneWay bool, mod time.Time) agents.HistoryFile {
		return agents.HistoryFile{SourceSystem: "agentx", SessionID: id, ParentSessionID: parent, OneWayParent: oneWay, ModTime: mod}
	}
	outside := file("parent", "", false, old.Add(-30*24*time.Hour))
	outside.OutsideSince = true
	for _, tc := range []heldFamilyCase{
		{
			name:  "parent held live or from a cleared run",
			files: []agents.HistoryFile{file("parent", "", false, old), file("child", "parent", false, old), file("grandchild", "child", false, old)},
			held:  []string{"parent"}, wantHeld: 3, wantAsked: []string{"parent"},
		},
		{
			name:  "parent uploaded here before an interruption",
			files: []agents.HistoryFile{file("parent", "", false, old), file("child", "parent", false, old)},
			held:  []string{"parent"}, done: []string{"parent"}, wantSent: []string{"child"},
		},
		{
			name:  "parent part-sent here before an interruption",
			files: []agents.HistoryFile{file("parent", "", false, old), file("child", "parent", false, old)},
			held:  []string{"parent"}, resuming: []string{"parent"}, wantSent: []string{"child", "parent"},
		},
		{
			name:  "parent failed here and retried",
			files: []agents.HistoryFile{file("parent", "", false, old), file("child", "parent", false, old)},
			held:  []string{"parent"}, failed: []string{"parent"}, retry: true, wantSent: []string{"child", "parent"},
		},
		{
			name:  "parent held and outside --since",
			files: []agents.HistoryFile{outside, file("child", "parent", false, old)},
			held:  []string{"parent"}, wantHeld: 1, wantAsked: []string{"parent"},
		},
		{
			name:  "a fork of a held session",
			files: []agents.HistoryFile{file("fork", "parent", true, old)},
			held:  []string{"parent"}, wantSent: []string{"fork"},
		},
		{
			name:     "a parent loop",
			files:    []agents.HistoryFile{file("a", "b", false, old), file("b", "a", false, old)},
			wantSent: []string{"a", "b"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, planFirst := range []bool{false, true} {
				runHeldFamilyCase(t, tc, planFirst)
			}
		})
	}
}
