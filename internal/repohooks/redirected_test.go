package repohooks

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestACommitMsgHookIsNotAddedWhereTheHooksFolderIsRedirected(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need a privilege on Windows")
	}
	root := t.TempDir()
	gitDir, tracked := filepath.Join(root, ".git"), filepath.Join(root, ".githooks")
	for _, dir := range []string{gitDir, tracked} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join("..", ".githooks"), filepath.Join(gitDir, "hooks")); err != nil {
		t.Fatal(err)
	}
	const theirs = "#!/bin/sh\nexit 0\n"
	writeExec(t, filepath.Join(tracked, commitMsg), theirs)
	state := t.TempDir()
	if changed, err := Install(state, "/bin/terma", gitDir); err != nil || !changed {
		t.Fatalf("install: changed=%v err=%v", changed, err)
	}
	if got := readFile(t, filepath.Join(tracked, commitMsg)); got != theirs {
		t.Errorf("the tracked commit-msg is now %q", got)
	}
	if _, err := os.Lstat(filepath.Join(tracked, commitMsg+preTermaSuffix)); err == nil {
		t.Error("the tracked commit-msg was set aside")
	}
	if changed, err := Install(state, "/bin/terma", gitDir); err != nil || changed {
		t.Errorf("a second install: changed=%v err=%v", changed, err)
	}
	if installed, _ := Installed(gitDir); !installed {
		t.Error("the hooks do not count as installed")
	}
	if StampsAfterEditor(gitDir) {
		t.Error("editor commits are left to a hook that is not there")
	}
}

func TestTheHooksOfTheLastReleaseAreCurrent(t *testing.T) {
	const released = `#!/bin/sh
# terma-hook v2: chains to HOOK.pre-terma. Written by terma.
d="${0%/*}"
[ "$d" = "$0" ] && d=.
prev="$d/HOOK.pre-terma"
if [ -x "$prev" ]; then "$prev" "$@" || exit $?; fi
g="${GIT_DIR:-.git}"
if [ ! -d "$g" ]; then IFS= read -r line < "$g" 2>/dev/null && g="${line#gitdir: }"; fi
for s in CHERRY_PICK_HEAD rebase-merge rebase-apply sequencer; do
  [ -e "$g/$s" ] && exit 0
done
[ -x '/bin/terma' ] && '/bin/terma' hook HOOK "$@" || true
exit 0
`
	for _, hook := range []string{"prepare-commit-msg", "post-commit"} {
		if got := script(hook, "/bin/terma"); got != strings.ReplaceAll(released, "HOOK", hook) {
			t.Errorf("an upgrade rewrites %s, which a repository may track:\n%s", hook, got)
		}
	}
}
