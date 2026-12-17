package history

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/delivery"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
)

func commitTarget(t *testing.T, root string) RouteTarget {
	t.Helper()
	loc, co, reason := locateSegmentCheckout(t.Context(), agents.HistorySegment{Cwd: root})
	if reason != "" {
		t.Fatal(reason)
	}
	target := RouteTarget{Location: loc, Checkout: co}
	target.Project.ProjectID = hookruntest.ProjectID
	target.Project.Policy = hookruntest.Admitting(co.Root)
	target.Project.Policy.GitHooks = true
	return target
}

func TestHistoryCommitEqualsPostCommit(t *testing.T) {
	root, state, sp := hookruntest.Project(t)
	target := commitTarget(t, root)
	at := time.Now().UTC()
	env := hookrun.Env{StateDir: state, Now: at, Cwd: root, Policy: target.Project.Policy, Spool: sp}
	r, err := env.Repo(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"note.txt", "hand.txt"} {
		hookruntest.WriteFile(t, root, name, "Gold\n")
	}
	hookruntest.WriteFile(t, root, "image.bin", "\x00\x01")
	const id = "session-1"
	paths := []string{"note.txt", "image.bin"}
	if err := r.Store.Touch(session.Session{ID: id, Tool: "codex"}, paths, at); err != nil {
		t.Fatal(err)
	}
	commitGit(t, root, "add", "-A")
	output := commitGit(t, root, "commit", "-m", "Gold wren", "-m", "Agent-Session-Id: "+id+"\nAgent-Tool: codex")
	if err := hookrun.PostCommit(t.Context(), env); err != nil {
		t.Fatal(err)
	}
	events := hookruntest.Named(hookruntest.Spooled(t, sp), semconv.TermaCommitEvent)
	if len(events) != 1 {
		t.Fatalf("got %d hook events", len(events))
	}
	want, err := delivery.HookLogs(target.Project.ProjectID, events[0])
	if err != nil {
		t.Fatal(err)
	}
	commitGit(t, root, "switch", "-c", "today")
	commitGit(t, root, "commit", "--allow-empty", "-m", "Later")
	b := commitSession{timedOut: &sync.Map{}}
	seg := agents.HistorySegment{SessionID: id, Cwd: root, Git: []agents.HistoryGit{{Tool: "codex", At: at, Edits: paths}}}
	b.enrich(t.Context(), &seg, target, time.Time{})
	seg.Git = []agents.HistoryGit{{Tool: "codex", At: at, Command: "git commit -m 'Gold wren'", Output: output}}
	b.enrich(t.Context(), &seg, target, time.Time{})
	if !proto.Equal(want, seg.SupplementalLogs) {
		t.Fatalf("hook %v\nhistory %v", want, seg.SupplementalLogs)
	}
	prepared, _ := PrepareSegment(seg, confFilter(), target.Project.Policy, relay.StampOptions{Checkout: target.Checkout})
	if !strings.Contains(prepared.Logs.String(), semconv.TermaCommitFileStatsKey) || strings.Contains(prepared.Logs.String(), semconv.TermaRepositoryWorktreeLinkedKey) {
		t.Fatal("expected hook record without relay worktree attribute")
	}
}

func TestHistoryCommitSymlink(t *testing.T) {
	root := hookruntest.InitRepo(t)
	link := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, link); err != nil {
		t.Skip(err)
	}
	target := commitTarget(t, link)
	b := commitSession{timedOut: &sync.Map{}}
	seg := agents.HistorySegment{SessionID: "s", Cwd: link, Git: []agents.HistoryGit{{Tool: "codex", At: time.Now(), Edits: []string{"a", filepath.Join(link, "b")}}}}
	b.enrich(t.Context(), &seg, target, time.Time{})
	if edits := b.edits[target.Checkout.Root]; edits["a"].Tool != "codex" || edits["b"].Tool != "codex" {
		t.Fatalf("missing owners %v", b.edits)
	}
}

