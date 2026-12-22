package hookrun_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

func TestOpenCoachScopesASessionToItsRepositoryAndDestination(t *testing.T) {
	a, b, stateDir := hookruntest.InitRepo(t), hookruntest.InitRepo(t), t.TempDir()
	hookruntest.CoachOn(t, stateDir)
	hookruntest.WriteFile(t, a, "sub/a.go", "package sub")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(filepath.Join(a, "sub"), link); err != nil {
		t.Skip(err)
	}
	scope := func(cwd string, change func(*hookrun.Env)) string {
		t.Helper()
		env := hookrun.Env{StateDir: stateDir, Now: time.Now(), Cwd: b, Policy: hookruntest.Admitting(a), Project: hookruntest.ProjectID, Getenv: func(string) string { return "" }}
		if change != nil {
			change(&env)
		}
		s, ok := env.OpenCoach("claude-code", "s1", cwd)
		if !ok {
			t.Fatal("the coach is off")
		}
		return s.Scope
	}
	routed := func(enrollment string) func(*hookrun.Env) {
		return func(e *hookrun.Env) {
			e.Routing = hookrun.NewRouting("default", &routing.State{Projects: []routing.Project{{EnrollmentID: enrollment, OrganizationID: "org", ProjectID: enrollment,
				Policy: config.Policy{Mode: config.ModeRepo, Repositories: []string{"github.com/acme/" + filepath.Base(a)}, ProjectID: enrollment, OrganizationID: "org", FetchedAt: e.Now}}}})
		}
	}
	base := scope(a, nil)
	for name, same := range map[string]string{"a subdirectory": scope(filepath.Join(a, "sub"), nil), "a link into it": scope(link, nil),
		"no cwd in the payload": scope("", func(e *hookrun.Env) { e.Cwd = a })} {
		if same != base {
			t.Errorf("%s changed the scope: %q, want %q", name, same, base)
		}
	}
	for name, other := range map[string]string{"another repository": scope(b, nil), "outside git": scope(t.TempDir(), nil),
		"another project":     scope(a, func(e *hookrun.Env) { e.Project = "project-b" }),
		"no longer collected": scope(a, func(e *hookrun.Env) { e.Policy = hookruntest.Admitting(b) })} {
		if other == base {
			t.Errorf("%s kept the scope %q", name, base)
		}
	}
	if x, y := scope(t.TempDir(), nil), scope(t.TempDir(), nil); x != y {
		t.Errorf("two directories outside git differ: %q, %q", x, y)
	}
	if x, y := scope(a, routed("one")), scope(a, routed("two")); x == y {
		t.Errorf("two routed destinations share the scope %q", x)
	}
	if x, y := scope(a, routed("one")), scope(filepath.Join(a, "sub"), routed("one")); x != y {
		t.Errorf("a subdirectory changed the routed scope: %q, %q", x, y)
	}
}

func TestOpenCoachKeepsOneScopeForARepositoryWithoutAnOrigin(t *testing.T) {
	stateDir := t.TempDir()
	hookruntest.CoachOn(t, stateDir)
	git := func(dir string, args ...string) {
		t.Helper()
		if _, err := gitx.Git(t.Context(), dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	local := func() string {
		root := hookruntest.InitRepo(t)
		git(root, "remote", "remove", "origin")
		git(root, "commit", "-q", "--allow-empty", "-m", "start")
		return root
	}
	scope := func(cwd string) string {
		t.Helper()
		env := hookrun.Env{StateDir: stateDir, Now: time.Now(), Cwd: cwd, Project: hookruntest.ProjectID, Getenv: func(string) string { return "" }}
		s, ok := env.OpenCoach("claude-code", "s1", cwd)
		if !ok {
			t.Fatal("the coach is off")
		}
		return s.Scope
	}
	a, b := local(), local()
	worktree, link := filepath.Join(t.TempDir(), "wt"), filepath.Join(t.TempDir(), "link")
	git(a, "worktree", "add", "-q", worktree)
	if err := os.Symlink(a, link); err != nil {
		t.Skip(err)
	}
	for name, dir := range map[string]string{"a linked worktree": worktree, "a link to it": link} {
		if got, want := scope(dir), scope(a); got != want {
			t.Errorf("%s changed the scope: %q, want %q", name, got, want)
		}
	}
	if scope(a) == scope(b) {
		t.Error("two repositories without an origin share a scope")
	}
}

func TestOpenCoachSitsOutAnUnreadableAccount(t *testing.T) {
	stateDir := t.TempDir()
	hookruntest.CoachOn(t, stateDir)
	for account, want := range map[string]bool{"": true, "acct-a": true, sendas.AccountUnreadable: false} {
		env := hookrun.Env{StateDir: stateDir, Now: time.Now(), Account: account, Getenv: func(string) string { return "" }}
		if _, ok := env.OpenCoach("claude-code", "s1", t.TempDir()); ok != want {
			t.Errorf("account %q: open = %v, want %v", account, ok, want)
		}
	}
}
