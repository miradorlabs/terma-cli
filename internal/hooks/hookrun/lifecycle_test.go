package hookrun

import (
	"context"
	"github.com/miradorlabs/terma-cli/internal/spool"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/session"
)

func TestTouchReportsEachFileUnderItsOwnRepository(t *testing.T) {
	t.Parallel()
	own, other, denied := hookruntest.InitRepo(t), hookruntest.InitRepo(t), hookruntest.InitRepo(t)
	outside := t.TempDir()
	stateDir := t.TempDir()
	sp, _ := hookruntest.OpenSpool(t.TempDir())
	var claimed []string
	env := Env{
		StateDir: stateDir, Now: time.Now(), Cwd: own, Spool: sp, Project: hookruntest.ProjectID,
		Policy:  listing("github.com/acme/"+filepath.Base(own), "github.com/acme/"+filepath.Base(other)),
		OnClaim: func(root string) { claimed = append(claimed, root) },
	}
	r, err := env.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	const sid = "sess-touch-1"
	env.Touch(r, session.Session{ID: sid, Tool: "claude-code"}, "Edit", []string{
		"src/b.go",
		filepath.Join(other, "lib", "x.go"),
		filepath.Join(denied, "secret.go"),
		filepath.Join(outside, "notes.md"),
		filepath.Join(own, "src", "a.go"),
		filepath.Join(other, "gone", "deleted.go"),
	}, nil)

	events := hookruntest.Spooled(t, sp)
	if len(events) != 2 {
		t.Fatalf("want one event per collected repository, got %s", hookruntest.Names(events))
	}
	for i, want := range []struct {
		root, files string
	}{{own, "src/a.go,src/b.go"}, {other, "gone/deleted.go,lib/x.go"}} {
		ev, name := events[i], filepath.Base(want.root)
		if ev.Name != semconv.TermaFilesTouchedEvent || hookruntest.Joined(ev.Attrs[semconv.TermaFilesPathsKey]) != want.files {
			t.Errorf("event %d = %+v, want %s's %s", i, ev, name, want.files)
		}
		if ev.Repository.Origin != "github.com/acme/"+name || ev.Attrs[AttrProjectID] != hookruntest.ProjectID {
			t.Errorf("event %d is delivered as %q for %v, want %s's", i, ev.Repository.Origin, ev.Attrs[AttrProjectID], name)
		}
		for k, v := range map[string]string{
			semconv.VCSRepositoryURLFullKey: "https://github.com/acme/" + name, semconv.VCSOwnerNameKey: "acme",
			semconv.VCSRepositoryNameKey: name, semconv.VCSProviderNameKey: "github",
		} {
			if ev.Attrs[k] != v {
				t.Errorf("event %d %s = %v, want %s", i, k, ev.Attrs[k], v)
			}
		}
	}
	if c, ok := claim.Read(stateDir, sid, time.Now()); !ok || c.Repo != filepath.Base(own) || c.Repository.Origin != "github.com/acme/"+filepath.Base(own) {
		t.Errorf("claim = %+v, %v: the session's own repository claims it", c, ok)
	}
	lane := events[0].Account
	if events[0].NoPerson {
		lane = sendas.NoPersonLane
	}
	if c, _ := claim.Read(stateDir, sid, time.Now()); lane == "" || c.Account != lane {
		t.Errorf("claim made under %q, the events' lane %q", c.Account, lane)
	}
	for _, root := range claimed {
		if root != own {
			t.Errorf("OnClaim(%q): only the session's own repository is wired", root)
		}
	}
	for root, want := range map[string]string{own: "src/a.go,src/b.go", other: "", denied: ""} {
		if got := manifestFiles(t, root, sid); got != want {
			t.Errorf("%s's manifest = %q, want %q", filepath.Base(root), got, want)
		}
	}
	if blob := hookruntest.Names(events) + hookruntest.Joined(events[0].Attrs[semconv.TermaFilesPathsKey]) + hookruntest.Joined(events[1].Attrs[semconv.TermaFilesPathsKey]); strings.Contains(blob, "secret") || strings.Contains(blob, "notes") {
		t.Errorf("a file outside the collected repositories was spooled: %s", blob)
	}
}

func TestTouchInAGlobalFolderOutsideGitNamesNoRepository(t *testing.T) {
	t.Parallel()
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	stateDir := t.TempDir()
	sp, _ := hookruntest.OpenSpool(t.TempDir())
	env := Env{StateDir: stateDir, Now: time.Now(), Cwd: dir, Spool: sp, Policy: config.Policy{Mode: config.ModeGlobal, DefaultProjectID: "p-default"}}
	r, err := env.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	env.Touch(r, session.Session{ID: "sess-touch-3", Tool: "claude-code"}, "Write", []string{"notes.md"}, nil)
	events := hookruntest.Spooled(t, sp)
	if len(events) != 1 || hookruntest.Joined(events[0].Attrs[semconv.TermaFilesPathsKey]) != "notes.md" {
		t.Fatalf("spooled %+v", events)
	}
	for _, k := range []string{semconv.VCSRepositoryURLFullKey, semconv.VCSRepositoryNameKey, semconv.VCSOwnerNameKey, semconv.TermaCheckoutIDKey} {
		if v, ok := events[0].Attrs[k]; ok {
			t.Errorf("%s = %v outside git", k, v)
		}
	}
}