func TestHistoryCommitFallback(t *testing.T) {
	root := hookruntest.InitRepo(t)
	target := commitTarget(t, root)
	commitGit(t, root, "commit", "--allow-empty", "-m", "seed")
	hookruntest.WriteFile(t, root, "file", "Gold\n")
	commitGit(t, root, "add", "file")
	out := commitGit(t, root, "commit", "-m", "Gold wren")
	sha := commitGit(t, root, "rev-parse", "HEAD")
	at := time.Now()
	for _, test := range []struct {
		name   string
		change func(*RouteTarget, *agents.HistoryGit)
	}{
		{"title", func(_ *RouteTarget, c *agents.HistoryGit) { c.Output = strings.ReplaceAll(out, "Gold", "Silver") }},
		{"counts", func(_ *RouteTarget, c *agents.HistoryGit) {
			c.Output = strings.ReplaceAll(out, "1 insertion", "2 insertions")
		}},
		{"files", func(_ *RouteTarget, c *agents.HistoryGit) { c.Output = strings.ReplaceAll(out, "1 file", "2 files") }},
		{"gone commit", func(_ *RouteTarget, c *agents.HistoryGit) { c.Output = strings.ReplaceAll(out, sha[:7], "0000000") }},
		{"capture off", func(r *RouteTarget, _ *agents.HistoryGit) { r.Project.Policy.GitHooks = false }},
		{"other project", func(r *RouteTarget, _ *agents.HistoryGit) {
			r.Project.Policy.Repositories = []string{"github.com/other/repo"}
		}},
		{"other checkout", func(r *RouteTarget, _ *agents.HistoryGit) { r.Checkout.Root = hookruntest.InitRepo(t) }},
		{"past cutoff", func(_ *RouteTarget, c *agents.HistoryGit) { c.At = at.Add(time.Second) }},
		{"gone repo", func(_ *RouteTarget, _ *agents.HistoryGit) {
			if err := os.Rename(root, root+"-moved"); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.Rename(root+"-moved", root); err != nil {
					t.Error(err)
				}
			})
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := target
			call := agents.HistoryGit{Tool: "claude-code", At: at, Command: "git commit", Output: out, SetID: func(string) { t.Error("unexpected full ID") }}
			test.change(&r, &call)
			seg := agents.HistorySegment{SessionID: "session-1", Cwd: root, Git: []agents.HistoryGit{{Tool: call.Tool, At: at, Edits: []string{"file"}}, call}}
			b := commitSession{timedOut: &sync.Map{}}
			b.enrich(t.Context(), &seg, r, at)
			if seg.SupplementalLogs != nil {
				t.Fatal("unexpected commit")
			}
		})
	}
}

func TestHistoryCommitLimit(t *testing.T) {
	root := hookruntest.InitRepo(t)
	target := commitTarget(t, root)
	hookruntest.WriteFile(t, root, "file", "bird\n")
	commitGit(t, root, "add", "file")
	out := commitGit(t, root, "commit", "-m", "flock")
	b := commitSession{timedOut: &sync.Map{}, attempts: 63}
	for i := range 2 {
		seg := agents.HistorySegment{SessionID: "same", Cwd: root, Git: []agents.HistoryGit{{Tool: "codex", At: time.Now(), Edits: []string{"file"}}, {Tool: "codex", Command: "git commit", Output: out, At: time.Now()}}}
		b.enrich(t.Context(), &seg, target, time.Time{})
		if (seg.SupplementalLogs != nil) != (i == 0) {
			t.Fatalf("limit failed on segment %d", i)
		}
	}
	if b.attempts != 64 {
		t.Fatal("looked up too many commits")
	}
}

func TestHistoryCommitAmbiguous(t *testing.T) {
	root := hookruntest.InitRepo(t)
	hookruntest.WriteFile(t, root, "file", "Gold\n")
	commitGit(t, root, "add", "file")
	commitGit(t, root, "write-tree")
	const raw = "tree 18dd6ec86a561855e8c60838731af336d1c6bc07\nauthor A <a@example.test> 1000000000 +0000\ncommitter A <a@example.test> 1000000000 +0000\n\n"
	for _, n := range []string{"5002", "5243"} {
		hookruntest.WriteFile(t, root, "candidate", raw+n+"\n")
		sha := commitGit(t, root, "hash-object", "-w", "-t", "commit", "candidate")
		if !strings.HasPrefix(sha, "87112c1") {
			t.Fatalf("bad collision fixture %s", sha)
		}
		if n == "5002" {
			c, ok := gitx.HistoryCommit(t.Context(), root, filepath.Join(root, ".git"), "87112c1")
			if !ok || c.SHA != sha {
				t.Fatal("unique prefix didn't resolve")
			}
		}
	}
	if _, ok := gitx.HistoryCommit(t.Context(), root, filepath.Join(root, ".git"), "87112c1"); ok {
		t.Fatal("accepted ambiguous prefix")
	}
}

func TestHistoryCommitTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	root := hookruntest.InitRepo(t)
	target := commitTarget(t, root)
	other := hookruntest.InitRepo(t)
	healthy := commitTarget(t, other)
	hookruntest.WriteFile(t, other, "note", "note\n")
	commitGit(t, other, "add", "note")
	out := commitGit(t, other, "commit", "-m", "Gold wren")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte("#!/bin/sh\nexec /bin/sleep 10\n"), 0755); err != nil {
		t.Fatal(err)
	}
	path := os.Getenv("PATH")
	t.Setenv("PATH", dir)
	b := commitSession{timedOut: &sync.Map{}}
	call := agents.HistoryGit{Tool: "codex", At: time.Now(), Command: "git commit", Output: out}
	edit := agents.HistoryGit{Tool: "codex", At: call.At, Edits: []string{"note"}}
	seg := agents.HistorySegment{SessionID: "s", Cwd: root, Git: []agents.HistoryGit{edit, call, call}}
	start := time.Now()
	b.enrich(t.Context(), &seg, target, time.Time{})
	if d := time.Since(start); seg.SupplementalLogs != nil || d < 400*time.Millisecond || d > 3*time.Second || b.attempts != 1 {
		t.Fatalf("attempts=%d duration=%s", b.attempts, d)
	}
	seg.SessionID = "other"
	next := commitSession{timedOut: b.timedOut}
	next.enrich(t.Context(), &seg, target, time.Time{})
	if next.attempts != 0 {
		t.Error("timed out checkout retried in another session")
	}
	t.Setenv("PATH", path)
	seg.Cwd, seg.Git = other, []agents.HistoryGit{edit, call}
	b.enrich(t.Context(), &seg, healthy, time.Time{})
	if seg.SupplementalLogs == nil {
		t.Fatal("healthy repository skipped")
	}
}

func TestHistoryCommitCommands(t *testing.T) {
	for _, cmd := range []string{"echo 'git commit'", "git -C elsewhere commit", "git -C /different commit", "git -C $dir commit", "git -C /sample/../somewhere commit", "cd elsewhere && git commit", "git commit || true", "git commit; git commit", "GIT_DIR=/other git commit", "git commit &", "git commit-tree", "git commit | cat", "git add . && ! git commit"} {
		if _, ok := commitCommand(cmd, "/sample", "/sample/sub"); ok {
			t.Errorf("accepted %q", cmd)
		}
	}
	for _, cmd := range []string{"git commit -m 'Gold wren'", "git add . && git commit -m \"$(cat <<'EOF'\nGold wren\nEOF\n)\""} {
		if _, ok := commitCommand(cmd, "/sample", "/sample/sub"); !ok {
			t.Errorf("rejected %q", cmd)
		}
	}
}

func FuzzHistoryCommitSummary(f *testing.F) {
	f.Add("git commit", "[main 123abcd] Gold wren\n 2 files changed, 2 insertions(+), 1 deletion(-)")
	f.Add("git commit", "[main 123abcd] Gold wren\n 1 file changed, 1 insertion(+)")
	f.Fuzz(func(t *testing.T, cmd, out string) {
		s, ok := parseCommit(cmd, out, "/sample", "/sample")
		if ok && (len(s.short) < 7 || len(s.short) > 64 || strings.Trim(s.short, "0123456789abcdef") != "" || s.title == "" || s.files < 1 || s.added < 0 || s.deleted < 0) {
			t.Fatalf("invalid summary %+v", s)
		}
	})
}

func TestHistoryCommitReadOnly(t *testing.T) {
	root := hookruntest.InitRepo(t)
	hookruntest.WriteFile(t, root, "note.txt", "A note\n")
	hookruntest.WriteFile(t, root, ".gitattributes", "*.txt diff=probe\n")
	commitGit(t, root, "add", "-A")
	commitGit(t, root, "commit", "-m", "test")
	sha := commitGit(t, root, "rev-parse", "HEAD")
	dir := filepath.Join(root, ".git")
	commitGit(t, root, "config", "diff.probe.textconv", "touch external-ran")
	commitGit(t, root, "config", "diff.external", "touch external-ran")
	commitGit(t, root, "config", "core.fsmonitor", "touch external-ran")
	commitGit(t, root, "config", "log.showSignature", "true")
	files := []string{".git/index", ".git/config", ".git/HEAD", ".git/refs/heads/main", "note.txt"}
	before := map[string]string{}
	for _, path := range files {
		before[path] = hookruntest.ReadFile(t, root, path)
	}
	t.Setenv("GIT_OBJECT_DIRECTORY", t.TempDir())
	t.Setenv("GIT_EXTERNAL_DIFF", "touch external-ran")
	head, ok := gitx.HistoryCommit(t.Context(), root, dir, sha[:7])
	if !ok || head.SHA != sha || len(head.Files) != 2 {
		t.Fatalf("lookup %+v, ok=%v", head, ok)
	}
	if _, err := os.Stat(filepath.Join(root, "external-ran")); !os.IsNotExist(err) {
		t.Fatal("external command executed")
	}
	for path, want := range before {
		if hookruntest.ReadFile(t, root, path) != want {
			t.Errorf("%s changed", path)
		}
	}
}

