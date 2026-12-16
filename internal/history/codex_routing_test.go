package history

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func codexRoutingEnv(t *testing.T) *confEnv {
	t.Helper()
	_, sources := historySources(t)
	for _, src := range sources {
		if src.SourceSystem() == "codex" {
			return newConfEnv(t, src, codexConformanceDriver())
		}
	}
	t.Fatal("missing Codex source")
	return nil
}

func TestCodexHistoricalOriginFollowsCheckout(t *testing.T) {
	e := codexRoutingEnv(t)
	src, docs := filepath.Join(e.repoA, "src"), filepath.Join(e.repoA, "docs")
	for _, dir := range []string{src, docs} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	nested := e.gitRepo(filepath.Join("repo-a", "independent"), confRemoteA)
	removed := filepath.Join(e.repoA, "removed")
	var allowed, excluded []string
	for i, pair := range [][2]string{
		{e.repoA, src}, {src, e.repoA}, {src, docs}, {e.repoA, nested}, {e.repoC, e.repoA},
		{removed, e.repoA}, {removed, docs}, {removed, nested},
	} {
		id := confUUID("codex", "move", i+1)
		marker := "prompt-" + id
		if pair[1] == nested || pair[0] == e.repoC {
			allowed = append(allowed, marker)
		} else {
			excluded = append(excluded, id)
		}
		newCodexConfRollout(e).add("session_meta", map[string]any{"id": id, "cwd": pair[0], "git": map[string]string{"repository_url": confRemoteC}}).
			turn("turn", pair[1]).user(marker).write(e, id)
	}
	id := confUUID("codex", "deleted-nested", 1)
	excluded = append(excluded, id)
	newCodexConfRollout(e).add("session_meta", map[string]any{"id": id, "cwd": e.repoA, "git": map[string]string{"repository_url": confRemoteA}}).
		turn("turn", removed).user("PRIVATE_NESTED").write(e, id)
	srv, received := captureServer(t)
	opts := uploadOpts(e.stateDir, twoOrgState(e.now, false), srv, e.now, e.src)
	opts.ConsentFor, opts.Filter = selectedAgents("codex"), confFilter()
	opts.Holdings = holdingsFunc(func(_ context.Context, _ routing.Project, ids []string) (HeldSet, error) {
		for _, id := range ids {
			if slices.Contains(excluded, id) {
				t.Errorf("lookup for excluded session %s", id)
			}
		}
		return NewHeldSet(), nil
	})
	sum, err := Upload(t.Context(), opts)
	if err != nil || sum.SentSessions != len(allowed) {
		t.Fatalf("checkout moves: %+v err=%v", sum, err)
	}
	checkSent(t, received()["project-a"], allowed, excluded)
}

func TestCodexRechecksRestoredAliasBeforeHoldings(t *testing.T) {
	testCodexRechecksRestoredAliasBeforeHoldings(t, false)
}

func TestReviewCodexRechecksRestoredAliasBeforeHoldings(t *testing.T) {
	testCodexRechecksRestoredAliasBeforeHoldings(t, true)
}

func testCodexRechecksRestoredAliasBeforeHoldings(t *testing.T, review bool) {
	e := codexRoutingEnv(t)
	alias := filepath.Join(e.home, "alias")
	id := confUUID("codex", "alias", 1)
	newCodexConfRollout(e).add("session_meta", map[string]any{"id": id, "cwd": e.repoA, "git": map[string]string{"repository_url": confRemoteC}}).
		turn("turn", alias).user("PRIVATE_ALIAS").write(e, id)
	srv, received := captureServer(t)
	opts := uploadOpts(e.stateDir, twoOrgState(e.now, false), srv, e.now, e.src)
	opts.ReviewUploads = review
	opts.ConsentFor, opts.Filter = selectedAgents("codex"), confFilter()
	opts.Holdings = holdingsFunc(func(_ context.Context, _ routing.Project, ids []string) (HeldSet, error) {
		t.Errorf("lookup exposed excluded session %v", ids)
		held := NewHeldSet()
		held.Add("codex", id)
		return held, nil
	})
	for _, phase := range []string{"absent", "restored", "warm"} {
		if phase == "restored" && !e.symlink(e.repoA, alias) {
			t.Skip("symlinks unavailable")
		}
		sum, err := Upload(t.Context(), opts)
		if err != nil || sum.SentSessions != 0 || sum.SkippedSessions[SkipAlreadyHeld] != 0 || len(received()) != 0 {
			t.Fatalf("%s: %+v err=%v", phase, sum, err)
		}
	}
}

func TestCodexParentRequiresSameEnrollment(t *testing.T) {
	testCodexParentRequiresSameEnrollment(t, false)
}

func TestReviewCodexParentRequiresSameEnrollment(t *testing.T) {
	testCodexParentRequiresSameEnrollment(t, true)
}

