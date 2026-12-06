package hookrun

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const testAccountA = "1111111111111111"
const testAccountB = "2222222222222222"

func routedState(t *testing.T, stateDir, account string, projects []routing.Project) *Routing {
	t.Helper()
	st, err := routing.Create(stateDir, "default", account, func(s *routing.State) error {
		for _, tm := range projects {
			if _, err := s.Select(tm); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("routing.Create: %v", err)
	}
	return NewRouting("default", &st)
}

func makeProject(org, projectID string, repos []string, gitHooks bool) routing.Project {
	return routing.Project{
		OrganizationID: org, AuthURL: "https://api.example.com", ProjectID: projectID,
		Policy: config.Policy{
			Mode: config.ModeRepo, Repositories: repos, GitHooks: gitHooks,
			IncludePrompts: true, IncludeToolContent: true, Revision: 1,
			FetchedAt: time.Now().UTC(), ProjectID: projectID, OrganizationID: org, AuthURL: "https://api.example.com",
		},
	}
}

func routedEnv(t *testing.T, stateDir, cwd, account string, rt *Routing) (Env, *spool.Spool, string) {
	t.Helper()
	spoolDir := filepath.Join(stateDir, spool.Dir)
	sp, err := spool.Open(spoolDir)
	if err != nil {
		t.Fatalf("spool.Open: %v", err)
	}
	sp.Bind(account)
	return Env{
		StateDir: stateDir, Cwd: cwd, Spool: sp, Account: account, Routing: rt, Now: time.Now().UTC(),
	}, sp, spoolDir
}

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	if _, err := gitx.Git(context.Background(), dir, args...); err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
}

func TestRoutedWithholdPlacements(t *testing.T) {
	stateDir := t.TempDir()
	repoA := namedRepo(t, "alpha", "git@github.com:orgA/alpha.git")
	rt := routedState(t, stateDir, testAccountA, []routing.Project{
		makeProject("orgA", "project-a", []string{"github.com/orgA/alpha"}, true),
	})
	rt.WithholdPlacements = true
	env, _, _ := routedEnv(t, stateDir, repoA, testAccountA, rt)
	ctx := context.Background()

	sid := "018f3a2c-0002-7000-8000-000000000001"
	r, err := env.Repo(ctx)
	if err != nil {
		t.Fatalf("Repo: %v", err)
	}
	env.Touch(r, session.Session{ID: sid, Tool: "claude_code"}, "Edit", []string{filepath.Join(repoA, "x.go")}, nil)
	if _, ok := claim.Read(stateDir, sid, env.Time()); ok {
		t.Fatal("WithholdPlacements still wrote a claim file")
	}
	rt.WithholdPlacements = false
	env.Touch(r, session.Session{ID: sid, Tool: "claude_code"}, "Edit", []string{filepath.Join(repoA, "x.go")}, nil)
	if c, ok := claim.Read(stateDir, sid, env.Time()); !ok || c.Repository.Origin != "github.com/orgA/alpha" {
		t.Fatalf("claim after WithholdPlacements cleared = %+v (ok=%v); want repoA", c, ok)
	}
}

func TestRoutedOwnerAccountConflictPreserved(t *testing.T) {
	stateDir := t.TempDir()
	repoA := namedRepo(t, "alpha", "git@github.com:orgA/alpha.git")
	fileA := filepath.Join(repoA, "a.go")
	if err := os.WriteFile(fileA, []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rtA := routedState(t, stateDir, testAccountA, []routing.Project{
		makeProject("orgA", "project-a", []string{"github.com/orgA/alpha"}, true),
	})
	envA, _, spoolDir := routedEnv(t, stateDir, repoA, testAccountA, rtA)
	ctx := context.Background()
	sid := "018f3a2c-0003-7000-8000-000000000001"
	rA, err := envA.Repo(ctx)
	if err != nil {
		t.Fatalf("Repo A: %v", err)
	}
	envA.Touch(rA, session.Session{ID: sid, Tool: "claude_code"}, "Edit", []string{fileA}, nil)

	stB := routing.State{Profile: "default", Account: testAccountB, Projects: []routing.Project{
		func() routing.Project {
			tm := makeProject("orgA", "project-a", []string{"github.com/orgA/alpha"}, true)
			tm.EnrollmentID = "enr_b"
			return tm
		}(),
	}}
	envB, _, _ := routedEnv(t, stateDir, repoA, testAccountB, NewRouting("default", &stB))
	rB, err := envB.Repo(ctx)
	if err != nil {
		t.Fatalf("Repo B: %v", err)
	}
	envB.Touch(rB, session.Session{ID: sid, Tool: "claude_code"}, "Edit", []string{fileA}, nil)

	l := lossesIn(t, spoolDir)
	if l[sendas.LostAccountConflict] != 1 {
		t.Fatalf("losses = %v; want account_conflict=1", l)
	}
}

func TestRoutedSandboxedGitHooksAndNoDestinationLosses(t *testing.T) {
	stateDir := t.TempDir()
	repoOn := namedRepo(t, "on", "git@github.com:orgA/on.git")
	repoOff := namedRepo(t, "off", "git@github.com:orgB/off.git")
	rt := routedState(t, stateDir, testAccountA, []routing.Project{
		makeProject("orgA", "project-a", []string{"github.com/orgA/on"}, true),
		makeProject("orgB", "project-b", []string{"github.com/orgB/off"}, false),
	})

	if !rt.GitHooks(filepath.Join(repoOn, ".git"), time.Now()) {
		t.Fatal("GitHooks(repoOn) = false; want true")
	}
	if rt.GitHooks(filepath.Join(repoOff, ".git"), time.Now()) {
		t.Fatal("GitHooks(repoOff) = true; want false")
	}

	envOn, _, spoolDir := routedEnv(t, stateDir, repoOn, testAccountA, rt)
	ctx := context.Background()
	fOn := filepath.Join(repoOn, "work.txt")
	if err := os.WriteFile(fOn, []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rOn, err := envOn.Repo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sid := "018f3a2c-0004-7000-8000-000000000001"
	envOn.Touch(rOn, session.Session{ID: sid, Tool: "claude_code"}, "Edit", []string{fOn}, nil)
	gitRun(t, repoOn, "add", "work.txt")
	msgOn := filepath.Join(t.TempDir(), "COMMIT_EDITMSG")
	if err := os.WriteFile(msgOn, []byte("feat: work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	envPrep := envOn
	envPrep.Args = []string{msgOn, "message"}
	if err := PrepareCommitMsg(ctx, envPrep); err != nil {
		t.Fatal(err)
	}
	gotMsg, _ := os.ReadFile(msgOn)
	if !strings.Contains(string(gotMsg), "Agent-Session-Id: "+sid) {
		t.Fatalf("PrepareCommitMsg did not stamp repoOn:\n%s", gotMsg)
	}

	gitRun(t, repoOn, "commit", "-F", msgOn)
	sandboxEnv := Env{
		StateDir: filepath.Join(t.TempDir(), "blocked"),
		Cwd:      repoOn,
		Account:  sendas.AccountUnreadable,
		Routing:  NewRouting("default", nil),
		Now:      time.Now().UTC(),
	}
	if err := PostCommit(ctx, sandboxEnv); err != nil {
		t.Fatalf("sandboxed PostCommit: %v", err)
	}

	if _, err := envOn.Repo(ctx); err != nil {
		t.Fatalf("unsandboxed Repo: %v", err)
	}
	l := lossesIn(t, spoolDir)
	if l[LostNoDestination] != 1 {
		t.Fatalf("losses = %v; want %s=1", l, LostNoDestination)
	}
	if len(hookruntest.Named(hookruntest.Spooled(t, envOn.Spool), semconv.TermaCommitEvent)) != 0 {
		t.Fatal("unpark spooled destination-less sandboxed commit instead of dropping it")
	}
}

func TestRoutedTurns(t *testing.T) {
	stateDir := t.TempDir()
	repoA := namedRepo(t, "alpha", "git@github.com:orgA/alpha.git")
	repoB := namedRepo(t, "beta", "git@github.com:orgB/beta.git")
	repoUn := namedRepo(t, "uncollected", "git@github.com:other/uncollected.git")
	rt := routedState(t, stateDir, testAccountA, []routing.Project{
		makeProject("orgA", "project-a", []string{"github.com/orgA/alpha"}, true),
		makeProject("orgB", "project-b", []string{"github.com/orgB/beta"}, true),
	})
	env, _, _ := routedEnv(t, stateDir, repoA, testAccountA, rt)
	ctx := context.Background()

	turns := env.Turns(ctx)
	if !turns.Admits(repoA) || !turns.Admits(repoB) || turns.Admits(repoUn) {
		t.Fatalf("Turns.Admits = (%v, %v, %v); want (true, true, false)", turns.Admits(repoA), turns.Admits(repoB), turns.Admits(repoUn))
	}
	rA, _ := env.Repo(ctx)
	enrA, enrB := turns.RouteKey(repoA), turns.RouteKey(repoB)
	if enrA == "" || enrB == "" || enrA == enrB {
		t.Fatalf("per-turn route keys = (%q, %q); want distinct non-empty enrollments", enrA, enrB)
	}

	if err := env.AppendFor(rA, spool.Event{Name: semconv.TermaSessionQuotaEvent, SessionID: "sess-env", Attrs: map[string]any{AttrProjectID: "old"}}); err != nil {
		t.Fatalf("env.AppendFor: %v", err)
	}
	if err := turns.AppendFor(rA, repoB, spool.Event{Name: semconv.TermaSessionQuotaEvent, SessionID: "sess-turn", Attrs: map[string]any{AttrProjectID: "old"}}); err != nil {
		t.Fatalf("turns.AppendFor(repoB): %v", err)
	}
	if err := turns.AppendFor(rA, repoUn, spool.Event{Name: semconv.TermaSessionQuotaEvent, SessionID: "sess-drop"}); err != nil {
		t.Fatalf("turns.AppendFor(uncollected): %v", err)
	}
	if err := turns.AppendFor(rA, "", spool.Event{Name: semconv.TermaSessionQuotaEvent, SessionID: "sess-empty"}); err != nil {
		t.Fatalf("turns.AppendFor(empty cwd): %v", err)
	}
	got := hookruntest.Named(hookruntest.Spooled(t, env.Spool), semconv.TermaSessionQuotaEvent)
	if len(got) != 2 {
		t.Fatalf("spooled quota events = %d, want 2 (uncollected and empty-cwd turns must fail closed): %+v", len(got), got)
	}
	if got[0].Enrollment != enrA || got[1].Enrollment != enrB {
		t.Fatalf("AppendFor enrollments = (%q, %q), want (%q, %q)", got[0].Enrollment, got[1].Enrollment, enrA, enrB)
	}
	if _, hasProj := got[0].Attrs[AttrProjectID]; hasProj {
		t.Fatalf("env.AppendFor retained %s", AttrProjectID)
	}
	if _, hasProj := got[1].Attrs[AttrProjectID]; hasProj {
		t.Fatalf("turns.AppendFor retained %s", AttrProjectID)
	}
}

func TestRoutedHookLatencyBudget(t *testing.T) {
	stateDir := t.TempDir()
	repoA := namedRepo(t, "alpha", "git@github.com:orgA/alpha.git")
	fileA := filepath.Join(repoA, "a.go")
	if err := os.WriteFile(fileA, []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rt := routedState(t, stateDir, testAccountA, []routing.Project{
		makeProject("orgA", "project-a", []string{"github.com/orgA/alpha"}, true),
	})
	env, _, _ := routedEnv(t, stateDir, repoA, testAccountA, rt)
	ctx := context.Background()
	sid := "018f3a2c-0005-7000-8000-000000000001"
	r, err := env.Repo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sess := session.Session{ID: sid, Tool: "claude_code"}
	env.Touch(r, sess, "Edit", []string{fileA}, nil)
	gitRun(t, repoA, "add", "a.go")

	const budget = 50 * time.Millisecond
	measure := func(name string, fn func()) {
		t.Helper()
		fn()
		durs := make([]time.Duration, 7)
		for i := range durs {
			start := time.Now()
			fn()
			durs[i] = time.Since(start)
		}
		slices.Sort(durs)
		if med := durs[len(durs)/2]; med > budget {
			t.Errorf("%s median latency = %v; exceeds %v budget (samples=%v)", name, med, budget, durs)
		}
	}

	measure("Edit Touch", func() {
		env.Touch(r, sess, "Edit", []string{fileA}, nil)
	})
	msgPath := filepath.Join(t.TempDir(), "COMMIT_EDITMSG")
	measure("PrepareCommitMsg", func() {
		if err := os.WriteFile(msgPath, []byte("feat: perf\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		e := env
		e.Args = []string{msgPath, "message"}
		if err := PrepareCommitMsg(ctx, e); err != nil {
			t.Fatal(err)
		}
	})
}

func TestRoutedGitCommitKeepsTheActiveClaimInAnotherOrg(t *testing.T) {
	stateDir := t.TempDir()
	repoA := namedRepo(t, "alpha", "git@github.com:orgA/alpha.git")
	repoB := namedRepo(t, "beta", "git@github.com:orgB/beta.git")
	fA := filepath.Join(repoA, "a.txt")
	if err := os.WriteFile(fA, []byte("from A\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rt := routedState(t, stateDir, testAccountA, []routing.Project{
		makeProject("orgA", "project-a", []string{"github.com/orgA/alpha"}, true),
		makeProject("orgB", "project-b", []string{"github.com/orgB/beta"}, true),
	})
	ctx := context.Background()
	sid := "018f3a2c-0007-7000-8000-000000000001"

	envA, _, _ := routedEnv(t, stateDir, repoA, testAccountA, rt)
	rA, err := envA.Repo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	envA.Touch(rA, session.Session{ID: sid, Tool: "claude_code"}, "Edit", []string{fA}, nil)
	gitRun(t, repoA, "add", "a.txt")

	envB, _, _ := routedEnv(t, stateDir, repoB, testAccountA, LoadRouting(stateDir, "default"))
	rB, err := envB.Repo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	envB.EmitStart(rB, session.Session{ID: sid, Tool: "claude_code"}, nil)
	before, ok := claim.Read(stateDir, sid, envB.Time())
	if !ok || before.Kind != claim.KindRepository || before.Repository.Origin != "github.com/orgB/beta" {
		t.Fatalf("claim before commit in A = %+v (ok=%v); want repoB", before, ok)
	}

	msgPath := filepath.Join(t.TempDir(), "COMMIT_EDITMSG")
	if err := os.WriteFile(msgPath, []byte("feat: commit A\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	prepEnv, _, _ := routedEnv(t, stateDir, repoA, testAccountA, LoadRouting(stateDir, "default"))
	prepEnv.Args = []string{msgPath, "message"}
	if err := PrepareCommitMsg(ctx, prepEnv); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repoA, "commit", "-F", msgPath)
	postEnv, _, _ := routedEnv(t, stateDir, repoA, testAccountA, LoadRouting(stateDir, "default"))
	if err := PostCommit(ctx, postEnv); err != nil {
		t.Fatal(err)
	}
	after, ok := claim.Read(stateDir, sid, postEnv.Time())
	if !ok || after.Kind != claim.KindRepository || after.Repository.Origin != "github.com/orgB/beta" || len(after.Placements) != len(before.Placements) {
		t.Fatalf("git hooks in repoA moved repoB's claim: after=%+v (ok=%v), before=%+v", after, ok, before)
	}
}

func TestSpoolTitleWithholdsAfterRouteChange(t *testing.T) {
	stateDir := t.TempDir()
	repoA := namedRepo(t, "alpha", "git@github.com:orgA/alpha.git")
	repoB := namedRepo(t, "beta", "git@github.com:orgB/beta.git")
	projectA := makeProject("orgA", "project-a", []string{"github.com/orgA/alpha"}, true)
	projectB := makeProject("orgB", "project-b", []string{"github.com/orgB/beta"}, true)
	rt := routedState(t, stateDir, testAccountA, []routing.Project{projectA, projectB})
	ctx := context.Background()
	sid := "018f3a2c-0009-7000-8000-000000000001"
	envA, _, _ := routedEnv(t, stateDir, repoA, testAccountA, rt)
	rA, err := envA.Repo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	SpoolTitle(envA, rA, "titles", sid, map[string]any{}, func() (string, bool, error) { return "Title A", true, nil })
	envB, _, _ := routedEnv(t, stateDir, repoB, testAccountA, LoadRouting(stateDir, "default"))
	rB, err := envB.Repo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	SpoolTitle(envB, rB, "titles", sid, map[string]any{}, func() (string, bool, error) { return "Title B", true, nil })
	SpoolTitle(envA, rA, "titles", sid, map[string]any{}, func() (string, bool, error) { return "Title A2", true, nil })
	got := hookruntest.Named(hookruntest.Spooled(t, envA.Spool), semconv.TermaSessionTitleEvent)
	if len(got) != 1 || got[0].Attrs[semconv.TermaSessionTitleKey] != "Title A" || got[0].Enrollment != rA.dest.d.EnrollmentID {
		t.Fatalf("titles = %+v; want only initial Title A for orgA", got)
	}
}

func TestUnparkEventsAndPushesPreserveIdempotency(t *testing.T) {
	stateDir := t.TempDir()
	repoA := namedRepo(t, "alpha", "git@github.com:orgA/alpha.git")
	projectA := makeProject("orgA", "project-a", []string{"github.com/orgA/alpha"}, true)
	rt := routedState(t, stateDir, testAccountA, []routing.Project{projectA})
	env, _, _ := routedEnv(t, stateDir, repoA, testAccountA, rt)
	r, err := env.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	lossesDir := filepath.Join(stateDir, spool.Dir, "losses")
	if err := os.WriteFile(lossesDir, []byte("block"), 0o600); err != nil {
		t.Fatal(err)
	}
	env.park(r, parkedEvents, spool.Event{Time: env.Time(), Name: "terma.git.commit", Enrollment: r.dest.d.EnrollmentID, Account: testAccountA})
	env.park(r, parkedEvents, spool.Event{Time: env.Time(), Name: "terma.git.commit", Account: testAccountA})
	env.unpark(r)
	if err := os.Remove(lossesDir); err != nil {
		t.Fatal(err)
	}
	env.unpark(r)
	if got := hookruntest.Named(hookruntest.Spooled(t, env.Spool), "terma.git.commit"); len(got) != 1 {
		t.Fatalf("spooled commits after unpark retry = %d, want 1 (no duplicate replay)", len(got))
	}
	readNoDest := func() int {
		l, err := spool.ReadLosses(filepath.Join(stateDir, spool.Dir), env.Time())
		if err != nil {
			t.Fatal(err)
		}
		return l.Counts[LostNoDestination]
	}
	if lost := readNoDest(); lost != 1 {
		t.Fatalf("no_destination lost after parked-loss import = %d, want 1", lost)
	}

	pushesPath := filepath.Join(stateDir, PushesDir)
	if err := os.WriteFile(pushesPath, []byte("block"), 0o600); err != nil {
		t.Fatal(err)
	}
	var awaited []string
	env.AwaitPush = func(p string) { awaited = append(awaited, p) }
	env.park(r, parkedPushes, pushRecord{ID: "p-valid", Root: r.Root, GitDir: r.GitDir, Event: spool.Event{Enrollment: r.dest.d.EnrollmentID}, Refs: []PushRef{{LocalRef: "refs/heads/main"}}})
	env.park(r, parkedPushes, pushRecord{ID: "p-nodest", Root: r.Root, GitDir: r.GitDir, Refs: []PushRef{{LocalRef: "refs/heads/main"}}})
	env.unparkPushes(r)
	if lost := readNoDest(); lost != 1 {
		t.Fatalf("no_destination inflated while push WriteJSON failed: got %d, want 1", lost)
	}
	if err := os.Remove(pushesPath); err != nil {
		t.Fatal(err)
	}
	env.unparkPushes(r)
	if len(awaited) != 1 {
		t.Fatalf("awaited pushes = %v, want 1", awaited)
	}
	if lost := readNoDest(); lost != 2 {
		t.Fatalf("no_destination after push retry = %d, want 2", lost)
	}
}