func TestTouchOutsideCollectedRepositoriesSpoolsNothing(t *testing.T) {
	t.Parallel()
	root, stateDir, sp := hookruntest.Project(t)
	denied := hookruntest.InitRepo(t)
	env := Env{StateDir: stateDir, Now: time.Now(), Cwd: root, Spool: sp, Project: hookruntest.ProjectID, Policy: hookruntest.Admitting(root)}
	r, err := env.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	env.Touch(r, session.Session{ID: "sess-touch-2", Tool: "codex"}, "apply_patch", []string{
		filepath.Join(denied, "a.go"), filepath.Join(t.TempDir(), "b.go"), "",
	}, nil)
	if events := hookruntest.Spooled(t, sp); len(events) != 0 {
		t.Fatalf("spooled %s", hookruntest.Names(events))
	}
}

func TestCheckoutIDPinsTheSharedVectors(t *testing.T) {
	t.Parallel()
	for root, want := range map[string]string{
		"/work/repo":                     "ddc5e473a09bd156b4eb7c426367aa59",
		"/work/repo/.claude/worktrees/x": "181e983f33192a1a71e6bd8ce72e9776",
		`C:\work\repo`:                   "1f2a010850eb4d2af56ef8a8ec4bd8e8",
	} {
		if got, helper := CheckoutID(root), hookruntest.CheckoutID(root); got != want || helper != want {
			t.Errorf("CheckoutID(%q) = %s, hookruntest.CheckoutID = %s, want %s", root, got, helper, want)
		}
	}
}

func TestTouchNamesEachCheckoutByIDAndReportNone(t *testing.T) {
	t.Parallel()
	own, other := hookruntest.InitRepo(t), hookruntest.InitRepo(t)
	sp, _ := hookruntest.OpenSpool(t.TempDir())
	env := Env{
		StateDir: t.TempDir(), Now: time.Now(), Cwd: own, Spool: sp, Project: hookruntest.ProjectID,
		Policy: listing("github.com/acme/"+filepath.Base(own), "github.com/acme/"+filepath.Base(other)),
	}
	r, err := env.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	sess := session.Session{ID: "sess-checkout-id", Tool: "claude-code"}
	paths := []string{filepath.Join(own, "a.go"), filepath.Join(other, "b.go")}
	env.Touch(r, sess, "Edit", paths, nil)
	env.ReportExpected(r, sess, nil, "Bash", paths, nil)

	events := hookruntest.Spooled(t, sp)
	if len(events) != 4 {
		t.Fatalf("spooled %s", hookruntest.Names(events))
	}
	for i, want := range []string{hookruntest.CheckoutID(own), hookruntest.CheckoutID(other), "", ""} {
		got, stamped := events[i].Attrs[semconv.TermaCheckoutIDKey].(string)
		if got != want || stamped != (want != "") {
			t.Errorf("event %d (%v) checkout id = %q, want %q", i, events[i].Attrs[semconv.GenAIToolNameKey], got, want)
		}
	}
}

func manifestFiles(t *testing.T, root, sid string) string {
	t.Helper()
	ms, err := hookruntest.Store(t, root).Manifests()
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, m := range ms {
		if m.SessionID == sid {
			for f := range m.Files {
				files = append(files, f)
			}
		}
	}
	slices.Sort(files)
	return strings.Join(files, ",")
}

func TestTouchAtBackdatesTheRecordAndOnlyTouchAtAttributes(t *testing.T) {
	t.Parallel()
	own := hookruntest.InitRepo(t)
	stateDir := t.TempDir()
	sp, _ := hookruntest.OpenSpool(t.TempDir())
	now := time.Now()
	env := Env{StateDir: stateDir, Now: now, Cwd: own, Spool: sp, Project: hookruntest.ProjectID,
		Policy: listing("github.com/acme/" + filepath.Base(own))}
	r, err := env.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	at := now.Add(-20 * 24 * time.Hour)
	sess := session.Session{ID: "sess-touch-at", Tool: "muse"}
	if !env.TouchTelemetryAt(r, sess, at, "write_file", []string{filepath.Join(own, "old.go")}, nil) {
		t.Fatal("telemetry-only touch failed")
	}
	if !env.TouchAt(r, sess, at, "write_file", []string{filepath.Join(own, "new.go")}, nil) {
		t.Fatal("touch failed")
	}
	events := hookruntest.Spooled(t, sp)
	if len(events) != 2 {
		t.Fatalf("events %s", hookruntest.Names(events))
	}
	for _, e := range events {
		if !e.Time.Equal(at) || !e.EnqueuedAt.Equal(now) {
			t.Errorf("%v: time %v enqueued %v", e.Attrs[semconv.TermaFilesPathsKey], e.Time, e.EnqueuedAt)
		}
	}
	ms, _ := r.Store.Manifests()
	if len(ms) != 1 || len(ms[0].Files) != 1 || ms[0].Files["new.go"].IsZero() || !ms[0].Files["new.go"].Equal(now) {
		t.Fatalf("manifests %+v, want only new.go, touched now", ms)
	}
}

