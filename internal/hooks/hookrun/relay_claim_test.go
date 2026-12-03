package hookrun

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func TestHooksClaimSessionsForTheRelay(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	root := hookruntest.InitRepo(t)
	sp, _ := hookruntest.OpenSpool(t.TempDir())
	claimed := 0
	env := func(stdin string) Env {
		return Env{StateDir: stateDir, Now: time.Now(), Cwd: t.TempDir(), Stdin: strings.NewReader(stdin), Spool: sp, Policy: hookruntest.Admitting(root), Project: "project-a", OnClaim: func(got string) {
			if claimed++; got != root {
				t.Errorf("OnClaim(%q), want the checkout %q", got, root)
			}
		}}
	}
	const claude, codex = "claude-session-1", "codex-thread-1"
	if err := startSession(context.Background(), env(`{"session_id":"`+claude+`","cwd":"`+hookruntest.InJSON(root)+`","model":"m"}`)); err != nil {
		t.Fatal(err)
	}
	if err := editFile(context.Background(), env(`{"session_id":"`+codex+`","cwd":"`+hookruntest.InJSON(root)+`","tool_name":"shell","tool_input":{"command":"ls"}}`)); err != nil {
		t.Fatal(err)
	}
	payload := `{"session_id":"` + codex + `","cwd":"` + hookruntest.InJSON(root) + `","tool_name":"shell"}`
	if !ClaimFromPayload(context.Background(), env(""), mustPayloadSession(t, payload), "codex") {
		t.Fatal("a Codex hook that spooled nothing did not claim from its payload")
	}
	for sid, tool := range map[string]string{claude: "claude-code", codex: "codex"} {
		c, ok := claim.Read(stateDir, sid, time.Now())
		if !ok || c.ProjectID != "project-a" || c.Tool != tool || c.Repo != filepath.Base(root) {
			t.Errorf("%s claim = %+v, %v", sid, c, ok)
		}
	}
	if claimed == 0 {
		t.Fatal("OnClaim was never called")
	}
}

