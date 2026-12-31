package doctor

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/session"

	termaproject "github.com/miradorlabs/terma-cli/internal/project"
)

func TestUncommittedIsShownOnlyWhereACommitClearsIt(t *testing.T) {
	unstamped := func() config.Policy { p := stamping(); p.GitHooks = false; return p }()
	expired := func() config.Policy { p := stamping(); p.FetchedAt = time.Now().Add(-8 * 24 * time.Hour); return p }()
	for name, tc := range map[string]struct {
		policy  config.Policy
		install bool
		setup   func(t *testing.T, root string)
		folder  bool
		want    bool
	}{
		"hooks installed": {policy: stamping(), install: true, want: true},
		"hooks from a terma without commit-msg, beside the person's own": {policy: stamping(), install: true, want: true, setup: func(t *testing.T, root string) {
			if err := os.WriteFile(filepath.Join(root, ".git", "hooks", "commit-msg"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		"hooks from a terma without commit-msg": {policy: stamping(), install: true, want: true, setup: func(t *testing.T, root string) {
			if err := os.Remove(filepath.Join(root, ".git", "hooks", "commit-msg")); err != nil {
				t.Fatal(err)
			}
		}},
		"hooks off by policy":                    {policy: unstamped},
		"hooks off by policy, still installed":   {policy: unstamped, install: true},
		"a policy not refreshed for over a week": {policy: expired, install: true},
		"hooks not installed yet":                {policy: stamping()},
		"the repository's own hooks path": {policy: stamping(), install: true, setup: func(t *testing.T, root string) {
			git(t, root, "config", "core.hooksPath", ".husky/_")
		}},
		"a folder outside git": {policy: stamping(), folder: true},
	} {
		for _, routed := range []bool{false, true} {
			t.Run(name+map[bool]string{true: ", routed"}[routed], func(t *testing.T) {
				root, stateDir := unboundRepo(t), t.TempDir()
				env := Env{Config: &config.Config{Policy: tc.policy}, StateDir: stateDir, Root: root, GitDir: filepath.Join(root, ".git")}
				if tc.folder {
					env.Root, env.GitDir = t.TempDir(), ""
				}
				if routed {
					env.Routing = &Routing{State: stampingState(t, tc.policy), ActiveAccount: testAccount}
				}
				if tc.install {
					install(t, stateDir, root)
				}
				if tc.setup != nil {
					tc.setup(t, root)
				}
				dir, err := termaproject.StoreDir(stateDir, env.Root, env.GitDir)
				if err != nil {
					t.Fatal(err)
				}
				if err := session.Open(dir).Touch(session.Session{ID: "s1", Tool: "claude-code"}, []string{"a.txt"}, time.Now()); err != nil {
					t.Fatal(err)
				}
				rows, err := workRows(env, time.Now())
				if err != nil {
					t.Fatal(err)
				}
				shown := false
				for _, r := range rows {
					shown = shown || r.Label == "Uncommitted"
				}
				if shown != tc.want {
					t.Fatalf("Uncommitted shown = %v, want %v: %v", shown, tc.want, rows)
				}
			})
		}
	}
}

func stampingState(t *testing.T, policy config.Policy) routing.State {
	t.Helper()
	policy.OrganizationID, policy.AuthURL = testOrgAcme, testAuthURL
	s := routing.State{Profile: config.DefaultProfile, Account: testAccount}
	if _, err := s.Select(routing.Project{OrganizationID: testOrgAcme, AuthURL: policy.AuthURL, ProjectID: "project_1", Policy: policy}); err != nil {
		t.Fatal(err)
	}
	return s
}
