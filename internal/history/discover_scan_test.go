package history

import (
	"context"
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func relatedSessions(n int, active bool) *stubHistorySource {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	src := &stubHistorySource{source: "claude", segments: map[string][]agents.HistorySegment{}}
	for i := range n {
		f := agents.HistoryFile{SourceSystem: "claude", SessionID: fmt.Sprintf("s-%04d", i), ModTime: now, Active: active}
		if i > 0 {
			f.ParentSessionID = "s-0000"
		}
		src.files = append(src.files, f)
	}
	return src
}

func scanFor(ctx context.Context, src *stubHistorySource) *fileScans {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	resolver := newCwdResolver(singleProjectRoutingState(now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true), "", false, "", "", now)
	return scanHistoryFiles(ctx, src, src.files, map[string]bool{}, resolver, func(bool) bool { return true }, nil)
}

func readyResults(s *fileScans) int {
	n := 0
	for _, ch := range s.results {
		n += len(ch)
	}
	return n
}

func TestSkippedFamiliesKeepNoCompanionsAndDiscoveryWaitsForTheMerge(t *testing.T) {
	src := relatedSessions(1200, true)
	var before, held runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	scans := scanFor(context.Background(), src)
	defer scans.stop()
	deadline := time.Now().Add(5 * time.Second)
	window := 2 * (*scanCache)(nil).workerCount()
	for readyResults(scans) < window && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	if ready := readyResults(scans); ready != window {
		t.Fatalf("%d results scanned ahead of the merge, want the window of %d", ready, window)
	}
	runtime.GC()
	runtime.ReadMemStats(&held)
	if grew := int64(held.HeapAlloc) - int64(before.HeapAlloc); grew > 16<<20 {
		t.Fatalf("heap grew %d MiB while discovery waited on 1,200 related skipped sessions, want under 16 MiB", grew>>20)
	}
	for i := range src.files {
		res := scans.get(i)
		if res.skip != SkipActive || res.companions != nil {
			t.Fatalf("file %d: skip %q with %d companions, want skipped as active with none kept", i, res.skip, len(res.companions))
		}
	}
}

func TestDiscoveryStopsAndCancelsWithoutLeaks(t *testing.T) {
	baseline := runtime.NumGoroutine()
	src := relatedSessions(200, false)
	scans := scanFor(context.Background(), src)
	for i := range 3 {
		_ = scans.get(i)
	}
	scans.stop()
	ctx, cancel := context.WithCancel(context.Background())
	cancelled := scanFor(ctx, src)
	_ = cancelled.get(0)
	cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 1; i < len(src.files); i++ {
			_ = cancelled.get(i)
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("reading every result after a cancel hung")
	}
	cancelled.stop()
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > baseline && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > baseline {
		t.Fatalf("goroutines %d after stop, want back to %d", n, baseline)
	}
}
