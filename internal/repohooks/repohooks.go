package repohooks

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/project"
)

var names = []string{"prepare-commit-msg", commitMsg, "post-commit", prePush}

const (
	commitMsg = "commit-msg"
	prePush   = "pre-push"
)

const draftFile = "commit-draft"

func DraftPath(gitDir string) string {
	return filepath.Join(gitDir, project.GitStoreDir, draftFile)
}

const preTermaSuffix = ".pre-terma"

const hooksDir = "hooks"

const templateVersion = 2

const marker = "# terma-hook v"

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

var replayState = []string{"CHERRY_PICK_HEAD", "rebase-merge", "rebase-apply", "sequencer"}

func script(hook, terma string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "#!/bin/sh\n%s%d: chains to %s%s. Written by terma.\n",
		marker, templateVersion, hook, preTermaSuffix)
	b.WriteString("d=\"${0%/*}\"\n[ \"$d\" = \"$0\" ] && d=.\n")
	fmt.Fprintf(&b, "prev=\"$d/%s%s\"\n", hook, preTermaSuffix)
	if hook == prePush {
		b.WriteString(prePushBody(terma))
		return b.String()
	}
	if hook == commitMsg {
		fmt.Fprintf(&b, "[ -n \"$PRE_COMMIT_RUNNING_LEGACY\" ] && grep -q '%s' \"$prev\" 2>/dev/null && prev=\n", preCommitHeader)
	}
	b.WriteString("if [ -x \"$prev\" ]; then \"$prev\" \"$@\" || exit $?; fi\n")
	b.WriteString("g=\"${GIT_DIR:-.git}\"\n")
	b.WriteString("if [ ! -d \"$g\" ]; then IFS= read -r line < \"$g\" 2>/dev/null && g=\"${line#gitdir: }\"; fi\n")
	fmt.Fprintf(&b, "for s in %s; do\n  [ -e \"$g/$s\" ] && exit 0\ndone\n", strings.Join(replayState, " "))
	if hook == commitMsg {
		fmt.Fprintf(&b, "[ -e \"$g/%s/%s\" ] || exit 0\n", project.GitStoreDir, draftFile)
	}
	fmt.Fprintf(&b, "[ -x %[1]s ] && %[1]s hook %[2]s \"$@\" || true\nexit 0\n", shellQuote(terma), hook)
	return b.String()
}

func prePushBody(terma string) string {
	return `t=$(mktemp "${TMPDIR:-/tmp}/terma-pre-push.XXXXXX" 2>/dev/null) || t=
if [ -z "$t" ]; then
  if [ -x "$prev" ]; then exec "$prev" "$@"; fi
  exit 0
fi
if ! cat > "$t"; then
  rm -f "$t"
  if [ -x "$prev" ]; then echo "terma: could not pass git's input to $prev" >&2; exit 1; fi
  exit 0
fi
if [ -x "$prev" ]; then "$prev" "$@" < "$t" || { s=$?; rm -f "$t"; exit $s; }; fi
` + fmt.Sprintf("[ -x %[1]s ] && %[1]s hook %[2]s \"$@\" < \"$t\" || true\n", shellQuote(terma), prePush) + `rm -f "$t"
exit 0
`
}

const maxOurScript = 4 << 10

func isOurs(data []byte) bool {
	if len(data) > maxOurScript {
		return false
	}
	lines := strings.SplitN(string(data), "\n", 3)
	return len(lines) > 1 && strings.HasPrefix(lines[1], marker)
}

func found(path string) (data []byte, present bool, err error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		_, err = os.Lstat(path)
		return nil, err == nil, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = f.Close() }()
	data, err = io.ReadAll(io.LimitReader(f, maxOurScript+1))
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}

func hooksDirFor(gitDir string) (dir, common string, err error) {
	common, err = filepath.Abs(gitx.CommonDirFS(gitDir))
	if err != nil {
		return "", "", err
	}
	if resolved, err := filepath.EvalSymlinks(common); err == nil {
		common = resolved
	}
	return filepath.Join(common, hooksDir), common, nil
}

func ownedNames(gitDir string) []string {
	dir, common, err := hooksDirFor(gitDir)
	if err != nil {
		return names
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return names
	}
	if rel, err := filepath.Rel(common, resolved); err == nil && filepath.IsLocal(rel) {
		return names
	}
	return slices.DeleteFunc(slices.Clone(names), func(name string) bool { return name == commitMsg })
}

var ErrTaken = errors.New("another tool's hook has replaced terma's, and the hook terma set aside is still there")

