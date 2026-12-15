package history

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func missingWorktree(t *testing.T) (*sql.DB, string, string) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("T3CODE_HOME", home)
	t.Setenv("GIT_DIR", "")
	cwd := filepath.Join(home, "worktrees", "app", "t3-old")
	repo := filepath.Join(home, "app")
	for _, dir := range []string{filepath.Dir(cwd), filepath.Join(home, "userdata"), filepath.Join(repo, ".git")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, ".git", "config"), []byte("[remote \"origin\"]\nurl = git@github.com:org-a/app.git\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(home, "userdata", "statev2.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`
		PRAGMA journal_mode=WAL;
		CREATE TABLE orchestration_v2_projection_provider_threads(thread_id TEXT, provider TEXT, payload_json TEXT);
		CREATE TABLE orchestration_v2_projection_threads(thread_id TEXT, project_id TEXT, payload_json TEXT, deleted_at TEXT);
		CREATE TABLE projection_projects(project_id TEXT, workspace_root TEXT, deleted_at TEXT);
		INSERT INTO orchestration_v2_projection_provider_threads VALUES
			('thread', 'claudeAgent', '{"nativeThreadRef":{"nativeId":"s-0"}}'),
			('thread', 'codex', '{"nativeThreadRef":{"nativeId":"witness"}}'),
			('thread', 'opencode', '{"nativeThreadRef":{"nativeId":"other"}}');
		INSERT INTO orchestration_v2_projection_threads VALUES ('thread', 'project', json_object('worktreePath', ?1), NULL);
		INSERT INTO projection_projects VALUES ('project', ?2, NULL);
	`, cwd, repo); err != nil {
		t.Fatal(err)
	}
	return db, cwd, repo
}

func withWitness(cwd string) map[string]worktreeOrigin {
	return map[string]worktreeOrigin{
		worktreeKey(cwd): {remote: "https://github.com/org-a/app", witnesses: []agents.WorktreeWitness{{Source: "codex", ID: "witness"}}},
	}
}

func TestDeletedWorktreeRoutesOnlyBoundSessions(t *testing.T) {
	db, cwd, _ := missingWorktree(t)
	now := time.Now()
	resolver := newCwdResolver(twoOrgState(now, true), "", false, "", "", now)
	check := func(seg agents.HistorySegment, wantProject, wantSkip string) {
		t.Helper()
		target, ok, reason := resolver.resolve(t.Context(), seg)
		if ok != (wantProject != "") || target.Project.ProjectID != wantProject || reason != wantSkip {
			t.Fatalf("source=%q session=%q cwd=%q: got %q %v %q, want %q %q",
				seg.SourceSystem, seg.SessionID, seg.Cwd, target.Project.ProjectID, ok, reason, wantProject, wantSkip)
		}
	}
	seg := agents.HistorySegment{SourceSystem: "claude", SessionID: "s-0", Cwd: cwd}
	check(seg, "", SkipMissingCwd)
	resolver.worktrees = withWitness(cwd)
	check(seg, "project-a", "")
	check(agents.HistorySegment{SourceSystem: "opencode", SessionID: "s-0", Cwd: cwd}, "", SkipMissingCwd)
	check(agents.HistorySegment{SourceSystem: "opencode", SessionID: "other", Cwd: cwd}, "project-a", "")
	check(agents.HistorySegment{SourceSystem: "claude", SessionID: "other", Cwd: cwd}, "", SkipMissingCwd)
	check(agents.HistorySegment{SourceSystem: "claude", SessionID: "s-0", Cwd: filepath.Join(cwd, "nested")}, "", SkipMissingCwd)
	other := seg
	other.ExpectedOutsideGit = true
	check(other, "", SkipMissingCwd)
	other = seg
	other.UnverifiedRepo = true
	check(other, "", SkipOriginMismatch)
	other = seg
	other.FallbackRepoURL = "https://github.com/org-b/secret"
	check(other, "project-b", "")
	if _, err := db.Exec("UPDATE projection_projects SET deleted_at='gone'"); err != nil {
		t.Fatal(err)
	}
	check(seg, "", SkipMissingCwd)
}