func testCodexParentRequiresSameEnrollment(t *testing.T, review bool) {
	for _, tc := range []struct {
		name                                 string
		depth                                any
		old, same, missing, other, planFirst bool
	}{
		{name: "excluded", depth: 1},
		{name: "malformed depth", depth: "1", planFirst: true},
		{name: "another project", depth: 1, other: true},
		{name: "parent missing", depth: 1, missing: true},
		{name: "excluded before cutoff", depth: 1, old: true},
		{name: "allowed before cutoff", depth: "1", old: true, same: true, planFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := codexRoutingEnv(t)
			child, parent := confUUID("codex", "spawn", 1), confUUID("codex", "spawn", 2)
			cwd := e.repoC
			if tc.same {
				cwd = e.repoA
			} else if tc.other {
				cwd = e.repoB
			}
			if !tc.missing {
				newCodexConfRollout(e).meta(parent, cwd, nil).user("PARENT_PROMPT").write(e, parent)
				if tc.old {
					old := e.now.Add(-96 * time.Hour)
					if err := os.Chtimes(e.discover()[0].Path, old, old); err != nil {
						t.Fatal(err)
					}
				}
			}
			spawn := map[string]any{"parent_thread_id": parent, "depth": tc.depth, "agent_nickname": "SPAWN_NAME", "agent_path": "SPAWN_PATH"}
			source := map[string]any{"subagent": map[string]any{"thread_spawn": spawn}}
			newCodexConfRollout(e).meta(child, e.repoA, source).user("CHILD_PROMPT").usage(10).write(e, child)
			srv, received := captureServer(t)
			opts := uploadOpts(e.stateDir, twoOrgState(e.now, false), srv, e.now, e.src)
			opts.ReviewUploads = review
			opts.ConsentFor, opts.Filter = selectedAgents("codex"), confFilter()
			opts.Since, opts.PlanFirst = e.now.Add(-48*time.Hour), tc.planFirst
			opts.Holdings = holdingsFunc(func(_ context.Context, p routing.Project, ids []string) (HeldSet, error) {
				if p.ProjectID == "project-a" && slices.Contains(ids, parent) != tc.same {
					t.Errorf("project A queried %v, same enrollment=%v", ids, tc.same)
				}
				return NewHeldSet(), nil
			})
			sum, err := Upload(t.Context(), opts)
			if err != nil || sum.SentSessions == 0 {
				t.Fatalf("upload: %+v err=%v", sum, err)
			}
			want, leaks := []string{child, "CHILD_PROMPT"}, []string{"PARENT_PROMPT"}
			link := []string{parent, "SPAWN_NAME", "SPAWN_PATH"}
			if tc.same {
				want = append(want, link...)
			} else {
				leaks = append(leaks, link...)
			}
			checkSent(t, received()["project-a"], want, leaks)
			if tc.other {
				checkSent(t, received()["project-b"], []string{parent, "PARENT_PROMPT"}, []string{child})
			}
		})
	}
}

func TestCodexUncachedConflictVetoesDeletedWorktree(t *testing.T) {
	testCodexUncachedConflictVetoesDeletedWorktree(t, false)
}

func TestReviewCodexUncachedConflictVetoesDeletedWorktree(t *testing.T) {
	testCodexUncachedConflictVetoesDeletedWorktree(t, true)
}

func testCodexUncachedConflictVetoesDeletedWorktree(t *testing.T, review bool) {
	e := codexRoutingEnv(t)
	_, cwd, _ := missingWorktree(t)
	id := confUUID("codex", "conflict", 1)
	newCodexConfRollout(e).add("session_meta", map[string]any{"id": id, "cwd": cwd, "git": map[string]string{"repository_url": confRemoteC}}).
		user("PRIVATE_ROOT").turn("move", filepath.Join(cwd, "src")).user("PRIVATE_SUBDIR").write(e, id)
	srv, received := captureServer(t)
	opts := uploadOpts(e.stateDir, twoOrgState(e.now, false), srv, e.now, e.src)
	opts.ReviewUploads = review
	opts.ConsentFor, opts.Filter = selectedAgents("codex", "claude"), confFilter()
	opts.Holdings = holdingsFunc(func(_ context.Context, _ routing.Project, ids []string) (HeldSet, error) {
		t.Errorf("ambiguous worktree disclosed sessions %v", ids)
		return NewHeldSet(), nil
	})
	seedWorktreeCache(t, opts, cachedSegment{Cwd: cwd, WorktreeRemote: "https://github.com/org-a/app", RecordCount: 1})
	if sum, err := Upload(t.Context(), opts); err != nil || sum.SentSessions != 0 || sum.SkippedSegments[SkipNotCollected] == 0 {
		t.Fatalf("uncached scan: %+v err=%v", sum, err)
	}
	store := openTestStore(t, e.stateDir)
	var owner string
	if err := store.db.QueryRow("SELECT value FROM meta WHERE key=?", worktreeKey(cwd)).Scan(&owner); err != nil || owner != "ambiguous" {
		t.Fatalf("claim=%q err=%v", owner, err)
	}
	var n int
	if err := store.db.QueryRow("SELECT count(*) FROM scan_cache WHERE session_id=?", id).Scan(&n); err != nil || n != 0 {
		t.Fatalf("reusable scans=%d err=%v", n, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(e.home, "claude.jsonl")
	writeOldFile(t, path, e.now)
	src := sessionsSource("claude", cwd, e.now, agents.HistoryFile{SessionID: "s-0", Path: path, ModTime: e.now.Add(-6 * time.Hour)})
	opts.Sources = []agents.HistorySource{src}
	for _, dry := range []bool{true, false, false} {
		opts.DryRun = dry
		sum, err := Upload(t.Context(), opts)
		if err != nil || len(sum.Planned) != 0 || sum.SkippedSegments[SkipMissingCwd] != 1 || len(received()) != 0 {
			t.Fatalf("dry=%t: %+v err=%v", dry, sum, err)
		}
	}
}
