package codex

import (
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
)

func codexNormalizeCwd(raw, fallback string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return fallback
	}
	if strings.HasPrefix(s, "file://") {
		s = fileURLPath(s, runtime.GOOS == "windows")
	}
	if !filepath.IsAbs(s) && fallback != "" {
		return filepath.Join(fallback, s)
	}
	return s
}

func fileURLPath(raw string, windows bool) string {
	u, err := url.Parse(raw)
	if err != nil || u.Path == "" {
		return strings.TrimPrefix(raw, "file://")
	}
	if !windows {
		return u.Path
	}
	p := strings.ReplaceAll(u.Path, "/", `\`)
	if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
		return `\\` + u.Host + p
	}
	if len(p) >= 3 && p[0] == '\\' && isASCIILetter(p[1]) && p[2] == ':' {
		return p[1:]
	}
	return p
}

func isASCIILetter(c byte) bool {
	return ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z')
}
