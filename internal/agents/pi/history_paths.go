package pi

import (
	"net/url"
	"path"
	"strings"
)

var (
	fileTools = map[string]bool{"read": true, "write": true, "edit": true}
	editTools = map[string]bool{"write": true, "edit": true}
	mcpTools  = map[string]bool{"list_mcp_resources": true, "list_mcp_resource_templates": true, "read_mcp_resource": true}
)

func isUnicodeSpace(r rune) bool {
	return r == ' ' || (r >= ' ' && r <= ' ') || r == ' ' || r == ' ' || r == '　'
}

func piToolPath(s string) string {
	return strings.TrimPrefix(strings.Map(func(r rune) rune {
		if isUnicodeSpace(r) {
			return ' '
		}
		return r
	}, s), "@")
}

func normalizePiPath(p, home string, piTool bool) (string, bool) {
	s := p
	if piTool {
		s = piToolPath(s)
	}
	switch {
	case s == "~":
		return home, home != ""
	case strings.HasPrefix(s, "~/"):
		return path.Join(home, s[2:]), home != ""
	case strings.HasPrefix(s, "file://"):
		return fileURLPath(s)
	}
	return s, true
}

func fileURLPath(s string) (string, bool) {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "file" || (u.Host != "" && u.Host != "localhost") || u.Opaque != "" {
		return "", false
	}
	escaped := u.EscapedPath()
	if strings.Contains(strings.ToLower(escaped), "%2f") {
		return "", false
	}
	p, err := url.PathUnescape(escaped)
	if err != nil || strings.ContainsRune(p, 0) || !strings.HasPrefix(p, "/") {
		return "", false
	}
	return p, true
}

func resolvePiPath(raw, cwd, home string) string {
	if strings.ContainsRune(raw, 0) || strings.ContainsRune(cwd, 0) {
		return ""
	}
	if winDrivePath(cwd) {
		return resolveWinPiPath(raw, cwd, home)
	}
	base, ok := normalizePiPath(cwd, home, false)
	if !ok {
		return ""
	}
	p, ok := normalizePiPath(raw, home, true)
	if !ok {
		return ""
	}
	if strings.HasPrefix(p, "/") {
		return path.Clean(p)
	}
	if !strings.HasPrefix(base, "/") {
		return ""
	}
	return path.Join(base, p)
}

func filesOfPiTool(tool, rawPath, cwd, home string) string {
	if !fileTools[tool] || rawPath == "" {
		return ""
	}
	return resolvePiPath(rawPath, cwd, home)
}
