package codex

import (
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/gitx"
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

func ambiguousCodexCwd(cwd string) bool {
	return strings.TrimSpace(cwd) != cwd || strings.Contains("/"+filepath.ToSlash(cwd)+"/", "/../")
}

func sameCodexCwd(a, b string) bool {
	return a != "" && b != "" && (a == b || filepath.Clean(a) == filepath.Clean(b))
}

func (p *codexHistoryParser) resultCwd(raw string) (string, bool) {
	if raw == "" {
		return p.cwd, true
	}
	if strings.HasPrefix(raw, "file://") {
		u, err := url.Parse(raw)
		if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
			(runtime.GOOS != "windows" && u.Host != "" && !strings.EqualFold(u.Host, "localhost")) {
			return "", false
		}
	}
	path := codexNormalizeCwd(raw, "")
	if ambiguousCodexCwd(raw) || ambiguousCodexCwd(path) {
		return "", false
	}
	if sameCodexCwd(path, p.cwd) {
		return p.cwd, true
	}
	if !filepath.IsAbs(path) {
		return "", false
	}
	if p.disableScanCache != nil {
		p.disableScanCache()
	}
	cwd, ok := p.resolveItemCwd(path)
	if p.wrapperLocation == nil && (!ok || cwd != p.cwd) {
		p.bindWrapperCwd(cwd, ok)
	}
	return cwd, ok
}

func (p *codexHistoryParser) resolveItemCwd(path string) (string, bool) {
	dir, ok := gitx.ResolveFolderFS(path)
	if !ok {
		return "", false
	}
	info, statErr := os.Stat(path)
	if statErr == nil && !info.IsDir() {
		return "", false
	}
	base, err := filepath.EvalSymlinks(p.cwd)
	if err != nil {
		return "", false
	}
	root, _, place := gitx.PlaceFolderFS(dir)
	if place == gitx.Unplaced {
		return "", false
	}
	if turnRoot, _, turnPlace := gitx.PlaceFolderFS(base); place == gitx.InCheckout && turnPlace == gitx.InCheckout && root == turnRoot {
		return p.cwd, true
	}
	return dir, statErr == nil
}

func (p *codexHistoryParser) gitFor(cwd string) (string, string) {
	if sameCodexCwd(cwd, p.metaCwd) || p.checkout == sameCheckout && sameCodexCwd(cwd, p.cwd) {
		return p.metaRepoURL, p.metaBranch
	}
	return "", ""
}

func (p *codexHistoryParser) setLocation(cwd string, gitChanged bool) error {
	if cwd == p.cwd && !gitChanged {
		return nil
	}
	if ambiguousCodexCwd(cwd) {
		return errors.New("ambiguous Codex working directory")
	}
	same := cwd == p.cwd || sameCodexCwd(cwd, p.cwd)
	if same && !gitChanged {
		return nil
	}
	if !same && p.parentSessionID != "" {
		return errors.New("inconsistent Codex subagent location")
	}
	var checkout codexCheckout
	if p.metaRepoURL != "" && cwd != "" && !sameCodexCwd(cwd, p.metaCwd) {
		if p.disableScanCache != nil {
			p.disableScanCache()
		}
		var err error
		checkout, err = compareCodexCheckouts(p.metaCwd, cwd)
		if err != nil {
			return err
		}
	}
	if err := p.flushSegment(); err != nil {
		return err
	}
	if p.emittedAny || p.cwd != "" && cwd != "" {
		p.multiCwd = true
		p.turnMoved = p.turnID != ""
	}
	p.retireCalls()
	p.lastPromptText = ""
	p.checkout = checkout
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

type codexCheckout uint8

const (
	independentCheckout codexCheckout = iota
	sameCheckout
	missingDestination
	unknownCheckout
)

func compareCodexCheckouts(a, b string) (codexCheckout, error) {
	if !filepath.IsAbs(a) || !filepath.IsAbs(b) {
		return unknownCheckout, nil
	}
	dirB, rootB, err := codexCheckoutInfo(b)
	if err != nil {
		return unknownCheckout, err
	}
	dirA, rootA, err := codexCheckoutInfo(a)
	if err != nil {
		return unknownCheckout, err
	}
	if dirB == nil {
		if dirA == nil || rootA == nil {
			return unknownCheckout, nil
		}
		return missingDestination, nil
	}
	if dirA == nil {
		ancestor, ok := gitx.ResolveFolderFS(a)
		if !ok {
			return unknownCheckout, nil
		}
		_, rootA, err = codexCheckoutInfo(ancestor)
		if err != nil {
			return unknownCheckout, err
		}
		if rootB == nil {
			return unknownCheckout, nil
		}
		if rootA == nil {
			return independentCheckout, nil
		}
	} else if os.SameFile(dirA, dirB) {
		return unknownCheckout, errors.New("ambiguous Codex checkout alias")
	}
	if rootA != nil && rootB != nil && os.SameFile(rootA, rootB) {
		return sameCheckout, nil
	}
	return independentCheckout, nil
}

func codexCheckoutInfo(path string) (os.FileInfo, os.FileInfo, error) {
	dir, err := filepath.EvalSymlinks(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	info, err := os.Stat(dir)
	if err != nil {
		return nil, nil, err
	}
	root, _, place := gitx.PlaceFolderFS(dir)
	switch place {
	case gitx.NoCheckout:
		return info, nil, nil
	case gitx.InCheckout:
		checkout, err := os.Stat(root)
		return info, checkout, err
	default:
		return nil, nil, errors.New("ambiguous Codex checkout root")
	}
}
