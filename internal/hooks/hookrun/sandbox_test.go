package hookrun

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/project"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const personA, personB = "aaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbb"

func gitStore(p *pushRepo, account string) *session.Store {
	s := session.Open(filepath.Join(p.root, ".git", project.GitStoreDir))
	s.Bind(account)
	return s
}

func sandboxedHook(t *testing.T, p *pushRepo) Env {
	t.Helper()
	dir, state := t.TempDir(), t.TempDir()
	sp, err := spool.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	sp.Bind(sendas.AccountUnreadable)
	readOnly(t, dir, state)
	return Env{StateDir: state, Now: time.Now(), Cwd: p.root, Spool: sp, Project: p.project, Policy: hookruntest.Admitting(p.root),
		Account: sendas.AccountUnreadable, AwaitPush: func(string) {}}
}

func readOnly(t *testing.T, dirs ...string) {
	t.Helper()
	if why := modeIgnored(); why != "" {
		t.Skip(why)
	}
	chmodReadOnly(t, dirs...)
}

func chmodReadOnly(t *testing.T, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if err := os.Chmod(d, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(d, 0o700) })
	}
}

func modeIgnored() string {
	switch {
	case runtime.GOOS == "windows":
		return "Windows writes a directory whose mode forbids it"
	case os.Geteuid() == 0:
		return "root writes a directory its mode forbids"
	}
	return ""
}

func signedIn(t *testing.T, p *pushRepo, account string) (Env, string) {
	t.Helper()
	dir := t.TempDir()
	sp, err := spool.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	sp.Bind(account)
	env := Env{StateDir: p.stateDir, Now: time.Now(), Cwd: p.root, Spool: sp, Project: p.project, Policy: hookruntest.Admitting(p.root), Account: account}
	env.AwaitPush = func(path string) { AwaitPush(context.Background(), env, path) }
	return env, dir
}

func commit(t *testing.T, p *pushRepo, env Env, files []string, sessions ...string) string {
	t.Helper()
	msg := "work\n\n"
	for _, s := range sessions {
		msg += "Agent-Session-Id: " + s + "\n"
	}
	msg += "Agent-Tool: claude-code\n"
	for _, f := range files {
		hookruntest.WriteFile(t, p.root, f, f+time.Now().String())
		p.git("add", f)
	}
	p.git("commit", "-q", "-m", msg)
	if err := PostCommit(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	return p.sha("HEAD")
}

func prePush(t *testing.T, p *pushRepo, env Env, sha string) {
	t.Helper()
	env.Args = []string{"backup", p.remote}
	env.Stdin = strings.NewReader(pushLine("refs/heads/main", sha, "refs/heads/main", p.sha("backup/main")) + "\n")
	if err := PrePush(context.Background(), env); err != nil {
		t.Fatal(err)
	}
}

func lanes(t *testing.T, sp *spool.Spool) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, ev := range hookruntest.Spooled(t, sp) {
		what, _ := ev.Attrs[semconv.VCSRefHeadRevisionKey].(string)
		if ev.Name == semconv.TermaPushEvent {
			what = strings.Join(strs(ev.Attrs[semconv.TermaPushCommitsKey]), ",")
		}
		lane := ev.Account
		if ev.NoPerson {
			lane = sendas.NoPersonLane
		}
		out[ev.Name+" "+what] = lane
	}
	return out
}

