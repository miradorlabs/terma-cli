package history

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func TestThousandChildFamilyScanSharesCompanions(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	const children = 1000
	files := []agents.HistoryFile{{SourceSystem: "claude", SessionID: "root", ModTime: now.Add(-5 * time.Hour)}}
	for i := range children {
		files = append(files, agents.HistoryFile{SourceSystem: "claude", SessionID: fmt.Sprintf("child-%04d", i), ParentSessionID: "root", ModTime: now.Add(-5 * time.Hour)})
	}
	src := &stubHistorySource{source: "claude", files: files, segments: map[string][]agents.HistorySegment{}}
	state := singleProjectRoutingState(now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true)
	resolver := newCwdResolver(state, "", false, "", "", now)
	consented := func(bool) bool { return true }

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	scans := scanHistoryFiles(context.Background(), src, files, map[string]bool{}, resolver, consented, nil)
	results := make([]fileScan, len(files))
	for i := range files {
		results[i] = scans.get(i)
	}
	scans.stop()
	runtime.ReadMemStats(&after)

	for i, f := range files {
		comp := results[i].companions
		if len(comp) != children || slices.ContainsFunc(comp, func(c agents.HistoryFile) bool { return c.SessionID == f.SessionID }) {
			t.Fatalf("%s: %d companions, want the other %d family members", f.SessionID, len(comp), children)
		}
		if want := collectFamily(f, indexBySession(files), buildChildrenMap(files)); !sameMembers(comp, want) {
			t.Fatalf("%s: companions differ from collectFamily", f.SessionID)
		}
	}
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 32<<20 {
		t.Fatalf("scanning a %d-child family allocated %d MiB, want the companion list shared", children, alloc>>20)
	}
}

func sameMembers(a, b []agents.HistoryFile) bool {
	ids := func(fs []agents.HistoryFile) []string {
		out := make([]string, len(fs))
		for i, f := range fs {
			out[i] = f.SessionID
		}
		slices.Sort(out)
		return out
	}
	return slices.Equal(ids(a), ids(b))
}

func TestFamilyIndexMatchesCollectFamilyOnMixedShapes(t *testing.T) {
	t.Parallel()
	files := []agents.HistoryFile{
		{SessionID: "solo"},
		{SessionID: "p"},
		{SessionID: "c1", ParentSessionID: "p"},
		{SessionID: "g1", ParentSessionID: "c1"},
		{SessionID: "fork", ParentSessionID: "p", OneWayParent: true},
		{SessionID: "fc", ParentSessionID: "fork"},
		{SessionID: "orphan", ParentSessionID: "missing"},
		{SessionID: "x", ParentSessionID: "y"},
		{SessionID: "y", ParentSessionID: "x"},
	}
	fam := newFamilyIndex(files)
	by, kids := indexBySession(files), buildChildrenMap(files)
	for _, f := range files {
		got, want := fam.companions(f), collectFamily(f, by, kids)
		if !sameMembers(got, want) || (len(want) == 0) != (len(got) == 0) {
			t.Fatalf("%s: got %v want %v", f.SessionID, got, want)
		}
	}
	comp := fam.companions(files[2])
	_ = append(comp, agents.HistoryFile{SessionID: "intruder"})
	if again := fam.companions(files[3]); slices.ContainsFunc(again, func(c agents.HistoryFile) bool { return c.SessionID == "intruder" }) {
		t.Fatal("appending to one member's companions leaked into the shared family")
	}
}
