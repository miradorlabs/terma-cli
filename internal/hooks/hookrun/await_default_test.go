package hookrun

import (
	"context"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func TestOnlyAMissingDefaultMakesHooksSpoolEventsAwaitingIt(t *testing.T) {
	repoA := namedRepo(t, "alpha", "git@github.com:orgA/alpha.git")
	repoUn := namedRepo(t, "uncollected", "git@github.com:other/uncollected.git")
	ctx := context.Background()

	repoModeDefault := makeTeam("orgP", "team-default", []string{"github.com/me/terma"}, false)
	repoModeDefault.Personal = true
	stateDir := t.TempDir()
	rt := routedState(t, stateDir, testAccountA, []routing.Team{makeTeam("orgA", "team-a", []string{"github.com/orgA/alpha"}, true), repoModeDefault})
	env, _, _ := routedEnv(t, stateDir, repoA, testAccountA, rt)
	turns := env.Turns(ctx)
	if turns.Admits(repoUn) {
		t.Fatal("with a repo-mode default selected, hooks captured work in a repository nothing lists")
	}
	rA, _ := env.Repo(ctx)
	if ev := turns.Routed(rA, repoUn, spool.Event{SessionID: "s"}); ev.AwaitState != "" {
		t.Fatalf("event = %+v; with a default selected nothing awaits one", ev)
	}

	missingDir := t.TempDir()
	missing := routedState(t, missingDir, testAccountA, []routing.Team{makeTeam("orgA", "team-a", []string{"github.com/orgA/alpha"}, true)})
	env, _, _ = routedEnv(t, missingDir, repoA, testAccountA, missing)
	turns = env.Turns(ctx)
	if !turns.Admits(repoUn) {
		t.Fatal("with no default selected, hooks dropped work that should wait for it")
	}
}