func TestDeletedWorktreeFailsClosed(t *testing.T) {
	for _, tc := range []struct{ name, mutation string }{
		{"different project also claims path", `INSERT INTO orchestration_v2_projection_threads SELECT 'new', 'other', payload_json, NULL FROM orchestration_v2_projection_threads`},
		{"session bound to another thread", `
			INSERT INTO orchestration_v2_projection_threads VALUES ('new', 'project', '{}', NULL);
			INSERT INTO orchestration_v2_projection_provider_threads VALUES ('new','claudeAgent','{"nativeThreadRef":{"nativeId":"s-0"}}')`},
		{"witness from a different thread", `
			INSERT INTO orchestration_v2_projection_threads SELECT 'before',project_id,payload_json,NULL FROM orchestration_v2_projection_threads;
			UPDATE orchestration_v2_projection_provider_threads SET thread_id='before' WHERE provider='codex'`},
		{"unreadable deleted owner", `
			INSERT INTO orchestration_v2_projection_threads VALUES ('gone','project','invalid','gone');
			INSERT INTO orchestration_v2_projection_provider_threads VALUES ('gone','grok','{}')`},
		{"deleted thread", "UPDATE orchestration_v2_projection_threads SET deleted_at='gone'"},
		{"unbound evidence", "DELETE FROM orchestration_v2_projection_provider_threads WHERE provider='codex'"},
		{"oversized conflicting project", `INSERT INTO orchestration_v2_projection_threads SELECT 'new', 'other', json_set(payload_json,'$.padding',hex(zeroblob(33000))), NULL FROM orchestration_v2_projection_threads`},
		{"oversized conflicting session", `
			INSERT INTO orchestration_v2_projection_threads VALUES ('new', 'project', '{}', NULL);
			INSERT INTO orchestration_v2_projection_provider_threads SELECT 'new', provider, json_set(payload_json,'$.padding',hex(zeroblob(33000))) FROM orchestration_v2_projection_provider_threads WHERE provider='claudeAgent'`},
		{"missing project", "DELETE FROM projection_projects"},
		{"bad metadata", "UPDATE orchestration_v2_projection_threads SET payload_json='invalid'"},
		{"oversized projection", "UPDATE orchestration_v2_projection_threads SET payload_json=json_set(payload_json,'$.padding',hex(zeroblob(33000)))"},
		{"incompatible schema", "DROP TABLE orchestration_v2_projection_provider_threads"},
		{"unknown provider", "UPDATE orchestration_v2_projection_provider_threads SET provider='unrecognized'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, cwd, _ := missingWorktree(t)
			if _, err := db.Exec(tc.mutation); err != nil {
				t.Fatal(err)
			}
			expectWorktreeSkip(t, cwd)
		})
	}
	t.Run("ambient Git override", func(t *testing.T) {
		_, cwd, root := missingWorktree(t)
		t.Setenv("GIT_DIR", filepath.Join(root, ".git"))
		expectWorktreeSkip(t, cwd)
	})
	t.Run("changed owner same repo name", func(t *testing.T) {
		_, cwd, root := missingWorktree(t)
		if err := os.WriteFile(filepath.Join(root, ".git", "config"), []byte("[remote \"origin\"]\nurl = https://github.com/org-b/app.git\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		expectWorktreeSkip(t, cwd)
	})
	t.Run("dangling worktree link", func(t *testing.T) {
		_, cwd, _ := missingWorktree(t)
		if err := os.Symlink(cwd+"-missing", cwd); err != nil {
			t.Skip(err)
		}
		expectWorktreeSkip(t, cwd)
	})
}

func expectWorktreeSkip(t *testing.T, cwd string) {
	t.Helper()
	now := time.Now()
	resolver := newCwdResolver(twoOrgState(now, true), "", false, "", "", now)
	resolver.worktrees = withWitness(cwd)
	seg := agents.HistorySegment{SourceSystem: "claude", SessionID: "s-0", Cwd: cwd}
	if _, ok, reason := resolver.resolve(t.Context(), seg); ok || reason != SkipMissingCwd {
		t.Fatalf("routed=%v, reason=%q, want missing cwd", ok, reason)
	}
}

func seedWorktreeCache(t *testing.T, opts Options, segs ...cachedSegment) {
	t.Helper()
	store, err := OpenStoreForUpload(opts.StateDir, opts.Account, opts.Profile)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	if err := store.putScanCacheRows([]scanCacheRow{{sourceSystem: "codex", sessionID: "witness", segments: segs}}, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func TestDeletedWorktreeColdAndWarmUpload(t *testing.T) {
	_, cwd, _ := missingWorktree(t)
	now := time.Now().UTC()
	old := now.Add(-6 * time.Hour)
	src := &countingSource{stubHistorySource: &stubHistorySource{source: "claude", segments: map[string][]agents.HistorySegment{}}}
	for _, id := range []string{"s-0", "s-1"} {
		path := filepath.Join(t.TempDir(), id+".jsonl")
		writeOldFile(t, path, now)
		src.files = append(src.files, agents.HistoryFile{SourceSystem: "claude", SessionID: id, Path: path, ModTime: old})
		src.segments[id] = []agents.HistorySegment{makeNativeSegment("claude", id, cwd, "FROM_"+id, old)}
	}
	src.segments["s-0"] = append(src.segments["s-0"], makeNativeSegment("claude", "s-0", filepath.Join(cwd, "nested"), "PRIVATE_NESTED", old))
	srv, received := captureServer(t)
	opts := uploadOpts(t.TempDir(), twoOrgState(now, false), srv, now, src)
	seedWorktreeCache(t, opts, cachedSegment{Cwd: cwd, FallbackRepoURL: "https://github.com/org-a/app", RecordCount: 1})
	opts.State.Projects = opts.State.Projects[1:]
	sum, err := Upload(t.Context(), opts)
	if err != nil || sum.SentSessions != 0 || len(received()) != 0 || sum.SkippedSegments[SkipNotCollected] != 1 {
		t.Fatalf("excluded repo cold scan: %+v, %v", sum, err)
	}

	opts.State = twoOrgState(now, true)
	opts.DryRun = true
	sum, err = Upload(t.Context(), opts)
	if err != nil || len(sum.Planned) != 1 || sum.Planned[0].ProjectID != "project-a" || sum.Planned[0].Sessions != 1 || len(received()) != 0 {
		t.Fatalf("dry run: %+v, %v", sum, err)
	}
	before := src.reads.Load()
	opts.DryRun = false
	sum, err = Upload(t.Context(), opts)
	if err != nil || sum.SentSessions != 1 || sum.SentRecords != 1 || sum.SkippedSegments[SkipMissingCwd] != 2 || src.reads.Load()-before != 1 {
		t.Fatalf("warm upload: %+v, %v, extra reads %d", sum, err, src.reads.Load()-before)
	}
	bodies := received()
	if len(bodies) != 1 {
		t.Fatalf("sent to %d projects, want only one", len(bodies))
	}
	checkSent(t, bodies["project-a"], []string{"FROM_s-0", "github.com/org-a/app"}, []string{"FROM_s-1", "PRIVATE_NESTED"})
}

func TestDeletedWorktreeEvidenceIsIsolatedAndFrozen(t *testing.T) {
	_, cwd, _ := missingWorktree(t)
	opts := Options{StateDir: t.TempDir(), Account: "acc1", Profile: "default"}
	seg := agents.HistorySegment{SourceSystem: "claude", SessionID: "s-0", Cwd: cwd}
	prior := cachedSegment{Cwd: cwd, FallbackRepoURL: "https://github.com/org-a/app", RecordCount: 1}
	seedWorktreeCache(t, opts, prior)
	frozen := worktreeOrigins(t.Context(), opts)
	if !frozen[worktreeKey(cwd)].verified(t.Context(), seg) {
		t.Fatal("expected exact witness")
	}
	for _, key := range [][2]string{{"acc2", "default"}, {"acc1", "other"}} {
		other := opts
		other.Account, other.Profile = key[0], key[1]
		if worktreeOrigins(t.Context(), other)[worktreeKey(cwd)].verified(t.Context(), seg) {
			t.Fatal("used evidence from another account or profile")
		}
	}
	for _, conflict := range []cachedSegment{
		{Cwd: cwd, FallbackRepoURL: "https://github.com/org-b/app", RecordCount: 1},
		{Cwd: cwd, FallbackRepoURL: prior.FallbackRepoURL, UnverifiedRepo: true, RecordCount: 1},
		{Cwd: cwd, FallbackRepoURL: prior.FallbackRepoURL, ExpectedOutsideGit: true, RecordCount: 1},
	} {
		seedWorktreeCache(t, opts, prior, conflict)
		if worktreeOrigins(t.Context(), opts)[worktreeKey(cwd)].verified(t.Context(), seg) {
			t.Fatal("accepted ambiguous cached evidence")
		}
	}
	if !frozen[worktreeKey(cwd)].verified(t.Context(), seg) {
		t.Fatal("scan changed the evidence for an ongoing upload")
	}
}

func TestDeletedWorktreeRejectsConflictEvenAfterLinkedOriginReturns(t *testing.T) {
	_, cwd, repo := missingWorktree(t)
	if err := os.Unsetenv("GIT_DIR"); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "-c", "core.hooksPath="}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	git("init", "-q")
	git("commit", "--allow-empty", "-qm", "initial")
	git("worktree", "add", "-q", "--detach", cwd)
	now := time.Now().UTC()
	path := filepath.Join(t.TempDir(), "s-0.jsonl")
	writeOldFile(t, path, now)
	src := &stubHistorySource{
		source:   "claude",
		files:    []agents.HistoryFile{{SourceSystem: "claude", SessionID: "s-0", Path: path, ModTime: now.Add(-3 * time.Hour)}},
		segments: map[string][]agents.HistorySegment{"s-0": {makeNativeSegment("claude", "s-0", cwd, "OBSERVED", now.Add(-4*time.Hour))}},
	}
	srv, received := captureServer(t)
	opts := uploadOpts(t.TempDir(), twoOrgState(now, true), srv, now, src)
	held := NewHeldSet()
	held.Add("claude", "s-0")
	opts.Holdings = stubHoldings{heldByProject: map[string]HeldSet{"project-a": held}}
	sum, err := Upload(t.Context(), opts)
	if err != nil || sum.SentSessions != 0 || sum.SkippedSessions[SkipAlreadyHeld] != 1 {
		t.Fatalf("capture before cleanup: %+v, %v", sum, err)
	}
	git("worktree", "remove", cwd)
	opts.Holdings = stubHoldings{}
	git("remote", "set-url", "origin", "https://github.com/org-b/app.git")
	seedWorktreeCache(t, opts, cachedSegment{Cwd: cwd, FallbackRepoURL: "https://github.com/org-b/app", RecordCount: 1})
	for _, token := range []string{"changed", "changed-again", "changed-again"} {
		src.files[0].CacheToken = token
		sum, err = Upload(t.Context(), opts)
		if err != nil || sum.SkippedSegments[SkipMissingCwd] != 1 || len(received()) != 0 {
			t.Fatalf("cache refresh lost the original owner: %+v, %v", sum, err)
		}
	}
	git("remote", "set-url", "origin", "https://github.com/org-a/app.git")
	seedWorktreeCache(t, opts)
	sum, err = Upload(t.Context(), opts)
	if err != nil || sum.SkippedSegments[SkipMissingCwd] != 1 || len(received()) != 0 {
		t.Fatalf("returning owner erased a conflict: %+v, %v", sum, err)
	}
}

func TestObsoleteWorktreeEvidenceCannotAuthorizeOrBecomeUnclaimed(t *testing.T) {
	db, cwd, repo := missingWorktree(t)
	if _, err := db.Exec("DELETE FROM orchestration_v2_projection_provider_threads WHERE provider != 'claudeAgent'"); err != nil {
		t.Fatal(err)
	}
	srv, received := captureServer(t)
	opts, src := missingUploadOptions(t, srv)
	src.files[0].SessionID = "s-0"
	src.segments["s-0"] = []agents.HistorySegment{makeNativeSegment("claude", "s-0", cwd, "PRIVATE_WORKTREE", opts.Now().Add(-3*time.Hour))}
	store, err := OpenStoreForUpload(opts.StateDir, opts.Account, opts.Profile)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	row := scanCacheRow{sourceSystem: "claude", sessionID: "s-0", segments: []cachedSegment{{Cwd: cwd, WorktreeRemote: "https://github.com/org-a/app", RecordCount: 1}}}
	if err := store.putScanCacheRows([]scanCacheRow{row}, opts.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec("UPDATE scan_cache SET parser_version = ?", scanCacheParserVersion-1); err != nil {
		t.Fatal(err)
	}
	check := func(dry bool) {
		t.Helper()
		opts.DryRun = dry
		sum, err := Upload(t.Context(), opts)
		if err != nil || sum.SkippedSegments[SkipMissingCwd] != 1 || len(sum.Planned) != 0 || len(received()) != 0 {
			t.Fatalf("obsolete worktree routed: dry=%t %+v err=%v", dry, sum, err)
		}
	}
	opts.Holdings = holdingsFunc(func(_ context.Context, _ routing.Project, ids []string) (HeldSet, error) {
		t.Errorf("worktree IDs exposed: %v", ids)
		return NewHeldSet(), nil
	})
	check(true)
	if _, err := store.db.Exec(`CREATE TRIGGER block_claim BEFORE INSERT ON meta WHEN NEW.key GLOB 'worktree:*'
		BEGIN SELECT RAISE(ABORT, 'cannot save worktree claim'); END`); err != nil {
		t.Fatal(err)
	}
	check(false)
	var version int
	if err := store.db.QueryRow("SELECT parser_version FROM scan_cache WHERE session_id = 's-0'").Scan(&version); err != nil || version != scanCacheParserVersion-1 {
		t.Fatalf("lost evidence after a failed write: version=%d err=%v", version, err)
	}
	if _, err := store.db.Exec("DROP TRIGGER block_claim"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".git", "config"), []byte("[remote \"origin\"]\nurl = https://github.com/org-b/app.git\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	check(false)
	check(false)
	if err := store.pruneScanCache(opts.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	check(true)
	check(false)
	row.segments[0].WorktreeRemote = "https://github.com/org-b/app"
	if err := store.putScanCacheRows([]scanCacheRow{row}, opts.Now()); err != nil {
		t.Fatal(err)
	}
	seg := src.segments["s-0"][0]
	if worktreeOrigins(t.Context(), opts)[worktreeKey(cwd)].verified(t.Context(), seg) {
		t.Fatal("pruning forgot the previous worktree owner")
	}
	if err := os.WriteFile(filepath.Join(repo, ".git", "config"), []byte("[remote \"origin\"]\nurl = https://github.com/org-a/app.git\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	row.segments[0].WorktreeRemote = "https://github.com/org-a/app"
	if err := store.putScanCacheRows([]scanCacheRow{row}, opts.Now()); err != nil {
		t.Fatal(err)
	}
	if !worktreeOrigins(t.Context(), opts)[worktreeKey(cwd)].verified(t.Context(), seg) {
		t.Fatal("freshly observed worktree should be recoverable")
	}
}

func TestWorktreeOldOwnerVetoesCurrentWitness(t *testing.T) {
	_, cwd, _ := missingWorktree(t)
	opts := Options{StateDir: t.TempDir(), Account: "acc1", Profile: "default"}
	store := openTestStore(t, opts.StateDir)
	opts.store = store
	seg := agents.HistorySegment{SourceSystem: "claude", SessionID: "s-0", Cwd: cwd}
	old := scanCacheRow{sourceSystem: "claude", sessionID: "s-0", segments: []cachedSegment{{Cwd: cwd, WorktreeRemote: "https://github.com/org-b/app", RecordCount: 1}}}
	if err := store.putScanCacheRows([]scanCacheRow{old}, time.Now().Add(-100*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec("UPDATE scan_cache SET parser_version = ?", scanCacheParserVersion-1); err != nil {
		t.Fatal(err)
	}
	seedWorktreeCache(t, opts, cachedSegment{Cwd: cwd, FallbackRepoURL: "https://github.com/org-a/app", RecordCount: 1})
	for _, phase := range []string{"upgrade", "prune"} {
		origins := worktreeOrigins(t.Context(), opts)
		if origin, known := origins[worktreeKey(cwd)]; !known || origin.verified(t.Context(), seg) {
			t.Fatalf("%s: historical owner did not veto the new witness", phase)
		}
		if err := store.pruneScanCache(time.Now().Add(-90 * 24 * time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestNestedWorktreeClaimCannotAuthorizeRoot(t *testing.T) {
	_, cwd, _ := missingWorktree(t)
	opts := Options{StateDir: t.TempDir(), Account: "acc1", Profile: "default"}
	seedWorktreeCache(t, opts, cachedSegment{Cwd: filepath.Join(cwd, "sub"), FallbackRepoURL: "https://github.com/org-a/app", RecordCount: 1})
	if origin, known := worktreeOrigins(t.Context(), opts)[worktreeKey(cwd)]; !known || origin.remote != "" {
		t.Fatal("nested evidence must claim the root without authorizing it")
	}
}

func TestWorktreeOwnerConflictSurvivesCacheExpiry(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		durable, linked, expireBoth bool
	}{
		{"linked owners", true, true, false},
		{"both rows expire", true, true, true},
		{"unlinked conflicting owner", false, false, false},
		{"unlinked and linked rows expire", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, cwd, _ := missingWorktree(t)
			dir := t.TempDir()
			store := openTestStore(t, dir)
			opts := Options{StateDir: dir, Account: "acc1", Profile: "default", store: store}
			now := time.Now()
			stale := now.Add(-91 * 24 * time.Hour)
			a := scanCacheRow{sourceSystem: "codex", sessionID: "witness", segments: []cachedSegment{{Cwd: cwd, WorktreeRemote: "https://github.com/org-a/app", RecordCount: 1}}}
			b := scanCacheRow{sourceSystem: "claude", sessionID: "s-0", segments: []cachedSegment{{Cwd: cwd, FallbackRepoURL: "https://github.com/org-b/app", RecordCount: 1}}}
			if tc.linked {
				b.segments[0].WorktreeRemote, b.segments[0].FallbackRepoURL = b.segments[0].FallbackRepoURL, ""
			}
			put := func(row scanCacheRow, at time.Time) {
				t.Helper()
				if err := store.putScanCacheRows([]scanCacheRow{row}, at); err != nil {
					t.Fatal(err)
				}
			}
			key := worktreeKey(cwd)
			seg := agents.HistorySegment{SourceSystem: "claude", SessionID: "s-0", Cwd: cwd}
			if tc.durable {
				put(a, now)
				if !worktreeOrigins(t.Context(), opts)[key].verified(t.Context(), seg) {
					t.Fatal("missing initial owner")
				}
			}
			put(b, stale)
			if tc.expireBoth {
				put(a, stale)
			} else {
				put(a, now)
			}
			for _, phase := range []string{"conflict", "pruned", "refreshed"} {
				if origin, ok := worktreeOrigins(t.Context(), opts)[key]; !ok || origin.verified(t.Context(), seg) {
					t.Fatalf("%s: recovered conflicting owner", phase)
				}
				var owner string
				if err := store.db.QueryRow("SELECT value FROM meta WHERE key=?", key).Scan(&owner); err != nil || owner != "ambiguous" {
					t.Fatalf("%s: claim=%q err=%v", phase, owner, err)
				}
				if phase == "conflict" {
					if err := store.pruneScanCache(now.Add(-scanCachePruneAge)); err != nil {
						t.Fatal(err)
					}
				} else {
					put(a, now)
				}
			}
		})
	}
}
