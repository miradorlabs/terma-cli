package history

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func TestWorktreeRecoveryWaitsForOwnerEvidence(t *testing.T) {
	testWorktreeRecoveryWaitsForOwnerEvidence(t, false)
}

func TestReviewWorktreeRecoveryWaitsForOwnerEvidence(t *testing.T) {
	testWorktreeRecoveryWaitsForOwnerEvidence(t, true)
}

func testWorktreeRecoveryWaitsForOwnerEvidence(t *testing.T, review bool) {
	for _, mode := range []string{"cacheable", "later wave", "plan first", "missing witness", "metadata only", "partial", "matching"} {
		t.Run(mode, func(t *testing.T) {
			e := codexRoutingEnv(t)
			db, cwd, _ := missingWorktree(t)
			id := confUUID("codex", "next", 1)
			if mode == "missing witness" || mode == "matching" {
				if _, err := db.Exec(`INSERT INTO orchestration_v2_projection_provider_threads VALUES('thread','codex',json_object('nativeThreadRef',json_object('nativeId',?)))`, id); err != nil {
					t.Fatal(err)
				}
			}
			remote := confRemoteC
			if mode == "matching" {
				remote = confRemoteA
			}
			r := newCodexConfRollout(e).add("session_meta", map[string]any{"id": id, "cwd": cwd, "git": map[string]string{"repository_url": remote}})
			if mode != "metadata only" {
				r.user("ROOT_PROMPT")
			}
			switch mode {
			case "metadata only", "later wave", "matching":
				r.turn("move", filepath.Join(cwd, "src")).user("MOVED_PROMPT")
			case "partial":
				r.add("turn_context", map[string]any{"cwd": nil})
			}
			r.write(e, id)
			path := filepath.Join(e.home, "claude.jsonl")
			writeOldFile(t, path, e.now)
			files := []agents.HistoryFile{{SessionID: "s-0", Path: path, ModTime: e.now.Add(-3 * time.Hour)}}
			if mode == "later wave" {
				for i := range defaultWaveFamilies {
					files = append(files, agents.HistoryFile{SessionID: confUUID("claude", "filler", i), ModTime: e.now.Add(-4 * time.Hour), OutsideSince: true})
				}
			}
			src := sessionsSource("claude", cwd, e.now, files...)
			srv, received := captureServer(t)
			opts := uploadOpts(e.stateDir, twoOrgState(e.now, false), srv, e.now, src, e.src)
			opts.ReviewUploads = review
			opts.PlanFirst = mode == "plan first"
			if mode == "missing witness" {
				opts.Sources = opts.Sources[:1]
			}
			opts.ConsentFor, opts.Filter = selectedAgents("codex", "claude"), confFilter()
			opts.Holdings = holdingsFunc(func(_ context.Context, _ routing.Project, ids []string) (HeldSet, error) {
				if mode != "matching" && slices.Contains(ids, "s-0") {
					t.Errorf("recovered ID in lookup: %v", ids)
				}
				return NewHeldSet(), nil
			})
			seedWorktreeCache(t, opts, cachedSegment{Cwd: cwd, FallbackRepoURL: "https://github.com/org-a/app", RecordCount: 1})
			for _, dry := range []bool{true, false} {
				opts.DryRun = dry
				sum, err := Upload(t.Context(), opts)
				if err != nil || mode != "matching" && (len(sum.Planned) > 0 || len(received()) > 0) {
					t.Fatalf("dry=%t: %+v err=%v", dry, sum, err)
				}
			}
			if mode == "matching" {
				checkSent(t, received()["project-a"], []string{"PROMPT_s-0", "ROOT_PROMPT"}, []string{"MOVED_PROMPT"})
			}
		})
	}
}

func TestCodexDeletedCheckoutKeepsVerifiedSegments(t *testing.T) {
	testCodexDeletedCheckoutKeepsVerifiedSegments(t, false)
}

func TestReviewCodexDeletedCheckoutKeepsVerifiedSegments(t *testing.T) {
	testCodexDeletedCheckoutKeepsVerifiedSegments(t, true)
}

