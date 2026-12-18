package history

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

func TestHistoryCommitCheckout(t *testing.T) {
	root := hookruntest.InitRepo(t)
	target := commitTarget(t, root)
	commitGit(t, root, "init", "-q", "nested")
	foreign := hookruntest.InitRepo(t)
	hookruntest.WriteFile(t, foreign, "sub/f", "a")
	hookruntest.WriteFile(t, foreign, "note.txt", "b")
	hookruntest.WriteFile(t, root, "local/kept", "c")
	cases := []string{"nested/note.txt"}
	if os.Symlink(filepath.Join(foreign, "sub"), filepath.Join(root, "link")) == nil {
		cases = append(cases, "link/../note.txt", root+"/link/../note.txt", "link/f")
	}
	if os.Symlink(filepath.Join(foreign, "note.txt"), filepath.Join(root, "outside")) == nil {
		cases = append(cases, "outside")
	}
	for _, path := range cases {
		b := commitSession{timedOut: &sync.Map{}}
		seg := agents.HistorySegment{Cwd: root, Git: []agents.HistoryGit{{Tool: "codex", At: time.Now(), Edits: []string{path, "local/deleted"}}}}
		b.enrich(t.Context(), &seg, target, time.Time{})
		if edits := b.edits[target.Checkout.Root]; len(edits) != 1 || b.pending != 1 || edits["local/deleted"].Tool != "codex" {
			t.Errorf("%q: expected only local deletion, got %v", path, b.edits)
		}
	}
}

func TestHistoryCommitObjectStore(t *testing.T) {
	root := hookruntest.InitRepo(t)
	hookruntest.WriteFile(t, root, "file", "Gold\n")
	commitGit(t, root, "add", "file")
	commitGit(t, root, "write-tree")
	const raw = "tree 18dd6ec86a561855e8c60838731af336d1c6bc07\nauthor A <a@example.test> 1000000000 +0000\ncommitter A <a@example.test> 1000000000 +0000\n\n24794\n"
	hookruntest.WriteFile(t, root, "candidate", raw)
	sha := commitGit(t, root, "hash-object", "-w", "-t", "commit", "candidate")
	dir := filepath.Join(root, ".git")
	if _, ok := gitx.HistoryCommit(t.Context(), root, dir, sha[:7]); !ok {
		t.Fatal("missing fixture")
	}
	t.Run("alternates", func(t *testing.T) {
		other := hookruntest.InitRepo(t)
		hookruntest.WriteFile(t, other, ".git/objects/info/alternates", filepath.ToSlash(filepath.Join(dir, "objects"))+"\n")
		if got := commitGit(t, other, "rev-parse", "--disambiguate="+sha[:7]); got != sha {
			t.Fatal("fixture not borrowed")
		}
		if _, ok := gitx.HistoryCommit(t.Context(), other, filepath.Join(other, ".git"), sha[:7]); ok {
			t.Fatal("borrowed commit")
		}
	})
	t.Run("ownership", func(t *testing.T) {
		t.Setenv("GIT_TEST_ASSUME_DIFFERENT_OWNER", "1")
		t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
		t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
		if _, ok := gitx.HistoryCommit(t.Context(), root, dir, sha[:7]); ok {
			t.Fatal("accepted untrusted checkout")
		}
	})
	t.Run("mismatched git dir", func(t *testing.T) {
		if _, ok := gitx.HistoryCommit(t.Context(), hookruntest.InitRepo(t), dir, sha[:7]); ok {
			t.Fatal("used a different git dir")
		}
	})
	t.Run("blob collision", func(t *testing.T) {
		hookruntest.WriteFile(t, root, "blob", "3142\n")
		blob := commitGit(t, root, "hash-object", "-w", "blob")
		if sha[:7] != blob[:7] {
			t.Fatal("bad collision fixture")
		}
		if c, ok := gitx.HistoryCommit(t.Context(), root, dir, sha[:7]); !ok || c.SHA != sha {
			t.Fatal("lost unique commit")
		}
	})
}

