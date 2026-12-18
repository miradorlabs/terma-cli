package hookmgr

import (
	"cmp"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"unicode"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/project"
)

func UserHookCommand(terma string) func(event string) string {
	q := shellQuote(terma)
	if !strings.ContainsAny(terma, `/\`) {
		return func(event string) string {
			return "command -v " + q + " >/dev/null 2>&1 && " + q + " hook --user " + event + " || true"
		}
	}
	return userHookCommand(q)
}

func userHookCommand(q string) func(event string) string {
	return func(event string) string {
		return "[ -x " + q + " ] && " + q + " hook --user " + event + " || true"
	}
}

var plainCommandPath = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[A-Za-z]:(\\[A-Za-z0-9._-]+)+$`)
})

const hookEnvParts = `((?:[A-Z_][A-Z0-9_]*='(?:[^']|'\\'')*' )*)`

var userHookParts = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^\[ -x ('(?:[^']|'\\'')+') \] && ` + hookEnvParts + `('(?:[^']|'\\'')+') hook --user ([a-z0-9-]+) \|\| true$`)
})

var bareHookParts = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^command -v ('(?:[^']|'\\'')+') >/dev/null 2>&1 && ` + hookEnvParts + `('(?:[^']|'\\'')+') hook --user ([a-z0-9-]+) \|\| true$`)
})

var shellWrapShape = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^sh -c ('(?:[^']|'\\'')+')$`)
})

func ShellWrap(command string) string {
	return "sh -c " + shellQuote(command)
}

var cmdWrapShape = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^if exist "([^"]+)" "([^"]+)" hook --user ([a-z0-9-]+) & exit 0$`)
})

func CmdWrap(command string) (string, bool) {
	terma, env, event, bare, ok := parseUserHook(command)
	if !ok || bare || len(env) > 0 || !shellSafe(terma) {
		return "", false
	}
	q := `"` + terma + `"`
	return "if exist " + q + " " + q + " hook --user " + event + " & exit 0", true
}

type hookWrap int

const (
	wrapNone hookWrap = iota
	wrapShell
	wrapCmd
)

func unwrapHook(command string) (string, hookWrap) {
	if m := shellWrapShape().FindStringSubmatch(command); m != nil {
		inner := strings.ReplaceAll(m[1][1:len(m[1])-1], `'\''`, "'")
		if ShellWrap(inner) == command {
			return inner, wrapShell
		}
	}
	if m := cmdWrapShape().FindStringSubmatch(command); m != nil && m[1] == m[2] {
		inner := UserHookCommand(m[1])(m[3])
		if wrapped, ok := CmdWrap(inner); ok && wrapped == command {
			return inner, wrapCmd
		}
	}
	return command, wrapNone
}

func parseUserHookCommand(command string) (bin, event string, bare, ok bool) {
	bin, _, event, bare, ok = parseUserHook(command)
	return bin, event, bare, ok
}

func parseUserHook(command string) (bin string, env map[string]string, event string, bare, ok bool) {
	command, _ = unwrapHook(command)
	m := userHookParts().FindStringSubmatch(command)
	if m == nil {
		m, bare = bareHookParts().FindStringSubmatch(command), true
	}
	if m == nil || m[1] != m[3] {
		return "", nil, "", false, false
	}
	env, ok = parseHookEnv(m[2])
	if !ok {
		return "", nil, "", false, false
	}
	bin = strings.ReplaceAll(m[1][1:len(m[1])-1], `'\''`, "'")
	if UserHookCommandIn(bin, env)(m[4]) != command {
		return "", nil, "", false, false
	}
	return bin, env, m[4], bare, true
}

func SystemCmd() string {
	return cmp.Or(os.Getenv("SystemRoot"), `C:\Windows`) + `\System32\cmd.exe`
}

func WindowsHookCommand(cmdPath, command string) (string, bool) {
	terma, env, event, bare, ok := parseUserHook(command)
	if !ok || bare || len(env) > 0 || !shellSafe(terma) || !plainCommandPath().MatchString(cmdPath) {
		return "", false
	}
	q := `"` + terma + `"`
	return cmdPath + " /d /c if exist " + q + " " + q + " hook --user " + event + " `& exit 0", true
}

func shellSafe(path string) bool {
	spaced := strings.Contains(path, " ")
	for _, r := range path {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r), strings.ContainsRune(` \:._-'~+#@[]{}`, r):
		case (r == '(' || r == ')') && spaced:
		default:
			return false
		}
	}
	return true
}

type Change struct {
	Path   string
	Before []byte
	After  []byte
	Mode   fs.FileMode
}

func (c Change) Action() string {
	switch {
	case c.Before == nil && c.After != nil:
		return "create"
	case c.After == nil:
		return "delete"
	default:
		return "modify"
	}
}

type Plan struct {
	Changes []Change
	Notes   []string
}

func (p Plan) Empty() bool { return len(p.Changes) == 0 }

func Validate(root string, p Plan) error {
	for _, c := range p.Changes {
		if err := project.CheckPath(root, filepath.FromSlash(c.Path)); err != nil {
			return err
		}
	}
	return nil
}

func Apply(root string, p Plan) error {
	if err := Validate(root, p); err != nil {
		return err
	}
	return apply(root, p, false)
}

func ApplyThroughLinks(root string, p Plan) error {
	for _, c := range p.Changes {
		if err := project.CheckEscape(filepath.FromSlash(c.Path)); err != nil {
			return err
		}
	}
	return apply(root, p, true)
}

func apply(root string, p Plan, throughLinks bool) error {
	for _, c := range p.Changes {
		origPath := filepath.Join(root, filepath.FromSlash(c.Path))
		path := origPath
		if throughLinks {
			resolved, linked, err := config.ResolveWritePath(path)
			if err != nil {
				return err
			}
			path = resolved
			if linked && c.After == nil {
				c.After = []byte("{}\n")
			}
		}
		if c.After == nil {
			if err := config.RemoveExternalFile(origPath); err != nil {
				return err
			}
			removeEmptyParents(root, filepath.Dir(path))
			continue
		}
		mode := c.Mode
		if mode == 0 {
			mode = 0o644
			if info, err := os.Stat(path); err == nil {
				mode = info.Mode().Perm()
			}
		}
		if err := config.WriteExternalFile(origPath, path, c.After, mode); err != nil {
			return err
		}
	}
	return nil
}

func removeEmptyParents(root, dir string) {
	root = filepath.Clean(root)
	for dir = filepath.Clean(dir); dir != root && strings.HasPrefix(dir, root); dir = filepath.Dir(dir) {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) > 0 {
			return
		}
		if os.Remove(dir) != nil {
			return
		}
	}
}

func ReadFile(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return data, nil
}
