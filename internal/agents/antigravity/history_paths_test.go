package antigravity

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func historyPathsFor(pol config.Policy, workspaces ...antigravityWorkspace) *antigravityPaths {
	routes := policyRoutes(pol)
	return newAntigravityHistoryPaths(func(origin string, outsideGit bool) bool { return routes("", "", origin, outsideGit) }, workspaces)
}

func TestAntigravityHistoryPathOwner(t *testing.T) {
	g := newPathRig(t)
	link := filepath.Join(g.collected, "into-excluded")
	if err := os.Symlink(g.excluded, link); err != nil {
		t.Skip("no symlinks here")
	}
	worktrees := filepath.Join(g.none, "worktrees")
	if err := os.MkdirAll(worktrees, 0o755); err != nil {
		t.Fatal(err)
	}
	deleted := filepath.Join(worktrees, "t3-gone")
	collectedURL := "https://github.com/acme/" + filepath.Base(g.collected) + ".git"
	underExcluded := filepath.Join(g.excluded, "gone")
	pol := g.pol
	recorded := []antigravityWorkspace{
		{folder: filepath.Join(deleted, "sub"), gitRoot: deleted, repoURL: collectedURL},
		{folder: underExcluded, gitRoot: underExcluded, repoURL: collectedURL},
	}
	for _, tc := range []struct {
		name, cwd, path string
		folder          bool
		want            antigravityOwner
	}{
		{"an existing file in the checkout", "", filepath.Join(g.collected, "file.txt"), false, ownerCollected},
		{"a sibling through ..", g.sub, "../file.txt", false, ownerCollected},
		{"an existing excluded checkout", "", filepath.Join(g.excluded, "file.txt"), false, ownerExcluded},
		{"a deleted file in the checkout", "", filepath.Join(g.collected, "gone.txt"), false, ownerCollected},
		{"a deleted file outside git", "", filepath.Join(g.none, "gone.txt"), false, ownerUnresolved},
		{"a deleted checkout outside git", "", filepath.Join(g.none, "orgB", "t3-xyz"), true, ownerUnresolved},
		{"a removed nested clone's file", "", filepath.Join(g.collected, "vendor", "teamB", "file.go"), false, ownerUnresolved},
		{"a removed nested clone listed", "", filepath.Join(g.collected, "vendor", "teamB"), true, ownerUnresolved},
		{"a deleted folder under a link into another checkout", "", filepath.Join(link, "deleted-subdir", "file.go"), false, ownerUnresolved},
		{"an existing nested clone's new folder", "", filepath.Join(g.nested, "new", "sub"), true, ownerUnresolved},
		{"the deleted worktree's root", "", deleted, true, ownerCollected},
		{"the deleted worktree's root with a slash", "", deleted + string(filepath.Separator), true, ownerCollected},
		{"the deleted worktree's root as .", deleted, ".", true, ownerCollected},
		{"a file in the deleted worktree", deleted, "./src/main.go", false, ownerCollected},
		{"a deleted worktree climbing out", deleted, "../other/x.go", false, ownerUnresolved},
		{"a deleted root inside an excluded checkout", "", filepath.Join(underExcluded, "x.go"), false, ownerUnresolved},
		{"a home path", "", "~/x", false, ownerUnresolved},
		{"a relative path without a cwd", "", "x.go", false, ownerUnresolved},
	} {
		if got := historyPathsFor(pol, recorded...).historyOwner(tc.cwd, tc.path, tc.folder); got != tc.want {
			t.Errorf("%s: owner = %v, want %v", tc.name, got, tc.want)
		}
	}
	unlisted := historyPathsFor(hookruntest.Admitting(g.other), recorded...)
	if got := unlisted.historyOwner("", filepath.Join(deleted, "x.go"), false); got == ownerCollected {
		t.Error("a deleted worktree whose recorded origin routes elsewhere was collected")
	}
}

