package history

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func TestExistingLedgerRequiresIdentity(t *testing.T) {
	for _, k := range []string{"profile", "account", "schema_version"} {
		dir := t.TempDir()
		s := openTestStore(t, dir)
		if _, err := s.db.Exec("DELETE FROM meta WHERE key=?", k); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if reopened, err := OpenStoreForUpload(dir, "acc1", "default"); err == nil {
			_ = reopened.Close()
			t.Errorf("adopted ledger without %s", k)
		}
	}
}

func TestRelativeLedgerUnderCurrentDirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	dir := filepath.Base(t.TempDir())
	s := openTestStore(t, dir)
	if _, err := os.Stat(filepath.Join(profileDir(dir), historyDBName)); err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceRouteState(sampleLegacyState("one")); err != nil {
		t.Fatal(err)
	}
	if _, found, err := LoadState(dir, "acc1", "default", "one", "p-one"); err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
}

func TestNewerCompletionReplacesOnlyMatchingFailure(t *testing.T) {
	dir := t.TempDir()
	s := openTestStore(t, dir)
	st := NewRouteState("acc1", "default", "one", "project")
	for _, id := range []string{"older", "same", "newer", "other"} {
		st.MarkFailed("claude", id, storeNow, "failed", 1)
	}
	st.MarkInProgress("claude", "partial", storeNow, 1, 1)
	partial := SessionKey("claude", "partial")
	rec := st.InProgress[partial]
	rec.AckedChunks, rec.AckedChainHash = 2, "original"
	st.InProgress[partial] = rec
	if err := s.ReplaceRouteState(st); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	stray := NewRouteState("acc1", "default", "one", "project")
	for i, id := range []string{"older", "same", "newer"} {
		stray.MarkDone("claude", id, storeNow.Add(time.Duration(i-1)*time.Hour), 1, 1)
	}
	stray.MarkDone("claude", "partial", storeNow.Add(time.Hour), 5, 5)
	stray.SetStreamOffsets("claude", "newer", map[string]int64{"": 25})
	path := writeLegacy(t, dir, stray)
	if err := os.WriteFile(path+migratedSuffix, []byte("prior"), 0600); err != nil {
		t.Fatal(err)
	}
	s = openTestStore(t, dir)
	got, _, err := s.LoadRouteState("one", "project")
	if err != nil || len(got.Failed) != 3 || len(got.Done) != 1 || !got.IsDone(SessionKey("claude", "newer")) {
		t.Errorf("failed=%d completed=%d err=%v", len(got.Failed), len(got.Done), err)
	}
	if got.Done[SessionKey("claude", "newer")].StreamOffsets[""] != 25 || got.InProgress[partial].AckedChunks != 2 || got.InProgress[partial].AckedChainHash != "original" {
		t.Error("lost completion offset or interrupted checkpoint")
	}
	if b, err := os.ReadFile(path + migratedSuffix); err != nil || string(b) != "prior" {
		t.Error("lost earlier backup")
	}
}

func TestBadLegacyEnrollmentDoesNotBlockAnotherRoute(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	a := initTestGitRepo(t, "https://github.com/org-a/app.git")
	b := initTestGitRepo(t, "https://github.com/org-b/secret.git")
	srv, received := captureServer(t)
	state := twoOrgState(now, true)
	src := numberedSessions(a, 2, now)
	src.segments["s-02"][0].Cwd = b
	opts := uploadOpts(dir, state, srv, now, src)
	bad := writeLegacy(t, dir, sampleLegacyState(state.Projects[0].EnrollmentID))
	if err := os.WriteFile(bad, []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, dry := range []bool{true, false, true, false} {
		opts.DryRun = dry
		sum, err := Upload(t.Context(), opts)
		if err != nil || len(sum.ProjectIssues) != 1 || sum.ProjectIssues[0].EnrollmentID != state.Projects[0].EnrollmentID {
			t.Fatalf("dry=%v issues=%v err=%v", dry, sum.ProjectIssues, err)
		}
		if len(received()["project-a"]) != 0 {
			t.Fatal("sent blocked enrollment")
		}
	}
	if len(received()["project-b"]) == 0 {
		t.Fatal("healthy project did not send")
	}
	if data, err := os.ReadFile(bad); err != nil || string(data) != "broken" {
		t.Fatal("changed damaged file")
	}
}

func TestWarmScanDoesNotRewriteRows(t *testing.T) {
	r := newCacheRig(t)
	r.scan(r.src, r.resolver, r.src.files)
	s := openTestStore(t, r.stateDir)
	if _, err := s.db.Exec("CREATE TABLE writes(n INTEGER); CREATE TRIGGER count_writes AFTER INSERT ON scan_cache BEGIN INSERT INTO writes VALUES(1); END"); err != nil {
		t.Fatal(err)
	}
	r.scan(r.src, r.resolver, r.src.files)
	var n int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM writes").Scan(&n); err != nil || n != 0 {
		t.Fatalf("cache inserts=%d err=%v", n, err)
	}
}

