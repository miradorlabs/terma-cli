package hookrun

import (
	"cmp"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
	"github.com/miradorlabs/terma-cli/internal/trailer"
)

func TestParsePushInput(t *testing.T) {
	a, b, z := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("0", 40)
	input := strings.Join([]string{
		"refs/heads/feature/parser " + a + " refs/heads/feature/parser " + b,
		"refs/heads/new " + a + " refs/heads/new " + z,
		"HEAD " + a + " refs/heads/review/x " + z,
		"(delete) " + z + " refs/heads/old " + b,
		"refs/tags/v1 " + a + " refs/tags/v1 " + z,
		"garbage",
		"refs/heads/x short refs/heads/x " + b,
		"",
	}, "\n")
	got := ParsePushInput(input)
	want := []PushRef{
		{LocalRef: "refs/heads/feature/parser", LocalSHA: a, RemoteRef: "refs/heads/feature/parser", RemoteSHA: b},
		{LocalRef: "refs/heads/new", LocalSHA: a, RemoteRef: "refs/heads/new", RemoteSHA: z},
		{LocalRef: "HEAD", LocalSHA: a, RemoteRef: "refs/heads/review/x", RemoteSHA: z},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

type pushRepo struct {
	t            *testing.T
	root, remote string
	stateDir     string
	sp           *spool.Spool
	project      string
}

func newPushRepo(t *testing.T) *pushRepo {
	t.Helper()
	root := hookruntest.InitRepo(t)
	remote := filepath.Join(t.TempDir(), "backup.git")
	p := &pushRepo{t: t, root: root, remote: remote, stateDir: t.TempDir(), project: hookruntest.ProjectID}
	p.git("init", "-q", "--bare", "-b", "main", remote)
	p.git("remote", "add", "backup", remote)
	p.git("commit", "-q", "--allow-empty", "-m", "init")
	p.git("push", "-q", "backup", "main")
	sp, err := hookruntest.OpenSpool(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p.sp = sp
	return p
}

func (p *pushRepo) git(args ...string) string {
	p.t.Helper()
	out, err := gitx.Git(context.Background(), p.root, args...)
	if err != nil {
		p.t.Fatalf("git %v: %v", args, err)
	}
	return out
}

func (p *pushRepo) sha(rev string) string { return p.git("rev-parse", rev) }

func (p *pushRepo) push(line string, args ...string) ([]spool.Event, bool) {
	p.t.Helper()
	fakeGit := exec.Command("sleep", "60")
	if err := fakeGit.Start(); err != nil {
		p.t.Fatal(err)
	}
	gitPushPID = func() int { return fakeGit.Process.Pid }
	var recorded string
	env := Env{StateDir: p.stateDir, Now: time.Now(), Cwd: p.root, Args: []string{"backup", p.remote},
		Stdin: strings.NewReader(line + "\n"), Spool: p.sp, Project: p.project, Policy: hookruntest.Admitting(p.root),
		AwaitPush: func(path string) { recorded = path }}
	if err := PrePush(context.Background(), env); err != nil {
		p.t.Fatal(err)
	}
	if recorded == "" {
		p.t.Fatal("pre-push recorded no push")
	}
	done := make(chan struct{})
	go func() { AwaitPush(context.Background(), env, recorded); close(done) }()
	_, err := gitx.Git(context.Background(), p.root, append([]string{"push", "-q", "backup"}, args...)...)
	select {
	case <-done:
		p.t.Fatal("the push was reported while git push still ran")
	case <-time.After(2 * pushPoll):
	}
	_ = fakeGit.Process.Kill()
	_ = fakeGit.Wait()
	<-done
	if _, statErr := os.Stat(recorded); statErr == nil {
		p.t.Error("the push record was left behind")
	}
	return hookruntest.Named(hookruntest.Spooled(p.t, p.sp), semconv.TermaPushEvent), err == nil
}

func pushLine(local, localSHA, remoteRef, remoteSHA string) string {
	return local + " " + localSHA + " " + remoteRef + " " + remoteSHA
}

const zero = "0000000000000000000000000000000000000000"

func sessionMaps(v any) []map[string]any {
	var out []map[string]any
	if list, ok := v.([]any); ok {
		for _, m := range list {
			out = append(out, m.(map[string]any))
		}
	}
	return out
}

func strs(v any) []string {
	var out []string
	if list, ok := v.([]any); ok {
		for _, s := range list {
			out = append(out, s.(string))
		}
	}
	return out
}

func TestPushReportsEachBranchOnceGitPushExits(t *testing.T) {
	defer func(f func() int) { gitPushPID = f }(gitPushPID)
	p := newPushRepo(t)

	p.git("checkout", "-q", "-b", "feature")
	p.git("commit", "-q", "--allow-empty", "-m", "agent work\n\nAgent-Session-Id: sess-1\nAgent-Tool: claude-code/2.1.3")
	c1 := p.sha("HEAD")
	events, ok := p.push(pushLine("refs/heads/feature", c1, "refs/heads/feature", zero), "feature")
	if !ok || len(events) != 1 {
		t.Fatalf("new branch: pushed %v, events %+v", ok, events)
	}
	a := events[0].Attrs
	if a[semconv.TermaPushStatusKey] != semconv.TermaPushStatusTrackingRefUpdated || a[semconv.TermaPushRangeKey] != semconv.TermaPushRangeNewBranch ||
		!slices.Equal(strs(a[semconv.TermaPushCommitsKey]), []string{c1}) || hookruntest.Num(a[semconv.TermaPushCommitCountKey]) != 1 ||
		a[semconv.TermaPushCommitsTruncatedKey] != false || !slices.Equal(strs(a[semconv.TermaPushSessionIDsKey]), []string{"sess-1"}) ||
		events[0].SessionID != "sess-1" || a[semconv.TermaPushRemoteNameKey] != "backup" || a[semconv.TermaPushRemoteRefKey] != "refs/heads/feature" ||
		a[semconv.TermaPushNewRevisionKey] != c1 || a[semconv.TermaPushOldRevisionKey] != nil || a[semconv.TermaPushForcedKey] != nil ||
		a[AttrProjectID] != hookruntest.ProjectID || a[semconv.VCSRepositoryURLFullKey] == nil {
		t.Errorf("new branch: %+v", a)
	}
	if got := sessionMaps(a[semconv.TermaPushSessionsKey]); !reflect.DeepEqual(got, []map[string]any{
		{"session_id": "sess-1", "agent": "claude-code", "agent_version": "2.1.3"},
	}) {
		t.Errorf("new branch sessions = %v", got)
	}
	if _, ok := a[semconv.TermaPushRemoteURLKey]; ok {
		t.Errorf("a local path went out as the remote's URL: %v", a[semconv.TermaPushRemoteURLKey])
	}

	p.git("commit", "-q", "--allow-empty", "-m", "by hand")
	c2 := p.sha("HEAD")
	events, _ = p.push(pushLine("refs/heads/feature", c2, "refs/heads/feature", c1), "feature")
	a = events[0].Attrs
	if ids, ok := a[semconv.TermaPushSessionIDsKey].([]any); !ok || len(ids) != 0 {
		t.Errorf("an unstamped push's session ids are %#v, not an empty list", a[semconv.TermaPushSessionIDsKey])
	}
	if a[semconv.TermaPushRangeKey] != semconv.TermaPushRangeUpdate || !slices.Equal(strs(a[semconv.TermaPushCommitsKey]), []string{c2}) ||
		a[semconv.TermaPushForcedKey] != false || a[semconv.TermaPushOldRevisionKey] != c1 || events[0].SessionID != "" ||
		len(strs(a[semconv.TermaPushSessionIDsKey])) != 0 || a[semconv.TermaPushStatusKey] != semconv.TermaPushStatusTrackingRefUpdated {
		t.Errorf("fast-forward: %+v", a)
	}

	p.git("commit", "-q", "--amend", "--allow-empty", "-m", "by hand, amended")
	c2b := p.sha("HEAD")
	events, _ = p.push(pushLine("refs/heads/feature", c2b, "refs/heads/feature", c2), "--force", "feature")
	a = events[0].Attrs
	if !slices.Equal(strs(a[semconv.TermaPushCommitsKey]), []string{c2b}) || a[semconv.TermaPushForcedKey] != true ||
		a[semconv.TermaPushStatusKey] != semconv.TermaPushStatusTrackingRefUpdated {
		t.Errorf("force-push: %+v", a)
	}

	events, _ = p.push(pushLine("HEAD", c2b, "refs/heads/review/x", zero), "HEAD:refs/heads/review/x")
	a = events[0].Attrs
	if a[semconv.TermaPushLocalRefKey] != "HEAD" || a[semconv.TermaPushRemoteRefKey] != "refs/heads/review/x" ||
		hookruntest.Num(a[semconv.TermaPushCommitCountKey]) != 0 || a[semconv.TermaPushStatusKey] != semconv.TermaPushStatusTrackingRefUpdated {
		t.Errorf("renamed push: %+v", a)
	}

	p.git("commit", "-q", "--allow-empty", "-m", "not pushed")
	c3 := p.sha("HEAD")
	events, _ = p.push(pushLine("refs/heads/feature", c3, "refs/heads/feature", c2b), "--dry-run", "feature")
	if a = events[0].Attrs; a[semconv.TermaPushStatusKey] != semconv.TermaPushStatusUnknown {
		t.Errorf("dry run: %+v", a)
	}
}

func TestARejectedPushIsUnknown(t *testing.T) {
	defer func(f func() int) { gitPushPID = f }(gitPushPID)
	p := newPushRepo(t)
	other := filepath.Join(t.TempDir(), "other")
	if _, err := gitx.Git(context.Background(), p.root, "clone", "-q", p.remote, other); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"-c", "user.email=o@example.com", "-c", "user.name=O", "commit", "-q", "--allow-empty", "-m", "theirs"},
		{"push", "-q", "origin", "main"},
	} {
		if _, err := gitx.Git(context.Background(), other, args...); err != nil {
			t.Fatal(err)
		}
	}
	theirs, _ := gitx.Git(context.Background(), other, "rev-parse", "HEAD")
	p.git("commit", "-q", "--allow-empty", "-m", "mine")
	mine := p.sha("HEAD")
	events, pushed := p.push(pushLine("refs/heads/main", mine, "refs/heads/main", theirs), "main")
	if pushed {
		t.Fatal("the non-fast-forward push was accepted")
	}
	a := events[0].Attrs
	if a[semconv.TermaPushStatusKey] != semconv.TermaPushStatusUnknown || a[semconv.TermaPushRangeKey] != semconv.TermaPushRangeFallback ||
		!slices.Equal(strs(a[semconv.TermaPushCommitsKey]), []string{mine}) || a[semconv.TermaPushForcedKey] != nil {
		t.Errorf("rejected: %+v", a)
	}
}

func TestAStaleTrackingBranchIsNoEvidence(t *testing.T) {
	defer func(f func() int) { gitPushPID = f }(gitPushPID)
	p := newPushRepo(t)
	main := p.sha("main")
	events, _ := p.push(pushLine("refs/heads/main", main, "refs/heads/main", zero), "main")
	if a := events[0].Attrs; a[semconv.TermaPushStatusKey] != semconv.TermaPushStatusUnknown {
		t.Errorf("stale: %+v", a)
	}
}

func TestAPushToAURLIsUnknown(t *testing.T) {
	defer func(f func() int) { gitPushPID = f }(gitPushPID)
	p := newPushRepo(t)
	p.git("commit", "-q", "--allow-empty", "-m", "more")
	head := p.sha("HEAD")
	gitPushPID = func() int { return 0 }
	var recorded string
	url := "https://user:token@example.com/acme/r.git"
	env := Env{StateDir: p.stateDir, Now: time.Now(), Cwd: p.root, Args: []string{url, url},
		Stdin: strings.NewReader(pushLine("refs/heads/main", head, "refs/heads/main", zero) + "\n"), Spool: p.sp,
		Project: p.project, Policy: hookruntest.Admitting(p.root), AwaitPush: func(path string) { recorded = path }}
	if err := PrePush(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	AwaitPush(context.Background(), env, recorded)
	events := hookruntest.Named(hookruntest.Spooled(t, p.sp), semconv.TermaPushEvent)
	a := events[0].Attrs
	if a[semconv.TermaPushStatusKey] != semconv.TermaPushStatusUnknown || a[semconv.TermaPushRemoteNameKey] != nil ||
		a[semconv.TermaPushRemoteURLKey] != "https://example.com/acme/r" || a[semconv.TermaPushRangeKey] != semconv.TermaPushRangeFallback ||
		!slices.Equal(strs(a[semconv.TermaPushCommitsKey]), []string{head}) {
		t.Errorf("by URL: %+v", a)
	}
}

func TestSweepReportsAnAbandonedPush(t *testing.T) {
	defer func(f func() int) { gitPushPID = f }(gitPushPID)
	p := newPushRepo(t)
	p.git("commit", "-q", "--allow-empty", "-m", "more")
	head := p.sha("HEAD")
	gitPushPID = func() int { return 0 }
	var recorded string
	env := Env{StateDir: p.stateDir, Now: time.Now(), Cwd: p.root, Args: []string{"backup", p.remote},
		Stdin: strings.NewReader(pushLine("refs/heads/main", head, "refs/heads/main", p.sha("backup/main")) + "\n"), Spool: p.sp,
		Project: p.project, Policy: hookruntest.Admitting(p.root), AwaitPush: func(path string) { recorded = path }}
	if err := PrePush(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	SweepPushes(context.Background(), env)
	if _, err := os.Stat(recorded); err != nil {
		t.Fatal("a fresh record was swept")
	}
	t.Setenv("GIT_DIR", filepath.Join(hookruntest.InitRepo(t), ".git"))
	old := time.Now().Add(-pushAbandoned - time.Minute)
	if err := os.Chtimes(recorded, old, old); err != nil {
		t.Fatal(err)
	}
	SweepPushes(context.Background(), env)
	SweepPushes(context.Background(), env)
	if events := hookruntest.Named(hookruntest.Spooled(t, p.sp), semconv.TermaPushEvent); len(events) != 1 {
		t.Fatalf("swept events: %+v", events)
	}
	if _, err := os.Stat(recorded); err == nil {
		t.Error("the swept record was left behind")
	}
}

func TestASweptPushKeepsTheAccountItWasRecordedUnder(t *testing.T) {
	for _, recordedAs := range []string{"account-a", ""} {
		t.Run("recorded as "+cmp.Or(recordedAs, "no person"), func(t *testing.T) {
			defer func(f func() int) { gitPushPID = f }(gitPushPID)
			p := newPushRepo(t)
			p.git("commit", "-q", "--allow-empty", "-m", "more")
			head := p.sha("HEAD")
			gitPushPID = func() int { return 0 }
			var recorded string
			env := Env{StateDir: p.stateDir, Now: time.Now(), Cwd: p.root, Args: []string{"backup", p.remote},
				Stdin: strings.NewReader(pushLine("refs/heads/main", head, "refs/heads/main", p.sha("backup/main")) + "\n"), Spool: p.sp,
				Project: p.project, Policy: hookruntest.Admitting(p.root), AwaitPush: func(path string) { recorded = path }, Account: recordedAs, ServerKey: recordedAs == ""}
			if recordedAs == "" {
				p.sp.BindNoPerson()
			} else {
				p.sp.Bind(recordedAs)
			}
			if err := PrePush(context.Background(), env); err != nil {
				t.Fatal(err)
			}
			old := time.Now().Add(-pushAbandoned - time.Minute)
			if err := os.Chtimes(recorded, old, old); err != nil {
				t.Fatal(err)
			}
			env.Account, env.ServerKey = "account-b", false
			p.sp.Bind("account-b")
			SweepPushes(context.Background(), env)
			events := hookruntest.Named(hookruntest.Spooled(t, p.sp), semconv.TermaPushEvent)
			if len(events) != 1 || events[0].Account != recordedAs || events[0].NoPerson != (recordedAs == "") {
				t.Fatalf("pushes %+v; want one under %q", events, recordedAs)
			}
		})
	}
}

func TestPrePushWithNothingToReport(t *testing.T) {
	p := newPushRepo(t)
	called := false
	env := Env{StateDir: p.stateDir, Now: time.Now(), Cwd: p.root, Args: []string{"backup", p.remote}, Stdin: strings.NewReader(""),
		Spool: p.sp, Project: p.project, Policy: hookruntest.Admitting(p.root), AwaitPush: func(string) { called = true }}
	if err := PrePush(context.Background(), env); err != nil || called {
		t.Fatalf("err %v, awaited %v", err, called)
	}
	if entries, _ := os.ReadDir(filepath.Join(p.stateDir, PushesDir)); len(entries) > 0 {
		t.Errorf("recorded %v", entries)
	}
}

func TestSweepReportsATakenPushItsReporterLeft(t *testing.T) {
	defer func(f func() int) { gitPushPID = f }(gitPushPID)
	p := newPushRepo(t)
	p.git("commit", "-q", "--allow-empty", "-m", "more")
	head := p.sha("HEAD")
	gitPushPID = func() int { return 0 }
	var recorded string
	env := Env{StateDir: p.stateDir, Now: time.Now(), Cwd: p.root, Args: []string{"backup", p.remote},
		Stdin: strings.NewReader(pushLine("refs/heads/main", head, "refs/heads/main", p.sha("backup/main")) + "\n"), Spool: p.sp,
		Project: p.project, Policy: hookruntest.Admitting(p.root), AwaitPush: func(path string) { recorded = path }}
	if err := PrePush(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	taken := recorded + takenSuffix
	if err := os.Rename(recorded, taken); err != nil {
		t.Fatal(err)
	}
	SweepPushes(context.Background(), env)
	if _, err := os.Stat(taken); err != nil {
		t.Fatal("a record still being reported was swept")
	}
	old := time.Now().Add(-pushAbandoned - time.Minute)
	if err := os.Chtimes(taken, old, old); err != nil {
		t.Fatal(err)
	}
	SweepPushes(context.Background(), env)
	events := hookruntest.Named(hookruntest.Spooled(t, p.sp), semconv.TermaPushEvent)
	if len(events) != 1 || !slices.Equal(strs(events[0].Attrs[semconv.TermaPushCommitsKey]), []string{head}) {
		t.Fatalf("swept events: %+v", events)
	}
	if left, _ := os.ReadDir(filepath.Join(p.stateDir, PushesDir)); len(left) > 0 {
		t.Errorf("left %v", left)
	}
}

func TestPushedListsNameOnlyTheListedCommitsSessions(t *testing.T) {
	commits := make([]gitx.PushedCommit, MaxPushCommits+1)
	for i := range commits {
		commits[i].SHA = strings.Repeat("a", 40)
	}
	commits[0].Trailers = "Agent-Session-Id: sess-listed\nAgent-Tool: codex/1\nAgent-Session-Id: ../bad\n"
	commits[1].Trailers = "Agent-Session-Id: sess-listed\nAgent-Tool: codex/2\nAgent-Session-Id: sess-listed\nAgent-Tool: claude-code\n"
	commits[MaxPushCommits].Trailers = "Agent-Session-Id: sess-beyond\nAgent-Tool: codex\n"
	shas, sessions, all := pushedLists(commits)
	want := []trailer.Trailer{{SessionID: "sess-listed", Tool: "codex/1"}, {SessionID: "sess-listed", Tool: "claude-code"}}
	if len(shas) != MaxPushCommits || !slices.Equal(sessions, want) {
		t.Errorf("%d shas, sessions %+v", len(shas), sessions)
	}
	if want := append(want, trailer.Trailer{SessionID: "sess-beyond", Tool: "codex"}); !slices.Equal(all, want) {
		t.Errorf("all sessions %+v; want %+v", all, want)
	}
	if shas, sessions, _ := pushedLists(nil); shas == nil || sessionIDs(sessions) == nil || sessionsAttr(sessions) == nil {
		t.Errorf("nil lists: %#v %#v", shas, sessions)
	}
}

func TestARemoteNamedForItsLocationIsARemote(t *testing.T) {
	defer func(f func() int) { gitPushPID = f }(gitPushPID)
	p := newPushRepo(t)
	p.git("init", "-q", "--bare", "-b", "main", filepath.Join(p.root, "same.git"))
	p.git("remote", "add", "same.git", "same.git")
	p.git("commit", "-q", "--allow-empty", "-m", "more")
	head := p.sha("HEAD")
	gitPushPID = func() int { return 0 }
	var recorded string
	env := Env{StateDir: p.stateDir, Now: time.Now(), Cwd: p.root, Args: []string{"same.git", "same.git"},
		Stdin: strings.NewReader(pushLine("refs/heads/main", head, "refs/heads/main", zero) + "\n"), Spool: p.sp,
		Project: p.project, Policy: hookruntest.Admitting(p.root), AwaitPush: func(path string) { recorded = path }}
	if err := PrePush(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	rec, err := readPush(recorded)
	if err != nil || rec.Remote != "same.git" || rec.Refs[0].Tracking != "refs/remotes/same.git/main" {
		t.Fatalf("record: %+v, %v", rec, err)
	}
}

func TestAPushRecordIsKeptForTheRefsNotReported(t *testing.T) {
	defer func(f func() int) { gitPushPID = f }(gitPushPID)
	p := newPushRepo(t)
	p.git("commit", "-q", "--allow-empty", "-m", "more")
	head, missing := p.sha("HEAD"), strings.Repeat("f", 40)
	gitPushPID = func() int { return 0 }
	var recorded string
	input := pushLine("refs/heads/main", head, "refs/heads/main", p.sha("backup/main")) + "\n" +
		pushLine("refs/heads/gone", missing, "refs/heads/gone", zero) + "\n"
	env := Env{StateDir: p.stateDir, Now: time.Now(), Cwd: p.root, Args: []string{"backup", p.remote},
		Stdin: strings.NewReader(input), Spool: p.sp, Project: p.project, Policy: hookruntest.Admitting(p.root),
		AwaitPush: func(path string) { recorded = path }}
	if err := PrePush(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	AwaitPush(context.Background(), env, recorded)
	if events := hookruntest.Named(hookruntest.Spooled(t, p.sp), semconv.TermaPushEvent); len(events) != 1 {
		t.Fatalf("events: %+v", events)
	}
	rec, err := readPush(recorded)
	if err != nil || !rec.Refs[0].Reported || rec.Refs[1].Reported {
		t.Fatalf("kept record: %+v, %v", rec, err)
	}
	rec.Time = time.Now().Add(-pushRetention - time.Minute)
	if err := config.WriteJSON(recorded, rec, 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-pushAbandoned - time.Minute)
	if err := os.Chtimes(recorded, old, old); err != nil {
		t.Fatal(err)
	}
	SweepPushes(context.Background(), env)
	if events := hookruntest.Named(hookruntest.Spooled(t, p.sp), semconv.TermaPushEvent); len(events) != 0 {
		t.Fatalf("reported again: %+v", events)
	}
	if left, _ := os.ReadDir(filepath.Join(p.stateDir, PushesDir)); len(left) > 0 {
		t.Errorf("left %v", left)
	}
}
