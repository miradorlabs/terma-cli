package e2e

import (
	"cmp"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
)

type DesktopFacts struct {
	BinaryFacts
	App   AppFacts   `json:"app"`
	Agent AgentFacts `json:"agent"`
}

type AppFacts struct {
	Name      string   `json:"name"`
	BundleID  string   `json:"bundle_id"`
	Version   string   `json:"version"`
	Build     string   `json:"build,omitempty"`
	Download  string   `json:"download"`
	SizeBytes int64    `json:"size_bytes"`
	Signing   *Signing `json:"signing,omitempty"`
}

type AgentFacts struct {
	Harness  string `json:"harness"`
	Version  string `json:"version"`
	Path     string `json:"path"`
	Source   string `json:"source"`
	Download string `json:"download,omitempty"`
	Checksum string `json:"checksum,omitempty"`
	SDK      string `json:"sdk,omitempty"`
}

type Launch struct {
	Argv      []string          `json:"argv"`
	Env       []string          `json:"env"`
	EnvValues map[string]string `json:"env_values,omitempty"`
	Inherited int               `json:"inherited"`
	Parents   []string          `json:"parents,omitempty"`
}

func loginEnv() []string {
	env := []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "SHELL=" + loginShell()}
	for _, k := range []string{"HOME", "USER", "LOGNAME", "TMPDIR", "SSH_AUTH_SOCK", "__CF_USER_TEXT_ENCODING"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

func loginShell() string {
	out, err := exec.Command("dscl", ".", "-read", "/Users/"+os.Getenv("USER"), "UserShell").Output()
	if _, shell, ok := strings.Cut(strings.TrimSpace(string(out)), "UserShell: "); err == nil && ok && shell != "" {
		return shell
	}
	return "/bin/zsh"
}

func loginNote() string {
	shell := loginShell()
	home, _ := os.UserHomeDir()
	var rc []string
	for _, f := range []string{".bash_profile", ".bashrc", ".profile", ".zshrc", ".zprofile", ".zshenv", ".zlogin"} {
		if _, err := os.Stat(filepath.Join(home, f)); err == nil {
			rc = append(rc, f)
		}
	}
	if shell == "/bin/zsh" && len(rc) == 0 {
		return "The machine's user was a new Mac user: zsh, the macOS default, its login shell, and no shell startup files of its own."
	}
	return "The machine's user's login shell was " + shell + ", with its startup files (" + strings.Join(rc, ", ") + "): the app's agent took its environment from them."
}

func loginShellEnv() map[string]string {
	cmd := desktopCmd(loginShell(), "-l", "-c", "env")
	cmd.Env = loginEnv()
	out, _ := cmd.Output()
	env := map[string]string{}
	for line := range strings.Lines(string(out)) {
		if k, v, ok := strings.Cut(strings.TrimRight(line, "\n"), "="); ok {
			env[k] = v
		}
	}
	return env
}

var sessionEnv = map[string]bool{"HOME": true, "USER": true, "LOGNAME": true, "SHELL": true, "TMPDIR": true, "PATH": true,
	"SSH_AUTH_SOCK": true, "__CF_USER_TEXT_ENCODING": true, "XPC_FLAGS": true, "XPC_SERVICE_NAME": true, "LANG": true,
	"__CFBundleIdentifier": true, "COMMAND_MODE": true, "PWD": true, "OLDPWD": true, "SHLVL": true, "_": true,
	"MallocNanoZone": true, "LC_ALL": true, "LC_CTYPE": true, "TERM": true, "TERM_PROGRAM": true}

func machineNames(v string, places map[string]string, m machine) string {
	lits := slices.SortedFunc(maps.Keys(places), func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	for _, lit := range lits {
		if len(lit) > 1 {
			v = strings.ReplaceAll(v, lit, places[lit])
		}
	}
	for _, name := range []struct{ lit, with string }{{m.user, "<user>"}, {m.host, "<host>"}, {shortHost(m.host), "<host>"}} {
		if len(name.lit) >= 3 {
			v = regexp.MustCompile(`\b`+regexp.QuoteMeta(name.lit)+`\b`).ReplaceAllString(v, name.with)
		}
	}
	return MachinePaths(osVersionAttr.ReplaceAllString(v, "${1}<os-release>"))
}

func shortHost(host string) string {
	if short, _, ok := strings.Cut(host, "."); ok {
		return short
	}
	return ""
}

func desktopPlaces(app DesktopApp, home string) map[string]string {
	places := map[string]string{home: "<home>"}
	if app.Bundle != "" {
		places[app.Bundle] = "<app>"
		places[filepath.Dir(app.Bundle)] = "<app-dir>"
	}
	if wd, err := os.Getwd(); err == nil && filepath.Base(wd) == "e2e" && filepath.Base(filepath.Dir(wd)) == "test" {
		places[filepath.Dir(filepath.Dir(wd))] = "<checkout>"
	}
	delete(places, "")
	return places
}

var osVersionAttr = regexp.MustCompile(`((?:^|[,;\s])os\.version=)[0-9][0-9.]*`)

var runKey = regexp.MustCompile(`^[A-Za-z0-9+/]{40,}={0,2}$`)

func launchOf(pid, top int, places map[string]string) (Launch, error) {
	argv, env, err := procArgs(pid)
	if err != nil {
		return Launch{}, err
	}
	had := loginShellEnv()
	if _, appEnv, err := procArgs(top); err == nil {
		for _, kv := range appEnv {
			k, v, _ := strings.Cut(kv, "=")
			had[k] = v
		}
	}
	l := Launch{Argv: argv, EnvValues: map[string]string{}}
	m := machineOf()
	if chain := ancestry(pid, top); len(chain) > 1 {
		l.Parents = chain[1:]
	}
	for i, a := range l.Argv {
		if secretValueRE.MatchString(a) {
			l.Argv[i] = "<redacted>"
		}
	}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if was, ok := had[k]; ok && was == v || sessionEnv[k] && !ok {
			l.Inherited++
			continue
		}
		l.Env = append(l.Env, k)
		switch {
		case v != "" && (secretName(k) || secretValueRE.MatchString(v)):
			l.EnvValues[k] = "<redacted>"
		case pathList(v):
			l.EnvValues[k] = "<path>"
		case sessionEnv[k]:
			l.EnvValues[k] = "<session>"
		case runKey.MatchString(v):
			l.EnvValues[k] = "<key>"
		default:
			l.EnvValues[k] = machineNames(v, places, m)
		}
	}
	sort.Strings(l.Env)
	l.Env = slices.Compact(l.Env)
	return l, nil
}

func RecordLaunch(t *testing.T, b Binary, l Launch) {
	t.Helper()
	RecordProbe(t, b, "launch", l)
}