func TestOldUnfinishedFamilyIsInFirstWave(t *testing.T) {
	now := time.Now()
	repo := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	src := numberedSessions(repo, defaultWaveFamilies+1, now)
	srv, _ := orderServer(t)
	opts := uploadOpts(t.TempDir(), singleProjectRoutingState(now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true), srv, now, src)
	st := NewRouteState(opts.Account, opts.Profile, "enr-project-a", "project-a")
	id := src.files[defaultWaveFamilies].SessionID
	st.MarkInProgress("claude", id, now, 0, 0, now)
	if err := SaveState(opts.StateDir, st); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var first string
	opts.Progress = func(ev ProgressEvent) {
		if ev.Kind == ProgressSessionStart && first == "" {
			first = ev.SessionID
			cancel()
		}
	}
	_, _ = Upload(ctx, opts)
	if first != id {
		t.Fatalf("first=%q want resumed %q", first, id)
	}
}

func TestWaveProgressCountsOnlyRoutedSessions(t *testing.T) {
	now := time.Now()
	repo := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	src := numberedSessions(repo, 7, now)
	for _, file := range src.files[2:] {
		src.segments[file.SessionID] = []agents.HistorySegment{{Cwd: "relative", RecordCount: 1}, {Cwd: "", RecordCount: 1}}
	}
	srv, _ := orderServer(t)
	opts := uploadOpts(t.TempDir(), singleProjectRoutingState(now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true), srv, now, src)
	opts.Supervised = true
	opts.Now = func() time.Time { return now }
	opts.JobGeneration = 1
	opts.Workers = 1
	opts.Holdings = holdingsFunc(func(ctx context.Context, _ routing.Project, ids []string) (HeldSet, error) {
		st, found, err := ReadBackfillStatus(ctx, opts.StateDir, opts.Account, opts.Profile)
		if err != nil || !found || st.SessionsRemaining != 2 || len(ids) != 2 {
			t.Errorf("status at first lookup: %+v, IDs=%v, err=%v", st, ids, err)
		}
		return NewHeldSet(), nil
	})
	var remaining int
	opts.Progress = func(ev ProgressEvent) {
		if ev.Kind == ProgressSessionDone {
			now = now.Add(3 * time.Second)
		}
		if ev.Kind == ProgressSessionStart && ev.Index == 2 {
			st, _, err := ReadBackfillStatus(t.Context(), opts.StateDir, opts.Account, opts.Profile)
			if err != nil {
				t.Error(err)
			}
			remaining = st.SessionsRemaining
		}
	}
	sum, err := Upload(t.Context(), opts)
	if err != nil || sum.SentSessions != 2 || remaining != 1 {
		t.Fatalf("sent=%d remaining after first=%d err=%v", sum.SentSessions, remaining, err)
	}
}