func TestEmitSpooledNeverParks(t *testing.T) {
	t.Parallel()
	own := hookruntest.InitRepo(t)
	env := Env{StateDir: t.TempDir(), Now: time.Now(), Cwd: own, Project: hookruntest.ProjectID, Account: hookruntest.Account,
		Policy: listing("github.com/acme/" + filepath.Base(own))}
	r, err := env.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if env.EmitSpooled(r, spool.Event{Name: "x", SessionID: "s"}) {
		t.Fatal("emitted without a spool")
	}
	if env.EmitFor(r, spool.Event{Name: "y", SessionID: "s"}) != true {
		t.Fatal("EmitFor did not park")
	}
	sp, _ := hookruntest.OpenSpool(t.TempDir())
	env.Spool = sp
	if !env.Unpark(r) {
		t.Fatal("unpark failed")
	}
	if got := hookruntest.Names(hookruntest.Spooled(t, sp)); got != "y" {
		t.Fatalf("spooled %s, want only the parked event", got)
	}
}

func TestAdmitTargetFailsClosedForAFileWhoseFolderIsGone(t *testing.T) {
	t.Parallel()
	outside := t.TempDir()
	never := func(string, string) bool { return false }
	if !AdmitTarget(outside, "new.txt", false, never) {
		t.Fatal("a new file in an existing folder outside git was refused")
	}
	if AdmitTarget(outside, "moved-repo/secret.txt", false, never) {
		t.Fatal("a file in a folder that is gone was admitted")
	}
	if AdmitTarget(outside, ".", true, never) || !AdmitTarget(outside, ".", true, func(string, string) bool { return true }) {
		t.Fatal("folders outside git follow the route's answer for outside git")
	}
	if AdmitTarget("", "rel.txt", false, never) || AdmitTarget(outside, "~/x", false, never) {
		t.Fatal("an unresolvable path was admitted")
	}
}

func TestHistoryAdmitsOnlyTargetsWhoseFolderIsThere(t *testing.T) {
	t.Parallel()
	mono := hookruntest.InitRepo(t)
	hookruntest.WriteFile(t, mono, "README.md", "made-up\n")
	nested := filepath.Join(mono, "secret")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", nested, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	monoOnly := func(gitDir, _ string) bool { return gitDir == filepath.Join(mono, ".git") }
	target := filepath.Join(nested, "a.go")
	if AdmitExistingTarget(mono, target, false, monoOnly) {
		t.Fatal("a file in the excluded nested checkout was admitted")
	}
	if err := os.Rename(nested, filepath.Join(t.TempDir(), "moved")); err != nil {
		t.Fatal(err)
	}
	if !AdmitTarget(mono, target, false, monoOnly) {
		t.Fatal("live admission should still take a new folder in the collected repository")
	}
	if AdmitExistingTarget(mono, target, false, monoOnly) {
		t.Fatal("history admitted a file of the moved excluded checkout as the parent's")
	}
	if !AdmitExistingTarget(mono, "README.md", false, monoOnly) || !AdmitExistingTarget(mono, ".", true, monoOnly) {
		t.Fatal("history refused a target that is there")
	}
}

func TestHistoryRefusesADeinitializedSubmodulesFolder(t *testing.T) {
	t.Parallel()
	parent := hookruntest.InitRepo(t)
	if err := os.WriteFile(filepath.Join(parent, ".gitmodules"), []byte("[submodule \"private\"]\n\tpath = private\n\turl = https://github.com/acme/private.git\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(parent, "private"), 0o755); err != nil {
		t.Fatal(err)
	}
	hookruntest.WriteFile(t, parent, "lib/ok.go", "made-up\n")
	parentOnly := func(gitDir, _ string) bool { return gitDir == filepath.Join(parent, ".git") }
	for _, tc := range []struct {
		target string
		isDir  bool
		want   bool
	}{
		{"private/README.md", false, false},
		{"private", true, false},
		{"lib/ok.go", false, true},
		{"lib/gone.go", false, false},
		{"lib", true, true},
	} {
		if got := AdmitExistingTarget(parent, tc.target, tc.isDir, parentOnly); got != tc.want {
			t.Errorf("%s: admitted %v, want %v", tc.target, got, tc.want)
		}
	}
}
