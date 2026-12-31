package history

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/builtin"
)

type fullReadSource struct {
	stubHistorySource
	mu   sync.Mutex
	full []string
}

func (s *fullReadSource) ReadHistory(ctx context.Context, f agents.HistoryFile, opts agents.HistoryReadOptions, emit func(agents.HistorySegment) error) error {
	if !opts.ScanOnly {
		s.mu.Lock()
		s.full = append(s.full, f.SessionID)
		s.mu.Unlock()
	}
	return s.stubHistorySource.ReadHistory(ctx, f, opts, emit)
}

func TestDryRunReadsInFullOnlyWhatIsLeftToSend(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	repoA := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	repoB := initTestGitRepo(t, "https://github.com/org-a/repo-b.git")
	src := &fullReadSource{stubHistorySource: *numberedSessions(repoA, 4, now)}
	src.segments["s-04"] = append(src.segments["s-04"], makeNativeSegment("claude", "s-04", repoB, "PROMPT_B", now.Add(-49*time.Hour)))

	st := singleProjectRoutingState(now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true)
	st.Projects = append(st.Projects, singleProjectRoutingState(now, "acc1", "org-a", "project-b", "github.com/org-a/repo-b", true, true).Projects...)
	opts := uploadOpts(t.TempDir(), st, rejectingServer(t, ""), now, src)
	opts.DryRun = true
	rs := NewRouteState(opts.Account, opts.Profile, "enr-project-a", "project-a")
	rs.MarkDone("claude", "s-01", now, 1, 1)
	rs.MarkFailed("claude", "s-02", now, "rejected", 1)
	rs.MarkDone("claude", "s-04", now, 1, 1)
	if err := SaveState(opts.StateDir, rs); err != nil {
		t.Fatal(err)
	}

	sum, err := Upload(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	planned := map[string]int{}
	for _, p := range sum.Planned {
		planned[p.ProjectID] = p.Sessions
		if p.Records != 1 || p.EstimatedBytes <= 0 {
			t.Errorf("plan %+v, want one record with a size", p)
		}
	}
	if planned["project-a"] != 1 || planned["project-b"] != 1 {
		t.Errorf("planned %v, want s-03 to project-a and s-04 to project-b", planned)
	}
	if sum.SkippedSessions[SkipAlreadyDone] != 2 || sum.SkippedSessions[SkipFailedPreviously] != 1 {
		t.Errorf("skipped %v, want 2 already done and 1 failed", sum.SkippedSessions)
	}
	slices.Sort(src.full)
	if !slices.Equal(src.full, []string{"s-03", "s-04"}) {
		t.Errorf("read %v in full, want only s-03 and s-04", src.full)
	}
}

func BenchmarkDryRun(b *testing.B) {
	home := b.TempDir()
	b.Setenv("HOME", home)
	b.Setenv("USERPROFILE", home)
	b.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	repo := initTestGitRepo(b, "https://github.com/org-a/repo-a.git")
	const sessions = 50
	for i := range sessions {
		id := fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
		var lines []any
		for turn := range 50 {
			at := now.Add(-48*time.Hour + time.Duration(turn)*time.Minute)
			req, call := fmt.Sprintf("req-%d", turn), fmt.Sprintf("call-%d", turn)
			lines = append(lines,
				claudeConfUser(id, repo, at.Format(time.RFC3339), "made up prompt"),
				claudeConfAssistant(id, repo, at.Add(time.Second).Format(time.RFC3339), req, "tool_use", 11, claudeConfToolUse(call, "ls")),
				claudeConfUser(id, repo, at.Add(2*time.Second).Format(time.RFC3339), claudeConfResult(call, strings.Repeat("made up output\n", 500))))
		}
		path := filepath.Join(home, ".claude", "projects", "bench", id+".jsonl")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(confLines(lines...)), 0o600); err != nil {
			b.Fatal(err)
		}
		if err := os.Chtimes(path, now, now.Add(-24*time.Hour)); err != nil {
			b.Fatal(err)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	st := singleProjectRoutingState(now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true)
	sources := slices.DeleteFunc(builtin.Agents("").With[agents.HistorySource](), func(s agents.HistorySource) bool { return s.SourceSystem() != "claude" })
	for _, bc := range []struct {
		name     string
		uploaded bool
		want     int
	}{{"nothing_uploaded", false, sessions}, {"all_uploaded", true, 0}} {
		b.Run(bc.name, func(b *testing.B) {
			opts := uploadOpts(b.TempDir(), st, srv, now, sources...)
			opts.ConsentFor = selectedAgents("claude")
			if bc.uploaded {
				if sum, err := Upload(b.Context(), opts); err != nil || sum.SentSessions != sessions {
					b.Fatalf("uploaded %d sessions, want %d: %v", sum.SentSessions, sessions, err)
				}
			}
			opts.DryRun = true
			for b.Loop() {
				sum, err := Upload(b.Context(), opts)
				planned := 0
				for _, p := range sum.Planned {
					planned += p.Sessions
				}
				if err != nil || planned != bc.want {
					b.Fatalf("planned %d sessions, want %d: %v", planned, bc.want, err)
				}
			}
		})
	}
}