func TestHistoryCommitPolicyRecheck(t *testing.T) {
	now := time.Now()
	before, after := twoOrgState(now, false), twoOrgState(now, false)
	before.Projects[0].Policy.GitHooks = true
	if routingPoliciesMatch(before, after, now) {
		t.Fatal("missed git capture becoming disabled")
	}
}

func TestHistoryCommitAmend(t *testing.T) {
	root := hookruntest.InitRepo(t)
	target := commitTarget(t, root)
	at := time.Now()
	commitGit(t, root, "commit", "--allow-empty", "-m", "seed")
	hookruntest.WriteFile(t, root, "note.txt", "Gold\n")
	commitGit(t, root, "add", "note.txt")
	first := commitGit(t, root, "commit", "-m", "First")
	firstID := commitGit(t, root, "rev-parse", "HEAD")
	hookruntest.WriteFile(t, root, "nest.txt", "Gold\n")
	commitGit(t, root, "add", "nest.txt")
	second := commitGit(t, root, "commit", "--amend", "-m", "Second")
	secondID := commitGit(t, root, "rev-parse", "HEAD")
	seg := agents.HistorySegment{SessionID: "s", Cwd: root, Git: []agents.HistoryGit{
		{Tool: "codex", At: at, Edits: []string{"note.txt"}},
		{Tool: "codex", At: at, Command: "git commit -m First", Output: first},
		{Tool: "codex", At: at, Edits: []string{"nest.txt"}},
		{Tool: "codex", At: at, Command: "git commit --amend -m Second", Output: second},
	}}
	b := commitSession{timedOut: &sync.Map{}}
	b.enrich(t.Context(), &seg, target, time.Time{})
	got := seg.SupplementalLogs.GetResourceLogs()
	if len(got) != 2 || !strings.Contains(got[0].String(), firstID) || !strings.Contains(got[1].String(), secondID) || !strings.Contains(got[1].String(), "note.txt") || !strings.Contains(got[1].String(), "nest.txt") {
		t.Fatalf("missing amendment: %v\n%s", got, second)
	}
}

func TestHistoryCommitCheckpointReplay(t *testing.T) {
	root := hookruntest.InitRepo(t)
	target := commitTarget(t, root)
	hookruntest.WriteFile(t, root, "note", "Finch\n")
	commitGit(t, root, "add", "note")
	out := commitGit(t, root, "commit", "-m", "Bird")
	now := time.Now()
	slow := &sync.Map{}
	build := func(id string, prior int) Chunk {
		seg := makeNativeSegment("claude", id, root, "hello", now)
		seg.Git = []agents.HistoryGit{{Tool: "claude-code", At: now, Edits: []string{"note"}}, {Tool: "claude-code", At: now, Command: "git commit", Output: out}}
		b := commitSession{timedOut: slow}
		for range prior {
			b.enrich(t.Context(), &seg, target, time.Time{})
			seg.SupplementalLogs = nil
		}
		b.enrich(t.Context(), &seg, target, time.Time{})
		logs := seg.NativeLogs
		logs.ResourceLogs = append(logs.ResourceLogs, seg.SupplementalLogs.GetResourceLogs()...)
		body, err := proto.Marshal(logs)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("session=%s, resources=%d, bytes=%d", id, len(logs.ResourceLogs), len(body))
		return Chunk{Path: otlpLogsPath, Body: body}
	}
	ck := newChunkCheckpointer(checkpointState{})
	first := build("session", 0)
	if !strings.Contains(string(first.Body), semconv.TermaCommitFileStatsKey) {
		t.Fatal("missing commit")
	}
	if _, err := ck.observe(first); err != nil {
		t.Fatal(err)
	}
	acked, hash := ck.acked()
	if strings.Contains(string(build("other", maxCommitLookups).Body), semconv.TermaCommitFileStatsKey) {
		t.Fatal("exceeded session limit")
	}
	retry := newChunkCheckpointer(checkpointState{acked: acked, hash: hash})
	if skip, err := retry.observe(build("session", 0)); err != nil || !skip {
		t.Fatalf("acknowledged prefix must match: skip=%v err=%v", skip, err)
	}
}