func TestCodexCacheCannotAuthorizeMalformedMetadata(t *testing.T) {
	_, sources := historySources(t)
	var src agents.HistorySource
	for _, s := range sources {
		if s.SourceSystem() == "codex" {
			src = s
			break
		}
	}
	if src == nil {
		t.Fatal("missing Codex source")
	}
	e := newConfEnv(t, src, codexConformanceDriver())
	id := confUUID("codex", "broken", 1)
	newCodexConfRollout(e).add("session_meta", map[string]any{"id": id, "git": map[string]any{"repository_url": 42}}).turn("turn-1", e.repoA).user("hidden").done("turn-1").write(e, id)
	f := e.discover()[0]
	f.CacheToken = ""
	fp, ok := fingerprintHistoryFile(src, f)
	if !ok {
		t.Fatal("expected cacheable transcript")
	}
	srv, received := captureServer(t)
	opts := uploadOpts(e.stateDir, personalHistoryState(e.now), srv, e.now, src)
	opts.Account = opts.State.Account
	opts.Transport.SignIn = &fakeSignIn{account: opts.Account, tokens: []string{"tok"}}
	opts.ConsentFor = selectedAgents("codex")
	opts.Filter = confFilter()
	s, err := OpenStoreForUpload(e.stateDir, opts.Account, opts.Profile)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.putScanCacheRows([]scanCacheRow{{sourceSystem: "codex", sessionID: id, fp: fp, segments: []cachedSegment{{Cwd: e.repoA, RecordCount: 1}}}}, e.now); err != nil {
		t.Fatal(err)
	}
	opts.Holdings = holdingsFunc(func(context.Context, routing.Project, []string) (HeldSet, error) {
		t.Error("stale cache exposed session ID")
		return NewHeldSet(), nil
	})
	for _, dry := range []bool{true, false, false} {
		opts.DryRun = dry
		sum, err := Upload(t.Context(), opts)
		if err != nil || sum.SkippedSessions[SkipUnreadable] != 1 || len(received()) != 0 {
			t.Fatalf("dry=%v unreadable=%d received=%d err=%v", dry, sum.SkippedSessions[SkipUnreadable], len(received()), err)
		}
	}
}

func TestCodexCacheOwnerSurvivesFilteredPreview(t *testing.T) {
	_, cwd, _ := missingWorktree(t)
	now := time.Now()
	path := filepath.Join(t.TempDir(), "transcript")
	writeOldFile(t, path, now)
	src := sessionsSource("claude", cwd, now, agents.HistoryFile{SessionID: "s-0", Path: path, ModTime: now.Add(-time.Hour * 3)})
	srv, received := captureServer(t)
	opts := uploadOpts(t.TempDir(), twoOrgState(now, true), srv, now, src)
	seedWorktreeCache(t, opts, cachedSegment{Cwd: cwd, WorktreeRemote: "https://github.com/org-a/app", RecordCount: 1})
	opts.DryRun = true
	sum, err := Upload(t.Context(), opts)
	if err != nil || len(sum.Planned) != 1 || sum.Planned[0].ProjectID != "project-a" || len(received()) != 0 {
		t.Fatalf("lost previous Codex owner in Claude-only preview: %+v err=%v", sum, err)
	}
}