func lossesIn(t *testing.T, dir string) map[string]int {
	t.Helper()
	l, err := spool.ReadLosses(dir, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return l.Counts
}

func TestASandboxedRecordIsInItsSessionsLane(t *testing.T) {
	defer func(f func() int) { gitPushPID = f }(gitPushPID)
	gitPushPID = func() int { return 0 }
	p := newPushRepo(t)
	if err := gitStore(p, personA).Touch(session.Session{ID: "sess-a", Tool: "claude-code"}, []string{"a.go", "both-a.go"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := gitStore(p, personB).Touch(session.Session{ID: "sess-b", Tool: "claude-code"}, []string{"b.go", "both-b.go"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	sandboxed := sandboxedHook(t, p)
	onlyA := commit(t, p, sandboxed, []string{"a.go"}, "sess-a")
	prePush(t, p, sandboxed, onlyA)
	onlyB := commit(t, p, sandboxed, []string{"b.go"}, "sess-b")
	both := commit(t, p, sandboxed, []string{"both-a.go", "both-b.go"}, "sess-a", "sess-b")
	prePush(t, p, sandboxed, both)

	outside, dir := signedIn(t, p, "cccccccccccccccc")
	if _, err := outside.Repo(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := lanes(t, outside.Spool)
	want := map[string]string{
		semconv.TermaCommitEvent + " " + onlyA: personA,
		semconv.TermaCommitEvent + " " + onlyB: personB,
		semconv.TermaPushEvent + " " + onlyA:   personA,
	}
	if len(got) != len(want) {
		t.Errorf("queued %v; want %v", got, want)
	}
	for k, lane := range want {
		if got[k] != lane {
			t.Errorf("%s in %q; want %q", k, got[k], lane)
		}
	}
	if l := lossesIn(t, dir); l[sendas.LostAmbiguousPush] != 2 || len(l) != 1 {
		t.Errorf("losses = %v; want the commit and the push of both counted ambiguous_push", l)
	}
}

func TestARecordIsItsHooksOnlyWhereItsSessionsAgree(t *testing.T) {
	p := newPushRepo(t)
	if err := gitStore(p, personA).Touch(session.Session{ID: "sess-a", Tool: "claude-code"}, []string{"a.go", "both-a.go"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := gitStore(p, personB).Touch(session.Session{ID: "sess-b", Tool: "claude-code"}, []string{"b.go", "both-b.go"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := gitStore(p, "").Touch(session.Session{ID: "sess-old", Tool: "claude-code"}, []string{"old.go"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	asA, dir := signedIn(t, p, personA)
	onlyA := commit(t, p, asA, []string{"a.go"}, "sess-a")
	commit(t, p, asA, []string{"b.go"}, "sess-b")
	commit(t, p, asA, []string{"both-a.go", "both-b.go"}, "sess-a", "sess-b")
	old := commit(t, p, asA, []string{"old.go"}, "sess-old")
	got := lanes(t, asA.Spool)
	if len(got) != 2 || got[semconv.TermaCommitEvent+" "+onlyA] != personA || got[semconv.TermaCommitEvent+" "+old] != personA {
		t.Errorf("queued %v; want only the commits of A's session, and of no one's, under A", got)
	}
	if l := lossesIn(t, dir); l[sendas.LostAmbiguousPush] != 2 || len(l) != 1 {
		t.Errorf("losses = %v; want B's commit and both's counted ambiguous_push", l)
	}
}

func TestAManifestWithNoAccountGivesNoLane(t *testing.T) {
	p := newPushRepo(t)
	sess := session.Session{ID: "sess-old", Tool: "claude-code"}
	if err := gitStore(p, "").Touch(sess, []string{"old.go"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := gitStore(p, personA).Touch(sess, []string{"new.go"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	commit(t, p, sandboxedHook(t, p), []string{"old.go", "new.go"}, "sess-old")
	asA, dir := signedIn(t, p, personA)
	if _, err := asA.Repo(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := lanes(t, asA.Spool); len(got) != 0 {
		t.Errorf("queued %v; want the commit of a session that names no one lost", got)
	}
	if l := lossesIn(t, dir); l[sendas.LostAmbiguousPush] != 1 || len(l) != 1 {
		t.Errorf("losses = %v; want it counted ambiguous_push", l)
	}
	ms, err := gitStore(p, "").Manifests()
	if err != nil || len(ms) != 1 || ms[0].Account != "" {
		t.Errorf("manifests %+v, %v; want the session still no one's", ms, err)
	}
}

func TestASignInSwitchNeverRetagsASession(t *testing.T) {
	p := newPushRepo(t)
	sess := session.Session{ID: "sess-a", Tool: "claude-code"}
	asA, _ := signedIn(t, p, personA)
	r, err := asA.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	asA.Touch(r, sess, "Edit", []string{"a.go"}, nil)
	asB, dir := signedIn(t, p, personB)
	r, err = asB.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	asB.Touch(r, sess, "Edit", []string{"b.go"}, nil)
	if evs := hookruntest.Spooled(t, asB.Spool); len(evs) != 0 {
		t.Errorf("B spooled %s of A's session", hookruntest.Names(evs))
	}
	if l := lossesIn(t, dir); l[sendas.LostAccountConflict] != 1 || len(l) != 1 {
		t.Errorf("losses = %v; want B's touch counted account_conflict", l)
	}
	ms, err := r.Store.Manifests()
	if err != nil || len(ms) != 1 || ms[0].Account != personA || len(ms[0].Files) != 1 {
		t.Fatalf("manifests %+v, %v; want A's session, with A's file alone", ms, err)
	}
}

func TestAnUntaggedParkedEventIsDropped(t *testing.T) {
	p := newPushRepo(t)
	parking := session.Open(filepath.Join(p.root, ".git", project.GitStoreDir))
	untagged := []byte(`{"name":"untagged","time":"2026-11-20T00:00:00Z"}` + "\n")
	tagged := []byte(`{"name":"tagged","time":"2026-11-20T00:00:00Z","account":"` + personA + `","attrs":{"terma.project.id":"t"}}` + "\n")
	if err := parking.Park(parkedEvents, append(untagged, tagged...)); err != nil {
		t.Fatal(err)
	}
	if err := parking.Park(olderParkedEvents, untagged); err != nil {
		t.Fatal(err)
	}
	outside, dir := signedIn(t, p, personA)
	if _, err := outside.Repo(context.Background()); err != nil {
		t.Fatal(err)
	}
	evs := hookruntest.Spooled(t, outside.Spool)
	if len(evs) != 1 || evs[0].Name != "tagged" || evs[0].Account != personA {
		t.Errorf("queued %+v; want only the tagged event, in its lane", evs)
	}
	if l := lossesIn(t, dir); len(l) != 0 {
		t.Errorf("losses = %v; want none counted", l)
	}
	if _, err := os.Stat(filepath.Join(p.root, ".git", project.GitStoreDir, "events.jsonl")); err != nil {
		t.Errorf("an older terma's parked events were read: %v", err)
	}
}

func TestSandboxedLossesAreCountedOnce(t *testing.T) {
	p := newPushRepo(t)
	sandboxed := sandboxedHook(t, p)
	commit(t, p, sandboxed, []string{"x.go"}, "sess-unknown")
	commit(t, p, sandboxed, []string{"y.go"}, "sess-unknown")
	parking := session.Open(filepath.Join(p.root, ".git", project.GitStoreDir))
	outside, dir := signedIn(t, p, personA)
	if err := parking.Take(parkedLosses, func(path, id string) error {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		copied := filepath.Join(t.TempDir(), "copy")
		if err := os.WriteFile(copied, data, 0o600); err != nil {
			return err
		}
		if err := outside.Spool.ImportLosses(copied, id); err != nil {
			return err
		}
		return os.ErrDeadlineExceeded
	}); err == nil {
		t.Fatal("the crashed move went on")
	}
	for range 3 {
		if _, err := outside.Repo(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if l := lossesIn(t, dir); l[sendas.LostAmbiguousPush] != 2 || len(l) != 1 {
		t.Errorf("losses = %v; want the sandbox's two, once", l)
	}
}

func TestASignedOutSandboxedHookTakesNoSessionsLane(t *testing.T) {
	defer func(f func() int) { gitPushPID = f }(gitPushPID)
	gitPushPID = func() int { return 0 }
	p := newPushRepo(t)
	if err := gitStore(p, personA).Touch(session.Session{ID: "sess-a", Tool: "claude-code"}, []string{"a.go"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	signedOut := sandboxedHook(t, p)
	signedOut.Account = ""
	signedOut.Spool.Bind("")
	prePush(t, p, signedOut, commit(t, p, signedOut, []string{"a.go"}, "sess-a"))
	outside, dir := signedIn(t, p, personA)
	if _, err := outside.Repo(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := lanes(t, outside.Spool); len(got) != 0 {
		t.Errorf("queued %v; want nothing signed out collected", got)
	}
	if l := lossesIn(t, dir); l[sendas.LostSignedOut] != 2 || len(l) != 1 {
		t.Errorf("losses = %v; want the commit and the push counted signed_out", l)
	}
}

func TestAClaimBetweenTheCheckAndTheWriteDecides(t *testing.T) {
	for _, path := range []struct {
		name string
		run  func(Env, *Repo, session.Session)
	}{
		{"touch", func(e Env, r *Repo, s session.Session) { e.Touch(r, s, "Edit", []string{"b.go"}, nil) }},
		{"guessed", func(e Env, r *Repo, s session.Session) { e.TouchGuessed(r, s, "Read", []string{"b.go"}, nil) }},
		{"expected", func(e Env, r *Repo, s session.Session) {
			e.ReportExpected(r, s, []string{"b.go"}, "Bash", []string{"b.go"}, nil)
		}},
	} {
		t.Run(path.name, func(t *testing.T) {
			p := newPushRepo(t)
			sess := session.Session{ID: "sess-a", Tool: "claude-code"}
			asB, dir := signedIn(t, p, personB)
			r, err := asB.Repo(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			asB.afterOwns = func() {
				if err := gitStore(p, personA).Touch(sess, []string{"a.go"}, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			path.run(asB, r, sess)
			if evs := hookruntest.Spooled(t, asB.Spool); len(evs) != 0 {
				t.Errorf("B spooled %s of A's session", hookruntest.Names(evs))
			}
			if l := lossesIn(t, dir); l[sendas.LostAccountConflict] != 1 || len(l) != 1 {
				t.Errorf("losses = %v; want B's event counted account_conflict once", l)
			}
			ms, err := r.Store.Manifests()
			if err != nil || len(ms) != 1 || ms[0].Account != personA || len(ms[0].Files) != 1 {
				t.Fatalf("manifests %+v, %v; want A's session, with A's file alone", ms, err)
			}
		})
	}
}

func TestADeltaClaimDecidesAnUnlockedWrite(t *testing.T) {
	p := newPushRepo(t)
	sess := session.Session{ID: "sess-a", Tool: "claude-code"}
	asB, dir := signedIn(t, p, personB)
	r, err := asB.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(p.root, ".git", project.GitStoreDir)
	if err := os.MkdirAll(store, 0o700); err != nil {
		t.Fatal(err)
	}
	release, err := flock.Lock(context.Background(), filepath.Join(store, "store.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	asB.afterOwns = func() {
		if err := gitStore(p, personA).Touch(sess, []string{"a.go"}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	asB.Touch(r, sess, "Edit", []string{"b.go"}, nil)
	if evs := hookruntest.Spooled(t, asB.Spool); len(evs) != 0 {
		t.Errorf("B spooled %s of A's session", hookruntest.Names(evs))
	}
	if l := lossesIn(t, dir); l[sendas.LostAccountConflict] != 1 || len(l) != 1 {
		t.Errorf("losses = %v; want B's touch counted account_conflict", l)
	}
	asB.afterOwns = nil
	asB.Touch(r, sess, "Edit", []string{"b2.go"}, nil)
	if evs := hookruntest.Spooled(t, asB.Spool); len(evs) != 0 {
		t.Errorf("B spooled %s of A's delta-only session", hookruntest.Names(evs))
	}
	if l := lossesIn(t, dir); l[sendas.LostAccountConflict] != 2 || len(l) != 1 {
		t.Errorf("losses = %v; want both of B's touches counted account_conflict", l)
	}
	ms, err := r.Store.Manifests()
	if err != nil || len(ms) != 1 || ms[0].Account != personA || len(ms[0].Files) != 1 {
		t.Fatalf("manifests %+v, %v; want A's session, with A's file alone", ms, err)
	}
}

func TestAnUnreadableManifestIsNoOnesToReport(t *testing.T) {
	for _, account := range []string{personB, personA} {
		t.Run(account, func(t *testing.T) {
			p := newPushRepo(t)
			sess := session.Session{ID: "sess-a", Tool: "claude-code"}
			if err := gitStore(p, personA).Touch(sess, []string{"a.go"}, time.Now()); err != nil {
				t.Fatal(err)
			}
			tearManifest(t, p, sess.ID)
			as, dir := signedIn(t, p, account)
			r, err := as.Repo(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			as.Touch(r, sess, "Edit", []string{"b.go"}, nil)
			if evs := hookruntest.Spooled(t, as.Spool); len(evs) != 0 {
				t.Errorf("%s spooled %s of a session whose owner can't be read", account, hookruntest.Names(evs))
			}
			if l := lossesIn(t, dir); l[sendas.LostAccountConflict] != 1 || len(l) != 1 {
				t.Errorf("losses = %v; want touch counted account_conflict", l)
			}
		})
	}
}

func TestAnUncountedLossIsNoSandbox(t *testing.T) {
	defer func(f func() int) { gitPushPID = f }(gitPushPID)
	gitPushPID = func() int { return 0 }
	p := newPushRepo(t)
	if err := gitStore(p, personA).Touch(session.Session{ID: "sess-a", Tool: "claude-code"}, []string{"a.go"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	unreadable, dir := signedIn(t, p, sendas.AccountUnreadable)
	losses := filepath.Join(dir, "losses")
	if err := os.Mkdir(losses, 0o700); err != nil {
		t.Fatal(err)
	}
	readOnly(t, losses)
	prePush(t, p, unreadable, commit(t, p, unreadable, []string{"a.go"}, "sess-a"))
	if got := lanes(t, unreadable.Spool); len(got) != 0 {
		t.Errorf("queued %v; want nothing collected while the sign-in couldn't be read", got)
	}
}

func TestAPushPastTheCapIsInALaneOnlyIfEveryCommitAgrees(t *testing.T) {
	defer func(f func() int) { gitPushPID = f }(gitPushPID)
	gitPushPID = func() int { return 0 }
	p := newPushRepo(t)
	for _, s := range []struct{ id, account string }{{"sess-a", personA}, {"sess-b", personB}} {
		if err := gitStore(p, s.account).Touch(session.Session{ID: s.id, Tool: "claude-code"}, []string{s.id + ".go"}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	var stream strings.Builder
	for i := range MaxPushCommits + 1 {
		sess := "sess-a"
		if i == 0 {
			sess = "sess-b"
		}
		msg := fmt.Sprintf("work %d\n\nAgent-Session-Id: %s\nAgent-Tool: claude-code\n", i, sess)
		fmt.Fprintf(&stream, "commit refs/heads/main\nmark :%d\ncommitter T <t@example.com> %d +0000\ndata %d\n%s", i+1, 1700000000+i, len(msg), msg)
		if i == 0 {
			fmt.Fprintf(&stream, "from %s\n", p.sha("HEAD"))
		} else {
			fmt.Fprintf(&stream, "from :%d\n", i)
		}
	}
	cmd := exec.Command("git", "fast-import", "--quiet", "--force")
	cmd.Dir, cmd.Stdin = p.root, strings.NewReader(stream.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fast-import: %v: %s", err, out)
	}
	asA, dir := signedIn(t, p, personA)
	prePush(t, p, asA, p.sha("refs/heads/main"))
	if got := lanes(t, asA.Spool); len(got) != 0 {
		t.Errorf("queued %d events; want the push of A's and B's sessions in no lane", len(got))
	}
	if l := lossesIn(t, dir); l[sendas.LostAmbiguousPush] != 1 || len(l) != 1 {
		t.Errorf("losses = %v; want the push counted ambiguous_push", l)
	}
}

func TestAPushPastTheWalkIsInNoLane(t *testing.T) {
	defer func(f func() int) { gitPushPID = f }(gitPushPID)
	gitPushPID = func() int { return 0 }
	for _, c := range []struct {
		name string
		walk int
		kept bool
	}{{"walked whole", 3, true}, {"past the walk", 2, false}} {
		t.Run(c.name, func(t *testing.T) {
			p := newPushRepo(t)
			if err := gitStore(p, personA).Touch(session.Session{ID: "sess-a", Tool: "claude-code"}, []string{"a.go"}, time.Now()); err != nil {
				t.Fatal(err)
			}
			for i := range 3 {
				p.git("commit", "-q", "--allow-empty", "-m", fmt.Sprintf("work %d\n\nAgent-Session-Id: sess-a\nAgent-Tool: claude-code\n", i))
			}
			asA, dir := signedIn(t, p, personA)
			asA.pushWalk = c.walk
			asA.AwaitPush = func(path string) { AwaitPush(context.Background(), asA, path) }
			prePush(t, p, asA, p.sha("HEAD"))
			got, l := lanes(t, asA.Spool), lossesIn(t, dir)
			if c.kept != (len(got) == 1) || c.kept != (len(l) == 0) || !c.kept && l[sendas.LostAmbiguousPush] != 1 {
				t.Errorf("queued %d, losses %v; want kept %v, else counted ambiguous_push", len(got), l, c.kept)
			}
		})
	}
}

func tearManifest(t *testing.T, p *pushRepo, id string) {
	t.Helper()
	var manifest string
	_ = filepath.WalkDir(filepath.Join(p.root, ".git", project.GitStoreDir), func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Name() == id+".json" {
			manifest = path
		}
		return nil
	})
	if manifest == "" {
		t.Fatalf("no manifest of %s", id)
	}
	if err := os.WriteFile(manifest, []byte("{torn"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestARecordOfAnUnreadableManifestIsInNoLane(t *testing.T) {
	defer func(f func() int) { gitPushPID = f }(gitPushPID)
	gitPushPID = func() int { return 0 }
	p := newPushRepo(t)
	if err := gitStore(p, personA).Touch(session.Session{ID: "sess-a", Tool: "claude-code"}, []string{"a.go"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	tearManifest(t, p, "sess-a")
	asB, dir := signedIn(t, p, personB)
	prePush(t, p, asB, commit(t, p, asB, []string{"a.go"}, "sess-a"))
	if got := lanes(t, asB.Spool); len(got) != 0 {
		t.Errorf("queued %v; want nothing of a session whose owner can't be read", got)
	}
	if l := lossesIn(t, dir); l[sendas.LostAmbiguousPush] != 2 || len(l) != 1 {
		t.Errorf("losses = %v; want the commit and the push counted ambiguous_push", l)
	}
}

func TestAnUnreadableManifestGivesARecordNoLane(t *testing.T) {
	for _, own := range []spool.Lane{{Account: personB}, {Lost: sendas.LostUnreadable}} {
		for _, accounts := range [][]string{{sendas.AccountUnreadable}, {personB, sendas.AccountUnreadable}} {
			if lane, ok := recordLane(own, accounts); ok {
				t.Errorf("collected in %+v, sessions %q: lane %+v; want none", own, accounts, lane)
			}
		}
	}
}

func TestAnUnreadableManifestRefusesAnUnlockedWrite(t *testing.T) {
	p := newPushRepo(t)
	sess := session.Session{ID: "sess-b", Tool: "claude-code"}
	if err := gitStore(p, personB).Touch(sess, []string{"b.go"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	asB, dir := signedIn(t, p, personB)
	r, err := asB.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	asB.afterOwns = func() {
		tearManifest(t, p, sess.ID)
		release, err := flock.Lock(context.Background(), filepath.Join(p.root, ".git", project.GitStoreDir, "store.lock"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(release)
	}
	asB.Touch(r, sess, "Edit", []string{"c.go"}, nil)
	if evs := hookruntest.Spooled(t, asB.Spool); len(evs) != 0 {
		t.Errorf("B spooled %s of a session whose owner can't be read", hookruntest.Names(evs))
	}
	if l := lossesIn(t, dir); l[sendas.LostAccountConflict] != 1 || len(l) != 1 {
		t.Errorf("losses = %v; want B's touch counted account_conflict", l)
	}
}

func TestAConflictIsCountedOncePerEvent(t *testing.T) {
	p := newPushRepo(t)
	sess := session.Session{ID: "sess-a", Tool: "codex"}
	if err := gitStore(p, personA).Touch(sess, []string{"a.go"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	asB, dir := signedIn(t, p, personB)
	r, err := asB.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	asB.Expect(r, sess, []string{"b.go"})
	asB.Touch(r, sess, "apply_patch", []string{"b.go"}, nil)
	if l := lossesIn(t, dir); l[sendas.LostAccountConflict] != 1 {
		t.Errorf("losses = %v; want one account_conflict", l)
	}
}

func TestASandboxedPushOfASessionWithNoAgentIsNoOnes(t *testing.T) {
	defer func(f func() int) { gitPushPID = f }(gitPushPID)
	gitPushPID = func() int { return 0 }
	p := newPushRepo(t)
	if err := gitStore(p, personA).Touch(session.Session{ID: "sess-a", Tool: "claude-code"}, []string{"a.go"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	sandboxed := sandboxedHook(t, p)
	commit(t, p, sandboxed, []string{"a.go"}, "sess-a")
	p.git("commit", "-q", "--allow-empty", "-m", "work\n\nAgent-Session-Id: sess-x\n")
	prePush(t, p, sandboxed, p.sha("HEAD"))
	outside, _ := signedIn(t, p, personA)
	if _, err := outside.Repo(context.Background()); err != nil {
		t.Fatal(err)
	}
	for name := range lanes(t, outside.Spool) {
		if strings.HasPrefix(name, semconv.TermaPushEvent) {
			t.Errorf("queued the push %s; want it no one's", name)
		}
	}
}

func TestATouchOfAnotherPersonsSessionInASiblingSendsNothing(t *testing.T) {
	p := newPushRepo(t)
	wt := filepath.Join(t.TempDir(), "wt")
	p.git("worktree", "add", "-q", wt)
	sess := session.Session{ID: "sess-a", Tool: "claude-code"}
	if err := gitStore(p, personA).Touch(sess, []string{"a.go"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	asB, dir := signedIn(t, p, personB)
	r, err := asB.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	asB.Touch(r, sess, "Edit", []string{filepath.Join(wt, "w.go")}, nil)
	asB.TouchGuessed(r, sess, "Read", []string{filepath.Join(wt, "w.go")}, nil)
	if evs := hookruntest.Spooled(t, asB.Spool); len(evs) != 0 {
		t.Errorf("B spooled %s of A's session", hookruntest.Names(evs))
	}
	if l := lossesIn(t, dir); l[sendas.LostAccountConflict] != 2 {
		t.Errorf("losses = %v; want both touches counted account_conflict", l)
	}
}