func TestAntigravityHistoryWorkspacesCollected(t *testing.T) {
	g := newPathRig(t)
	link := filepath.Join(g.none, "into-excluded")
	if err := os.Symlink(g.excluded, link); err != nil {
		t.Skip("no symlinks here")
	}
	gone := filepath.Join(g.none, "gone")
	dangling := filepath.Join(g.none, "dangling")
	if err := os.Symlink(filepath.Join(g.none, "removed-target"), dangling); err != nil {
		t.Fatal(err)
	}
	collectedURL := "https://github.com/acme/" + filepath.Base(g.collected) + ".git"
	file := filepath.Join(g.none, "file.txt")
	global := config.Policy{Mode: config.ModeGlobal}
	for _, tc := range []struct {
		name string
		pol  config.Policy
		ws   []antigravityWorkspace
		want bool
	}{
		{"the collected checkout", g.pol, []antigravityWorkspace{{folder: g.collected}}, true},
		{"a link into an excluded checkout", g.pol, []antigravityWorkspace{{folder: link}}, false},
		{"a folder outside git, not global", g.pol, []antigravityWorkspace{{folder: g.none}}, false},
		{"a folder outside git, global", global, []antigravityWorkspace{{folder: g.none}}, true},
		{"a deleted workspace with a collected origin", g.pol, []antigravityWorkspace{{folder: gone, repoURL: collectedURL}}, true},
		{"a deleted workspace without an origin", global, []antigravityWorkspace{{folder: gone}}, false},
		{"a deleted workspace with a local origin", global, []antigravityWorkspace{{folder: gone, repoURL: "file:///srv/repo.git"}}, false},
		{"a file, not a folder", global, []antigravityWorkspace{{folder: file}}, false},
		{"one good and one excluded", g.pol, []antigravityWorkspace{{folder: g.collected}, {folder: g.excluded}}, false},
		{"none", g.pol, nil, false},
		{"a dangling link with a collected origin", g.pol, []antigravityWorkspace{{folder: dangling, repoURL: collectedURL}}, false},
		{"a deleted workspace inside an excluded checkout", g.pol, []antigravityWorkspace{{folder: filepath.Join(g.excluded, "gone"), repoURL: collectedURL}}, false},
	} {
		if got := historyPathsFor(tc.pol).historyWorkspacesCollected(tc.ws); got != tc.want {
			t.Errorf("%s: collected = %v, want %v", tc.name, got, tc.want)
		}
	}
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		locked := filepath.Join(g.none, "locked")
		if err := os.MkdirAll(filepath.Join(locked, "inner"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(locked, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
		if historyPathsFor(global).historyWorkspacesCollected([]antigravityWorkspace{{folder: filepath.Join(locked, "inner"), repoURL: collectedURL}}) {
			t.Error("an unreadable workspace counted as collected")
		}
	}
}

func TestAntigravityHistoryLinksAChildOnlyToAPresentCollectedParent(t *testing.T) {
	for _, tc := range []struct {
		name            string
		present         bool
		parentElsewhere bool
		want            bool
	}{
		{"present and collected", true, false, true},
		{"not yet uploaded", false, false, false},
		{"collected by another team", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, root, opts := collectedRig(t)
			parentWS := repoWorkspace(root)
			if tc.parentElsewhere {
				parentWS = repoWorkspace(hookruntest.InitRepo(t))
			}
			g.fixture(histA, "transcript_subagent_parent.jsonl")
			g.fixture(histB, "transcript_subagent_child.jsonl")
			g.summary(histA, antigravitySummary{workspaces: []antigravityWorkspace{parentWS}})
			g.summary(histB, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(root)}, parentID: histA, agentName: "research"})
			asked := ""
			opts.ParentPresent = func(id string) bool { asked = id; return tc.present }
			child, _ := g.read(histB, opts)
			start := named(child, semconv.TermaSessionStartEvent)[0]
			if got := start.str(semconv.TermaSessionParentIDKey) == histA; got != tc.want {
				t.Errorf("linked = %v, want %v", got, tc.want)
			}
			if tc.want && start.str(semconv.GenAIAgentNameKey) != "research" {
				t.Errorf("agent name = %q", start.str(semconv.GenAIAgentNameKey))
			}
			if asked != histA {
				t.Errorf("asked about %q", asked)
			}
			parent, _ := g.read(histA, agents.HistoryReadOptions{IncludeSupplemental: true, RoutesWith: opts.RoutesWith, ParentPresent: opts.ParentPresent})
			if starts := named(parent, semconv.TermaSessionStartEvent); len(starts) != 1 || starts[0].str(semconv.SessionIDKey) != histA {
				t.Errorf("the parent replay started %d sessions", len(starts))
			}
		})
	}
}
