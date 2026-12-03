package hookrun

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/project"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/session"
)

func TestARepositorysQueuesParkedByTerma03AreDroppedNotSent(t *testing.T) {
	stateDir := t.TempDir()
	repoA := namedRepo(t, "alpha", "git@github.com:orgA/alpha.git")
	rt := routedState(t, stateDir, testAccountA, []routing.Project{makeProject("orgA", "project-a", []string{"github.com/orgA/alpha"}, true)})
	env, _, _ := routedEnv(t, stateDir, repoA, testAccountA, rt)
	var awaited []string
	env.AwaitPush = func(p string) { awaited = append(awaited, p) }
	parking := session.Open(filepath.Join(repoA, ".git", project.GitStoreDir))
	if err := parking.Park(parkedEvents, []byte(`{"name":"terma.git.commit","time":"2026-11-20T00:00:00Z","account":"`+testAccountA+`","attrs":{"terma.team.id":"t"}}`+"\n")); err != nil {
		t.Fatal(err)
	}
	if err := parking.Park(parkedPushes, []byte(`{"id":"p-old","time":"2026-11-20T00:00:00Z","root":"`+repoA+`","git_dir":".git","refs":[{"local_ref":"refs/heads/main"}],"event":{"name":"terma.git.push","account":"`+testAccountA+`"}}`+"\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := env.Repo(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := hookruntest.Named(hookruntest.Spooled(t, env.Spool), "terma.git.commit"); len(got) != 0 {
		t.Errorf("queued %+v from a 0.3.x parked queue", got)
	}
	if len(awaited) != 0 {
		t.Errorf("awaited %v from a 0.3.x parked push", awaited)
	}
}
