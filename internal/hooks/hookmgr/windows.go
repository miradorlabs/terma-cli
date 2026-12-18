package hookmgr

import (
	"cmp"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
)

var plainCommandPath = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[A-Za-z]:(\\[A-Za-z0-9._-]+)+$`)
})

var cmdWrapShape = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^if exist "([^"]+)" "([^"]+)" hook --user ([a-z0-9-]+) & exit 0$`)
})

var windowsHookShape = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^([A-Za-z]:(?:\\[A-Za-z0-9._-]+)+) /d /c if exist "([^"]+)" "([^"]+)" hook --user ([a-z0-9-]+) ` + "`" + `& exit 0$`)
})

var cmdBareShape = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^((?:set [A-Z_][A-Z0-9_]*=[^&|<>^%!"\r\n]*& )*)if exist (\S+) (\S+) hook --user ([a-z0-9-]+) & exit 0$`)
})

var cmdSetLine = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`set ([A-Z_][A-Z0-9_]*)=([^&|<>^%!"\r\n]*)& `)
})

func SystemCmd() string {
	return cmp.Or(os.Getenv("SystemRoot"), `C:\Windows`) + `\System32\cmd.exe`
}

func CmdWrap(command string) (string, bool) {
	terma, env, event, bare, ok := parseUserHook(command)
	if !ok || bare || len(env) > 0 || !shellSafe(terma) {
		return "", false
	}
	q := `"` + terma + `"`
	return "if exist " + q + " " + q + " hook --user " + event + " & exit 0", true
}

func WindowsHookCommand(cmdPath, command string) (string, bool) {
	line, ok := CmdWrap(command)
	if !ok || !plainCommandPath().MatchString(cmdPath) {
		return "", false
	}
	return cmdPath + " /d /c " + strings.Replace(line, " & exit 0", " `& exit 0", 1), true
}

func CmdBareWrap(command string) (string, bool) {
	terma, env, event, bare, ok := parseUserHook(command)
	if !ok || bare || !cmdBare(terma, false) {
		return "", false
	}
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(env)) {
		if !cmdBare(env[k], true) {
			return "", false
		}
		b.WriteString("set " + k + "=" + env[k] + "& ")
	}
	return b.String() + "if exist " + terma + " " + terma + " hook --user " + event + " & exit 0", true
}

func cmdBare(s string, spaced bool) bool {
	return s != "" && !strings.ContainsAny(s, "\"&|<>^%!\r\n\t") && !strings.HasSuffix(s, " ") &&
		(spaced || !strings.ContainsAny(s, " ,;=()"))
}

func unwrapWindowsHook(command string) (string, hookWrap) {
	if m := cmdWrapShape().FindStringSubmatch(command); m != nil && m[1] == m[2] {
		inner := UserHookCommand(m[1])(m[3])
		if wrapped, ok := CmdWrap(inner); ok && wrapped == command {
			return inner, wrapCmd
		}
	}
	if m := windowsHookShape().FindStringSubmatch(command); m != nil && m[2] == m[3] {
		inner := UserHookCommand(m[2])(m[4])
		if wrapped, ok := WindowsHookCommand(m[1], inner); ok && wrapped == command {
			return inner, wrapWindows
		}
	}
	if m := cmdBareShape().FindStringSubmatch(command); m != nil && m[2] == m[3] {
		env := map[string]string{}
		for _, s := range cmdSetLine().FindAllStringSubmatch(m[1], -1) {
			env[s[1]] = s[2]
		}
		inner := UserHookCommandIn(m[2], env)(m[4])
		if wrapped, ok := CmdBareWrap(inner); ok && wrapped == command {
			return inner, wrapCmdBare
		}
	}
	return command, wrapNone
}

func windowsHookShell(command string) string {
	if m := windowsHookShape().FindStringSubmatch(command); m != nil {
		return m[1]
	}
	return ""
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