func TestAnExpiredPolicyStillClaims(t *testing.T) {
	t.Parallel()
	configDir, stateDir := t.TempDir(), t.TempDir()
	root := hookruntest.InitRepo(t)
	expired := config.Policy{Mode: config.ModeRepo, Repositories: hookruntest.Admitting(root).Repositories, ProjectID: "project-a", Revision: 1, FetchedAt: time.Now().Add(-config.MaxPolicyAge - time.Hour)}
	sp, _ := hookruntest.OpenSpool(t.TempDir())
	claimed := false
	env := Env{ConfigDir: configDir, StateDir: stateDir, Now: time.Now(), Cwd: root, Spool: sp, Policy: expired, Project: "project-a", OnClaim: func(string) { claimed = true },
		Stdin: strings.NewReader(`{"session_id":"expired-session","cwd":"` + hookruntest.InJSON(root) + `","model":"m"}`)}
	if err := startSession(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	if c, ok := claim.Read(stateDir, "expired-session", time.Now()); !ok || c.ProjectID != "project-a" || !claimed {
		t.Fatalf("claim = %+v, %v; OnClaim called = %v", c, ok, claimed)
	}
	for _, e := range hookruntest.Spooled(t, sp) {
		if e.Attrs[AttrProjectID] != "project-a" {
			t.Fatalf("%s spooled without the project: %v", e.Name, e.Attrs)
		}
	}
}

func TestEachDeveloperClaimsForTheirOwnProject(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	root := hookruntest.InitRepo(t)
	sp, _ := hookruntest.OpenSpool(t.TempDir())
	for sid, project := range map[string]string{"backend-session": "project-backend", "billing-session": "project-billing"} {
		env := Env{StateDir: stateDir, Now: time.Now(), Cwd: root, Spool: sp, Project: project, Policy: hookruntest.Admitting(root),
			Stdin: strings.NewReader(`{"session_id":"` + sid + `","cwd":"` + hookruntest.InJSON(root) + `","model":"m"}`)}
		if err := startSession(context.Background(), env); err != nil {
			t.Fatal(err)
		}
		if c, ok := claim.Read(stateDir, sid, time.Now()); !ok || c.ProjectID != project {
			t.Errorf("%s claim = %+v, %v; want %s", sid, c, ok, project)
		}
	}
	for _, e := range hookruntest.Spooled(t, sp) {
		want := map[string]string{"backend-session": "project-backend", "billing-session": "project-billing"}[e.SessionID]
		if e.Attrs[AttrProjectID] != want {
			t.Errorf("%s from %s: project %v, want %s", e.Name, e.SessionID, e.Attrs[AttrProjectID], want)
		}
	}
}

func TestNoClaimWithoutAProject(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	root := hookruntest.InitRepo(t)
	env := Env{StateDir: stateDir, Now: time.Now(), Cwd: root, Policy: hookruntest.Admitting(root), Stdin: strings.NewReader(`{"session_id":"s1","cwd":"` + hookruntest.InJSON(root) + `"}`)}
	_ = startSession(context.Background(), env)
	if _, ok := claim.Read(stateDir, "s1", time.Now()); ok {
		t.Fatal("a developer without a project claimed a session")
	}
}

func TestGlobalModeClaimsEverySession(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	global := config.Policy{Mode: config.ModeGlobal, DefaultProjectID: "p-default"}
	known := hookruntest.InitRepo(t)
	if _, err := gitx.Git(context.Background(), known, "remote", "set-url", "origin", "git@github.com:org/app.git"); err != nil {
		t.Fatal(err)
	}
	unknown := hookruntest.InitRepo(t)
	scratch := t.TempDir()
	last := hookruntest.InitRepo(t)
	claimIn := func(dir, sid string, pol config.Policy) (claim.Claim, bool) {
		env := Env{StateDir: stateDir, Now: time.Now(), Cwd: dir, Stdin: strings.NewReader(""), Policy: pol, Account: hookruntest.Account}
		ClaimFromPayload(context.Background(), env, PayloadSession{ID: sid, Cwd: dir}, "claude-code")
		return claim.Read(stateDir, sid, time.Now())
	}
	for _, tc := range []struct{ dir, sid, want string }{
		{known, "g-known", "p-default"},
		{unknown, "g-unknown", "p-default"},
		{scratch, "g-scratch", "p-default"},
		{last, "g-last", "p-default"},
	} {
		c, ok := claimIn(tc.dir, tc.sid, global)
		if !ok || c.ProjectID != tc.want {
			t.Errorf("%s: claim %+v, %v; want %s", tc.sid, c, ok, tc.want)
		}
	}
	for _, dir := range []string{known, unknown, scratch} {
		if _, ok := claimIn(dir, "r-"+filepath.Base(dir), config.DefaultPolicy()); ok {
			t.Errorf("repo mode claimed a session in %s", dir)
		}
	}
	want, _ := filepath.EvalSymlinks(scratch)
	if c, _ := claim.Read(stateDir, "g-scratch", time.Now()); c.Root != "" || c.Cwd != want {
		t.Errorf("scratch claim root %q, cwd %q; want no root and %q", c.Root, c.Cwd, want)
	}
}

func TestTheClaimNamesTheDirectoryTheHookRanIn(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	repo := hookruntest.InitRepo(t)
	sub := filepath.Join(repo, "frontend")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	root, _ := filepath.EvalSymlinks(repo)
	dir, _ := filepath.EvalSymlinks(sub)
	sp, _ := hookruntest.OpenSpool(t.TempDir())
	env := Env{StateDir: stateDir, Now: time.Now(), Cwd: sub, Policy: hookruntest.Admitting(repo), Spool: sp, Version: "test", Project: "proj",
		Stdin: strings.NewReader(`{"session_id":"sess-sub","cwd":"` + hookruntest.InJSON(sub) + `","hook_event_name":"SessionStart"}`)}
	if err := startSession(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	payloadEnv := Env{StateDir: stateDir, Now: time.Now(), Cwd: sub, Policy: hookruntest.Admitting(repo), Project: "proj", Account: hookruntest.Account}
	ClaimFromPayload(context.Background(), payloadEnv, PayloadSession{ID: "sess-payload", Cwd: sub}, "codex")
	for _, sid := range []string{"sess-sub", "sess-payload"} {
		if c, ok := claim.Read(stateDir, sid, time.Now()); !ok || c.Root != root || c.Cwd != dir {
			t.Errorf("%s: claim root %q, cwd %q, %v; want %q, %q", sid, c.Root, c.Cwd, ok, root, dir)
		}
	}
}

func mustPayloadSession(t *testing.T, payload string) PayloadSession {
	t.Helper()
	s, ok := ReadPayloadSession([]byte(payload))
	if !ok {
		t.Fatalf("no session in %s", payload)
	}
	return s
}

func TestCommitHooksKeepTheAgentsDirectory(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	root := hookruntest.InitRepo(t)
	ctx := context.Background()
	if _, err := gitx.Git(ctx, root, "remote", "set-url", "origin", "git@github.com:o/r.git"); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "frontend")
	hookruntest.WriteFile(t, root, "frontend/src/x.ts", "x\n")
	sp, _ := hookruntest.OpenSpool(t.TempDir())
	env := func(cwd, stdin string, args ...string) Env {
		return Env{StateDir: stateDir, Now: time.Now(), Cwd: cwd, Policy: listing("github.com/o/r"), Args: args,
			Stdin: strings.NewReader(stdin), Spool: sp, Version: "test", Project: "proj_test"}
	}
	if err := startSession(ctx, env(sub, `{"session_id":"sess-sub","cwd":"`+hookruntest.InJSON(sub)+`","hook_event_name":"SessionStart"}`)); err != nil {
		t.Fatal(err)
	}
	edit := `{"session_id":"sess-sub","cwd":"` + hookruntest.InJSON(sub) + `","tool_name":"Write","tool_input":{"file_path":"` +
		hookruntest.InJSON(filepath.Join(sub, "src", "x.ts")) + `"}}`
	if err := editFile(ctx, env(sub, edit)); err != nil {
		t.Fatal(err)
	}
	if _, err := gitx.Git(ctx, root, "add", "frontend/src/x.ts"); err != nil {
		t.Fatal(err)
	}
	msgPath := filepath.Join(t.TempDir(), "MSG")
	if err := os.WriteFile(msgPath, []byte("Add x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := PrepareCommitMsg(ctx, env(root, "", msgPath, "message")); err != nil {
		t.Fatal(err)
	}
	if _, err := gitx.Git(ctx, root, "commit", "-q", "-F", msgPath); err != nil {
		t.Fatal(err)
	}
	if err := PostCommit(ctx, env(root, "")); err != nil {
		t.Fatal(err)
	}
	if n := len(hookruntest.Named(hookruntest.Spooled(t, sp), semconv.TermaCommitEvent)); n != 1 {
		t.Fatalf("the commit was not attributed to the session: %d terma.commit events", n)
	}
	tree, _ := filepath.EvalSymlinks(root)
	dir, _ := filepath.EvalSymlinks(sub)
	if c, ok := claim.Read(stateDir, "sess-sub", time.Now()); !ok || c.Root != tree || c.Cwd != dir {
		t.Errorf("after the commit hooks: claim root %q, cwd %q, %v; want %q, %q", c.Root, c.Cwd, ok, tree, dir)
	}
}