func testCodexDeletedCheckoutKeepsVerifiedSegments(t *testing.T, review bool) {
	e := codexRoutingEnv(t)
	gone := goneFolder(t)
	inside := filepath.Join(e.repoA, "gone", "nested")
	for i, remote := range []string{confRemoteC, confRemoteA, confRemoteC} {
		id := confUUID("codex", "removed", i)
		start := gone
		if i == 2 {
			start = inside
		}
		r := newCodexConfRollout(e).add("session_meta", map[string]any{"id": id, "cwd": start, "git": map[string]string{"repository_url": remote}})
		switch i {
		case 0:
			r.turn("old", gone).user("PRIVATE_START").turn("moved", e.repoA).user("MOVED")
			r.add("session_meta", map[string]any{"id": id, "cwd": e.repoA, "git": map[string]string{"repository_url": confRemoteA}})
			r.turn("new", e.repoA).user("EXPLICIT").add("event_msg", map[string]any{"type": "item_completed", "turn_id": "old", "item": map[string]any{"type": "UserMessage", "content": []map[string]string{{"text": "STALE"}}}})
		case 1:
			r.user("KEPT_START").turn("new", e.repoA).user("MATCHING")
		default:
			r.user("INSIDE_START").turn("up", e.repoA).user("INSIDE_MOVED")
		}
		r.write(e, id)
	}
	srv, received := captureServer(t)
	opts := uploadOpts(e.stateDir, twoOrgState(e.now, false), srv, e.now, e.src)
	opts.ReviewUploads = review
	opts.ConsentFor, opts.Filter = selectedAgents("codex"), confFilter()
	if sum, err := Upload(t.Context(), opts); err != nil || sum.SentSessions != 2 {
		t.Fatalf("%+v err=%v", sum, err)
	}
	checkSent(t, received()["project-a"], []string{"KEPT_START", "MOVED", "EXPLICIT", "MATCHING"}, []string{"PRIVATE_START", "STALE", "INSIDE_START", "INSIDE_MOVED"})
}

func TestCodexMissingDestinationNeverFallsBackToPersonal(t *testing.T) {
	e := codexRoutingEnv(t)
	gone := goneFolder(t)
	for i, tc := range []struct{ start, remote string }{
		{e.repoA, filepath.Join(e.home, "bare.git")},
		{e.repoA, "invalid"},
		{gone, confRemoteA},
		{e.repoA, confRemoteA},
	} {
		id := confUUID("codex", "missing", i)
		newCodexConfRollout(e).add("session_meta", map[string]any{"id": id, "cwd": tc.start, "git": map[string]string{"repository_url": tc.remote}}).
			turn("moved", filepath.Join(tc.start, "removed")).user(fmt.Sprint("MOVED_", i)).write(e, id)
	}
	srv, received := captureServer(t)
	opts := uploadOpts(e.stateDir, personalHistoryState(e.now), srv, e.now, e.src)
	opts.Account = opts.State.Account
	opts.Transport.SignIn = &fakeSignIn{account: opts.Account, tokens: []string{"tok"}}
	opts.ConsentFor, opts.Filter = selectedAgents("codex"), confFilter()
	sum, err := Upload(t.Context(), opts)
	if err != nil || sum.SkippedSegments[SkipOriginMismatch] != 3 || sum.SentSessions != 1 {
		t.Fatalf("%+v err=%v", sum, err)
	}
	var sent strings.Builder
	for _, body := range received() {
		sent.WriteString(body)
	}
	checkSent(t, sent.String(), []string{"MOVED_3"}, []string{"MOVED_0", "MOVED_1", "MOVED_2"})
}

func TestParentRouteRecheckedAfterLookup(t *testing.T) {
	testParentRouteRecheckedAfterLookup(t, false)
}

func TestReviewParentRouteRecheckedAfterLookup(t *testing.T) {
	testParentRouteRecheckedAfterLookup(t, true)
}

func testParentRouteRecheckedAfterLookup(t *testing.T, review bool) {
	e := codexRoutingEnv(t)
	parent, child := confUUID("codex", "recheck", 1), confUUID("codex", "recheck", 2)
	parentRepo := e.gitRepo("parent", confRemoteA)
	newCodexConfRollout(e).meta(parent, parentRepo, nil).user("PARENT").write(e, parent)
	old := e.now.Add(-96 * time.Hour)
	if err := os.Chtimes(e.discover()[0].Path, old, old); err != nil {
		t.Fatal(err)
	}
	spawn := map[string]any{"subagent": map[string]any{"thread_spawn": map[string]any{"parent_thread_id": parent, "depth": 1}}}
	newCodexConfRollout(e).meta(child, e.repoA, spawn).user("CHILD").write(e, child)
	srv, received := captureServer(t)
	opts := uploadOpts(e.stateDir, twoOrgState(e.now, false), srv, e.now, e.src)
	opts.ReviewUploads = review
	opts.ConsentFor, opts.Filter = selectedAgents("codex"), confFilter()
	opts.Since = e.now.Add(-48 * time.Hour)
	checked := false
	opts.Holdings = holdingsFunc(func(_ context.Context, _ routing.Project, ids []string) (HeldSet, error) {
		if slices.Contains(ids, parent) {
			checked = true
			if err := os.WriteFile(filepath.Join(parentRepo, ".git", "config"), []byte("[remote \"origin\"]\nurl = "+confRemoteC+"\n"), 0600); err != nil {
				t.Error(err)
			}
		}
		return NewHeldSet(), nil
	})
	if sum, err := Upload(t.Context(), opts); err != nil || !checked || len(received()) != 0 {
		t.Fatalf("%+v err=%v", sum, err)
	}
	if sum, err := Upload(t.Context(), opts); err != nil || sum.SentSessions != 1 {
		t.Fatalf("%+v err=%v", sum, err)
	}
	checkSent(t, received()["project-a"], []string{"CHILD"}, []string{parent})
}