func Install(stateDir, terma, gitDir string) (changed bool, err error) {
	if current(gitDir, terma) {
		return false, nil
	}
	dir, _, err := hooksDirFor(gitDir)
	if err != nil {
		return false, err
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	err = flock.Locked(lockPath(stateDir, dir), lockWait, func() error {
		changed, err = install(terma, gitDir)
		return err
	})
	return changed, err
}

func current(gitDir, terma string) bool {
	dir, hooks, ok := states(gitDir)
	if !ok {
		return false
	}
	for _, name := range ownedNames(gitDir) {
		path := filepath.Join(dir, name)
		switch h := hooks[name]; h.state {
		case hookOurs:
		case hookViaTool:
			path = h.copy
		default:
			return false
		}
		there, present, err := found(path)
		if err != nil || !present || !bytes.Equal(there, []byte(script(name, terma))) || !gitRuns(name, path) {
			return false
		}
	}
	return true
}

func gitRuns(name, path string) bool {
	if name != commitMsg || runtime.GOOS == "windows" {
		return true
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode()&0o111 != 0
}

func lockPath(stateDir, dir string) string {
	return filepath.Join(stateDir, "repo-hooks-install", fmt.Sprintf("%x", sha256.Sum256([]byte(dir))))
}

const lockWait = 2 * time.Second

func install(terma, gitDir string) (changed bool, err error) {
	dir, _, err := hooksDirFor(gitDir)
	if err != nil {
		return false, err
	}
	if Taken(gitDir) {
		return false, ErrTaken
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, err
	}
	for _, name := range ownedNames(gitDir) {
		wrote, err := installOne(dir, name, terma)
		changed = changed || wrote
		if err != nil {
			return changed, err
		}
	}
	return changed, nil
}

func installOne(dir, name, terma string) (bool, error) {
	path := filepath.Join(dir, name)
	want := []byte(script(name, terma))
	h, err := stateOf(dir, name)
	if err != nil {
		return false, err
	}
	switch h.state {
	case hookViaTool:
		if there, _, err := found(h.copy); err == nil && bytes.Equal(there, want) && gitRuns(name, h.copy) {
			return false, nil
		}
		return true, config.WriteFileAtomic(h.copy, want, 0o755)
	case hookOurs:
		if there, _, err := found(path); err == nil && bytes.Equal(there, want) && gitRuns(name, path) {
			return false, nil
		}
	case hookTaken:
		return false, ErrTaken
	case hookOther, hookLooped:
		if err := removeOurCopies(dir, name); err != nil {
			return false, err
		}
		if err := config.Rename(path, path+preTermaSuffix); err != nil {
			return false, err
		}
	}
	return true, config.WriteFileAtomic(path, want, 0o755)
}

func Taken(gitDir string) bool {
	_, hooks, ok := states(gitDir)
	if !ok {
		return false
	}
	for _, h := range hooks {
		if h.state == hookTaken {
			return true
		}
	}
	return false
}

func sameBytes(a, b string) bool {
	ia, errA := os.Stat(a)
	ib, errB := os.Stat(b)
	if errA != nil || errB != nil || ia.Size() != ib.Size() {
		return false
	}
	da, errA := os.ReadFile(a)
	db, errB := os.ReadFile(b)
	return errA == nil && errB == nil && bytes.Equal(da, db)
}

func removeOurCopies(dir, name string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		n := e.Name()
		if !strings.HasPrefix(n, name+".") || n == name+preTermaSuffix || e.IsDir() {
			continue
		}
		if data, present, err := found(filepath.Join(dir, n)); err == nil && present && isOurs(data) {
			if err := config.Remove(filepath.Join(dir, n)); err != nil {
				return err
			}
		}
	}
	return nil
}

func Installed(gitDir string) (installed, chained bool) {
	dir, hooks, ok := states(gitDir)
	if !ok {
		return false, false
	}
	for _, name := range names {
		switch hooks[name].state {
		case hookViaTool:
			chained = true
		case hookOurs:
			if _, err := os.Lstat(filepath.Join(dir, name+preTermaSuffix)); err == nil {
				chained = true
			}
		case hookAbsent, hookOther:
			if name != commitMsg {
				return false, false
			}
		default:
			return false, false
		}
	}
	return true, chained
}

func StampsAfterEditor(gitDir string) bool {
	dir, _, err := hooksDirFor(gitDir)
	if err != nil {
		return false
	}
	h, err := stateOf(dir, commitMsg)
	if err != nil || !gitRuns(commitMsg, filepath.Join(dir, commitMsg)) || OwnHooksPath(gitDir) {
		return false
	}
	return h.state == hookOurs || h.state == hookViaTool && gitRuns(commitMsg, h.copy)
}