func TestHistoryCommitOwnershipLifetime(t *testing.T) {
	root := hookruntest.InitRepo(t)
	target := commitTarget(t, root)
	hookruntest.WriteFile(t, root, "note", "Gold\n")
	commitGit(t, root, "add", "note")
	out := commitGit(t, root, "commit", "-m", "Bird")
	at := time.Now()
	for _, tc := range []struct{ name, cmd, output string }{
		{"quiet", "git commit -qm first", ""},
		{"hook", "git commit", "hook\n" + out},
		{"unsupported", "git commit | cat", out},
		{"missing", "git commit", strings.Replace(out, "Bird", "Earlier", 1)},
		{"future", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			edit := agents.HistoryGit{Tool: "codex", At: at, Edits: []string{"note", "other"}}
			call := agents.HistoryGit{Tool: "codex", At: at, Command: "git commit -am Bird", Output: out}
			if tc.cmd == "" {
				edit.At = at.Add(time.Minute)
			}
			b := commitSession{timedOut: &sync.Map{}}
			seg := agents.HistorySegment{Cwd: root, SessionID: "s", Git: []agents.HistoryGit{edit}}
			if tc.cmd != "" {
				seg.Git = append(seg.Git, agents.HistoryGit{Tool: "codex", At: at, Command: tc.cmd, Output: tc.output})
			}
			b.enrich(t.Context(), &seg, target, time.Time{})
			if tc.cmd != "" && len(b.edits) != 0 {
				t.Error("unverified commit kept edits")
			}
			seg.Git = []agents.HistoryGit{call}
			b.enrich(t.Context(), &seg, target, time.Time{})
			if seg.SupplementalLogs != nil {
				t.Error("credited unowned commit")
			}
		})
	}
}

func TestHistoryCommitShellForms(t *testing.T) {
	for _, tc := range []struct {
		cmd string
		all bool
	}{
		{"git add f && git commit -m x && git status", false},
		{"git commit -m x && git push", false},
		{"git add a && git add b && git commit -m x", false},
		{"cd /work/repo && git commit -m x", false},
		{"git commit -m x 2>&1", false},
		{"git -c user.name=x commit -m x", false},
		{"git -C \"/work/repo\" commit", false},
		{"git -C '/work/repo/' commit", false},
		{"git -C /work/repo/ commit", false},
		{"git add f; git commit -m x; git diff && git log; git show", false},
		{"git commit -qam x", true},
		{"git commit -am'Attached swift'", true},
		{"git commit -am\"Bird\"", true},
		{"git commit -m \"-a\"", false},
		{"git commit -m x -a", true},
		{"git commit --amend --all -m x", true},
		{"git commit --amend -m data", false},
		{"git commit -mdata", false},
		{"git commit -m x -- -a", false},
	} {
		if all, ok := commitCommand(tc.cmd, "/work/repo", "/work/repo/sub"); !ok || all != tc.all {
			t.Errorf("%q got stageAll=%t ok=%t", tc.cmd, all, ok)
		}
	}
	for _, cmd := range []string{"git commit -m x | tail -5", "git add x || git commit", "git commit; git add a", "git commit; git commit", "git commit >f", "git commit 1>&2", "git commit 2>&3", "git -C \"$dir\" commit", "git -C /work/repo/dir/.. commit", "git -c foo commit", "cd /work/repo; git commit", "git status && git commit", "git commit && echo yes", "git -C /work/repo -C /other commit"} {
		if _, ok := commitCommand(cmd, "/work/repo", "/work/repo/sub"); ok {
			t.Errorf("accepted %q", cmd)
		}
	}
}

func TestHistoryCommitOutput(t *testing.T) {
	const counts = " 1 file changed, 1 insertion(+)"
	for _, tc := range []struct{ title, info, branch string }{
		{"main", " Author: A <a@example.test>\n", "main"},
		{"main", " Committer: B <b@example.test>\n", "main"},
		{"main", " Author: A <a@example.test>\n Date: Wed Dec 2 13:00:01 2026 +0000\n Committer: B <b@example.test>\n", "main"},
		{"detached HEAD", "", ""},
		{"topic", "", "topic"},
	} {
		out := "[" + tc.title + " 123abcd] Bird\n" + tc.info + counts + "\n"
		if tc.title == "topic" {
			out = strings.ReplaceAll(out, "\n", "\r\n")
		}
		s, ok := parseCommit("git commit", out, "/r", "/r")
		if !ok || s.branch != tc.branch || s.title != "Bird" {
			t.Errorf("rejected %q", out)
		}
	}
}
