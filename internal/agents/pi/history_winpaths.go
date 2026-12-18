package pi

import (
	"net/url"
	"path"
	"strings"
)

func isASCIILetter(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}

func winDrivePath(p string) bool {
	return len(p) >= 3 && isASCIILetter(p[0]) && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

func winShellPath(p string) string {
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.Contains(p, `\`) {
		return p
	}
	rest, ok := strings.CutPrefix(p[1:], "mnt/")
	if !ok {
		rest, _ = strings.CutPrefix(rest, "cygdrive/")
	}
	if rest == "" || !isASCIILetter(rest[0]) || (len(rest) > 1 && rest[1] != '/') {
		return p
	}
	return strings.ToUpper(rest[:1]) + `:\` + strings.ReplaceAll(strings.TrimPrefix(rest[1:], "/"), "/", `\`)
}

func normalizeWinPiPath(p, home string, piTool bool) (string, bool) {
	s := p
	if piTool {
		s = piToolPath(s)
	}
	s = winShellPath(s)
	switch {
	case s == "~":
		return home, winDrivePath(home)
	case strings.HasPrefix(s, "~/") || strings.HasPrefix(s, `~\`):
		return home + `\` + s[2:], winDrivePath(home)
	case strings.HasPrefix(s, "file://"):
		return winFileURLPath(s)
	}
	return s, true
}

func winFileURLPath(s string) (string, bool) {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "file" || (u.Host != "" && u.Host != "localhost") || u.Opaque != "" {
		return "", false
	}
	escaped := u.EscapedPath()
	if lower := strings.ToLower(escaped); strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") {
		return "", false
	}
	p, err := url.PathUnescape(escaped)
	if err != nil || strings.ContainsRune(p, 0) || !strings.HasPrefix(p, "/") || !winDrivePath(p[1:]) {
		return "", false
	}
	return p[1:], true
}

func resolveWinPiPath(raw, cwd, home string) string {
	base, ok := normalizeWinPiPath(cwd, home, false)
	if !ok || !winDrivePath(base) {
		return ""
	}
	p, ok := normalizeWinPiPath(raw, home, true)
	if !ok {
		return ""
	}
	switch {
	case winDrivePath(p):
	case strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "//") || (len(p) >= 2 && p[1] == ':'):
		return ""
	case strings.HasPrefix(p, `\`) || strings.HasPrefix(p, "/"):
		p = base[:2] + p
	default:
		p = base + `\` + p
	}
	return p[:2] + strings.ReplaceAll(path.Clean("/"+strings.ReplaceAll(p[2:], `\`, "/")), "/", `\`)
}
