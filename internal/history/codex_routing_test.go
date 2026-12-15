package history

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/routing"
)

func codexRoutingEnv(t *testing.T) *confEnv {
	t.Helper()
	_, sources := historySources(t)
	for _, src := range sources {
		if src.SourceSystem() == "codex" {
			return newConfEnv(t, src, codexConformanceDriver())
		}
	}
	t.Fatal("missing Codex source")
	return nil
}

func TestCodexHistoricalOriginFollowsCheckout(t *testing.T) {
	e := codexRoutingEnv(t)
	src, docs := filepath.Join(e.repoA, "src"), filepath.Join(e.repoA, "docs")
	for _, dir := range []string{src, docs} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	nested := e.gitRepo(filepath.Join("repo-a", "independent"), confRemoteA)
	var allowed, excluded []string
	for i, pair := range [][2]string{{e.repoA, src}, {src, e.repoA}, {src, docs}, {e.repoA, nested}, {e.repoC, e.repoA}} {
		id := confUUID("codex", "move", i+1)
		marker := "prompt-" + id
		if pair[1] == nested || pair[0] == e.repoC {
			allowed = append(allowed, marker)
		} else {
			excluded = append(excluded, id)
		}
		newCodexConfRollout(e).add("session_meta", map[string]any{"id": id, "cwd": pair[0], "git": map[string]string{"repository_url": confRemoteC}}).
			turn("turn", pair[1]).user(marker).write(e, id)
	}
	srv, received := captureServer(t)
	opts := uploadOpts(e.stateDir, twoOrgState(e.now, false), srv, e.now, e.src)
	opts.ConsentFor, opts.Filter = selectedAgents("codex"), confFilter()
	opts.Holdings = holdingsFunc(func(_ context.Context, _ routing.Project, ids []string) (HeldSet, error) {
		for _, id := range ids {
			if slices.Contains(excluded, id) {
				t.Errorf("lookup for excluded session %s", id)
			}
		}
		return NewHeldSet(), nil
	})
	sum, err := Upload(t.Context(), opts)
	if err != nil || sum.SentSessions != 2 {
		t.Fatalf("checkout moves: %+v err=%v", sum, err)
	}
	checkSent(t, received()["project-a"], allowed, excluded)
}

func TestCodexRechecksRestoredAliasBeforeHoldings(t *testing.T) {
	e := codexRoutingEnv(t)
	alias := filepath.Join(e.home, "alias")
	id := confUUID("codex", "alias", 1)
	newCodexConfRollout(e).add("session_meta", map[string]any{"id": id, "cwd": e.repoA, "git": map[string]string{"repository_url": confRemoteC}}).
		turn("turn", alias).user("PRIVATE_ALIAS").write(e, id)
	srv, received := captureServer(t)
	opts := uploadOpts(e.stateDir, twoOrgState(e.now, false), srv, e.now, e.src)
	opts.ConsentFor, opts.Filter = selectedAgents("codex"), confFilter()
	opts.Holdings = holdingsFunc(func(_ context.Context, _ routing.Project, ids []string) (HeldSet, error) {
		t.Errorf("lookup exposed excluded session %v", ids)
		held := NewHeldSet()
		held.Add("codex", id)
		return held, nil
	})
	for _, phase := range []string{"absent", "restored", "warm"} {
		if phase == "restored" && !e.symlink(e.repoA, alias) {
			t.Skip("symlinks unavailable")
		}
		sum, err := Upload(t.Context(), opts)
		if err != nil || sum.SentSessions != 0 || sum.SkippedSessions[SkipAlreadyHeld] != 0 || len(received()) != 0 {
			t.Fatalf("%s: %+v err=%v", phase, sum, err)
		}
	}
}
