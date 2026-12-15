package codex

import (
	"encoding/json"
	"errors"
	"net/url"
	"os"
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

func sameCodexCwd(a, b string) bool {
	return a != "" && b != "" && (a == b || filepath.Clean(a) == filepath.Clean(b))
}

func (p *codexHistoryParser) gitFor(cwd string) (string, string) {
	if sameCodexCwd(cwd, p.metaCwd) {
		return p.metaRepoURL, p.metaBranch
	}
	return "", ""
}

func (p *codexHistoryParser) setLocation(cwd string, gitChanged bool) error {
	if cwd == p.cwd && !gitChanged {
		return nil
	}
	if strings.TrimSpace(cwd) != cwd || strings.Contains("/"+filepath.ToSlash(cwd)+"/", "/../") {
		return errors.New("ambiguous Codex working directory")
	}
	same := cwd == p.cwd || sameCodexCwd(cwd, p.cwd)
	if same && !gitChanged {
		return nil
	}
	if !same && p.parentSessionID != "" {
		return errors.New("inconsistent Codex subagent location")
	}
	if p.metaRepoURL != "" && cwd != "" && !sameCodexCwd(cwd, p.metaCwd) {
		if prev, err := os.Stat(p.metaCwd); err == nil {
			if next, err := os.Stat(cwd); err == nil && os.SameFile(prev, next) {
				return errors.New("ambiguous Codex checkout alias")
			}
		}
	}
	if err := p.flushSegment(); err != nil {
		return err
	}
	if p.emittedAny || p.cwd != "" && cwd != "" {
		p.multiCwd = true
	}
	p.retireCalls()
	p.lastPromptText = ""
	p.cwd = cwd
	return nil
}

func (p *codexHistoryParser) applyContextCwd(raw json.RawMessage) error {
	var update *struct {
		Cwd json.RawMessage `json:"cwd"`
	}
	if json.Unmarshal(raw, &update) != nil || update == nil {
		return errors.New("invalid Codex context")
	}
	if update.Cwd == nil {
		return nil
	}
	var cwd string
	if json.Unmarshal(update.Cwd, &cwd) != nil || cwd == "" {
		return errors.New("invalid Codex working directory")
	}
	return p.setLocation(cwd, false)
}