func TestCodexRepeatedMetadataCannotRerouteHistory(t *testing.T) {
	_, sources := historySources(t)
	for _, src := range sources {
		if src.SourceSystem() != "codex" {
			continue
		}
		e := newConfEnv(t, src, codexConformanceDriver())
		onlyPrivate, mixed, damaged := confUUID("codex", "meta", 1), confUUID("codex", "meta", 2), confUUID("codex", "meta", 3)
		excluded := []string{"PRIVATE_CANARY", "DAMAGED_CANARY", "INVALID_CANARY", onlyPrivate, damaged}
		for i, remote := range []string{
			"invalid-origin",
			"https://github.com/org/../private.git",
			"https://github.com/org//private.git",
			"https://github.com/org/*.git",
		} {
			id := confUUID("codex", "meta", i+4)
			excluded = append(excluded, id)
			newCodexConfRollout(e).add("session_meta", map[string]any{"id": id, "cwd": e.repoA, "git": map[string]string{"repository_url": remote}}).
				user("INVALID_CANARY").meta(id, e.repoA, nil).write(e, id)
		}
		child, parent := confUUID("codex", "meta", 8), confUUID("codex", "meta", 9)
		excluded = append(excluded, child, parent, "PRIVATE_AGENT")
		spawn := map[string]string{"parent_thread_id": parent, "agent_nickname": "PRIVATE_AGENT", "agent_path": "PRIVATE_AGENT"}
		newCodexConfRollout(e).add("session_meta", map[string]any{
			"id": child, "cwd": e.repoA, "git": map[string]string{"repository_url": confRemoteC},
			"source": map[string]any{"subagent": map[string]any{"thread_spawn": spawn}},
		}).user("PRIVATE_CANARY").meta(child, e.repoA, nil).user("SECOND_PROMPT").write(e, child)
		badChild := confUUID("codex", "meta", 11)
		excluded = append(excluded, badChild)
		spawn["depth"] = "1"
		newCodexConfRollout(e).meta(badChild, e.repoC, map[string]any{"subagent": map[string]any{"thread_spawn": spawn}}).
			meta(badChild, e.repoA, nil).user("SECOND_PROMPT").write(e, badChild)
		alias := confUUID("codex", "meta", 10)
		excluded = append(excluded, alias)
		newCodexConfRollout(e).add("session_meta", map[string]any{"id": alias, "cwd": e.repoA + "/", "git": map[string]string{"repository_url": confRemoteC}}).
			turn("alias", e.repoA).user("PRIVATE_CANARY").write(e, alias)
		for _, id := range []string{onlyPrivate, mixed} {
			r := newCodexConfRollout(e).add("session_meta", map[string]any{"id": id, "cwd": e.repoA, "git": map[string]string{"repository_url": confRemoteC}})
			r.user("PRIVATE_CANARY").meta(id, e.repoA, nil)
			if id == mixed {
				r.user("ALLOWED_CANARY")
			}
			r.write(e, id)
		}
		r := newCodexConfRollout(e).meta(damaged, e.repoA, nil).turn("turn-1", e.repoC)
		r.lines[len(r.lines)-1] = "\x00" + r.lines[len(r.lines)-1]
		r.user("DAMAGED_CANARY").write(e, damaged)
		srv, received := captureServer(t)
		opts := uploadOpts(e.stateDir, twoOrgState(e.now, false), srv, e.now, src)
		opts.ConsentFor, opts.Filter = selectedAgents("codex"), confFilter()
		s := openTestStore(t, e.stateDir)
		for _, file := range e.discover() {
			fp, ok := fingerprintHistoryFile(src, file)
			if !ok {
				t.Fatal("expected cacheable transcript")
			}
			row := scanCacheRow{sourceSystem: "codex", sessionID: file.SessionID, fp: fp, segments: []cachedSegment{{Cwd: e.repoA, RecordCount: 2}}}
			if err := s.putScanCacheRows([]scanCacheRow{row}, e.now); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.db.Exec("UPDATE scan_cache SET parser_version = 4"); err != nil {
			t.Fatal(err)
		}
		opts.Holdings = holdingsFunc(func(_ context.Context, _ routing.Project, ids []string) (HeldSet, error) {
			if len(ids) != 1 || ids[0] != mixed {
				t.Errorf("exposed private IDs: %v", ids)
			}
			return NewHeldSet(), nil
		})
		for _, dry := range []bool{true, false, false} {
			opts.DryRun = dry
			sum, err := Upload(t.Context(), opts)
			if err != nil || sum.SkippedSessions[SkipUnreadable] != 3 || dry && (len(sum.Planned) != 1 || sum.Planned[0].Sessions != 1) {
				t.Errorf("dry=%t sum=%+v err=%v", dry, sum, err)
			}
		}
		if len(received()) != 1 {
			t.Fatalf("unexpected recipients: %d", len(received()))
		}
		checkSent(t, received()["project-a"], []string{"ALLOWED_CANARY"}, excluded)
		return
	}
	t.Fatal("missing Codex source")
}
