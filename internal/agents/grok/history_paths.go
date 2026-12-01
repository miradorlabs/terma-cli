package grok

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/gitx"
)

type grokOwner int

const (
	grokOwnerUnresolved grokOwner = iota
	grokOwnerNone
	grokOwnerCollected
	grokOwnerExcluded
)

type grokVerdict int

const (
	grokAllow grokVerdict = iota
	grokStrip
	grokTaint
)

type grokRecordedRoot struct{ dir, repoURL string }

type grokPaths struct {
	routesWith func(origin string, outsideGit bool) bool
	home       string
	roots      []grokRecordedRoot
	owners     map[string]grokOwner
}

func (p *grokPaths) forSession(s grokSummary) *grokPaths {
	repo := grokRepoURL(s.GitRemotes)
	var roots []grokRecordedRoot
	for _, dir := range []string{s.GitRootDir, s.Info.Cwd} {
		if dir != "" && filepath.IsAbs(dir) {
			roots = append(roots, grokRecordedRoot{dir: filepath.Clean(dir), repoURL: repo})
		}
	}
	return &grokPaths{routesWith: p.routesWith, home: p.home, roots: roots, owners: p.owners}
}

func grokRepoURL(remotes []string) string {
	first, firstID := "", ""
	for _, r := range remotes {
		id := gitx.RepositoryID(r)
		if config.Owner(id) == "" {
			continue
		}
		switch {
		case firstID == "":
			first, firstID = r, id
		case !strings.EqualFold(id, firstID):
			return ""
		}
	}
	return first
}

func (p *grokPaths) routes(gitDir, origin string) bool {
	if gitDir != "" && config.Owner(origin) != "" {
		return p.routesWith(origin, false)
	}
	return p.routesWith("", true)
}

func (p *grokPaths) global() bool { return p.routesWith("", true) }

func (p *grokPaths) routesRecorded(repoURL string) bool {
	origin := gitx.RepositoryID(repoURL)
	return config.Owner(origin) != "" && p.routesWith(origin, false)
}

func (p *grokPaths) owner(path string) grokOwner {
	dir, ok := gitx.ResolveFolderFS(path)
	if !ok {
		return grokOwnerUnresolved
	}
	if owner, ok := p.owners[dir]; ok {
		return owner
	}
	owner := grokOwnerUnresolved
	switch _, gitDir, place := gitx.PlaceFolderFS(dir); place {
	case gitx.NoCheckout:
		owner = grokOwnerNone
	case gitx.InCheckout:
		owner = grokOwnerExcluded
		if origin, _ := gitx.OriginFS(gitDir); p.routes(gitDir, origin) {
			owner = grokOwnerCollected
		}
	}
	p.owners[dir] = owner
	return owner
}

func (p *grokPaths) resolve(base, raw string) (abs string, dotdot, ok bool) {
	s := raw
	switch {
	case strings.ContainsRune(s, 0) || strings.ContainsRune(base, 0):
		return "", false, false
	case strings.HasPrefix(s, "file://"):
		if s, ok = grokFileURL(s); !ok {
			return "", false, false
		}
	case s == "~":
		s = p.home
	case strings.HasPrefix(s, "~/"):
		if p.home == "" {
			return "", false, false
		}
		s = p.home + s[1:]
	case strings.HasPrefix(s, "~"):
		return "", false, false
	}
	if s == "" {
		return "", false, false
	}
	if !filepath.IsAbs(s) {
		if base == "" || !filepath.IsAbs(base) {
			return "", false, false
		}
		s = base + string(filepath.Separator) + s
	}
	if slices.Contains(strings.Split(filepath.ToSlash(s), "/"), "..") {
		return s, true, true
	}
	return filepath.Clean(s), false, true
}

func grokFileURL(s string) (string, bool) {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "file" || u.Host != "" && u.Host != "localhost" || u.Opaque != "" {
		return "", false
	}
	if strings.Contains(strings.ToLower(u.EscapedPath()), "%2f") || !strings.HasPrefix(u.Path, "/") {
		return "", false
	}
	return u.Path, true
}

func (p *grokPaths) ownerOf(abs string, dotdot, folder bool) grokOwner {
	_, err := os.Lstat(abs)
	switch {
	case err == nil:
		return p.owner(abs)
	case !errors.Is(err, fs.ErrNotExist):
		return grokOwnerUnresolved
	}
	if !dotdot && p.insideDeletedRoot(abs) {
		return grokOwnerCollected
	}
	if !folder {
		if _, err := os.Lstat(filepath.Dir(abs)); err == nil {
			return p.owner(abs)
		}
	}
	return grokOwnerUnresolved
}

func (p *grokPaths) judge(base, raw string, folder, looseOK bool) (grokVerdict, grokOwner, string) {
	abs, dotdot, ok := p.resolve(base, raw)
	if !ok {
		return grokTaint, grokOwnerUnresolved, ""
	}
	owner := p.ownerOf(abs, dotdot, folder)
	switch owner {
	case grokOwnerCollected:
		return grokAllow, owner, abs
	case grokOwnerNone:
		if looseOK || p.global() {
			return grokAllow, owner, abs
		}
		return grokStrip, owner, abs
	case grokOwnerExcluded:
		return grokTaint, owner, abs
	}
	if _, err := os.Lstat(abs); !errors.Is(err, fs.ErrNotExist) {
		return grokTaint, owner, abs
	}
	return p.missing(abs, dotdot), owner, abs
}

func (p *grokPaths) missing(abs string, dotdot bool) grokVerdict {
	if dotdot {
		return grokTaint
	}
	switch p.owner(abs) {
	case grokOwnerCollected:
		return grokStrip
	case grokOwnerNone:
		if p.home != "" && strings.HasPrefix(abs, strings.TrimSuffix(p.home, string(filepath.Separator))+string(filepath.Separator)) {
			return grokTaint
		}
		return grokStrip
	}
	return grokTaint
}

func (p *grokPaths) insideDeletedRoot(abs string) bool {
	for _, root := range p.roots {
		if abs != root.dir && !strings.HasPrefix(abs, strings.TrimSuffix(root.dir, string(filepath.Separator))+string(filepath.Separator)) {
			continue
		}
		if _, err := os.Lstat(root.dir); !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if p.survivingAncestorOK(root.dir) && p.routesRecorded(root.repoURL) {
			return true
		}
	}
	return false
}

func (p *grokPaths) survivingAncestorOK(missing string) bool {
	owner := p.owner(missing)
	return owner == grokOwnerCollected || owner == grokOwnerNone
}

func (p *grokPaths) workspaceCollected(cwd, gitRoot, repoURL string) bool {
	if cwd == "" {
		return false
	}
	for _, dir := range []string{cwd, gitRoot} {
		if dir == "" {
			continue
		}
		if !filepath.IsAbs(dir) || strings.ContainsRune(dir, 0) || slices.Contains(strings.Split(filepath.ToSlash(dir), "/"), "..") {
			return false
		}
		info, err := os.Stat(dir)
		switch {
		case err == nil && info.IsDir():
			if !originMatches(dir, repoURL) {
				return false
			}
			switch p.owner(dir) {
			case grokOwnerCollected:
			case grokOwnerNone:
				if !p.global() {
					return false
				}
			default:
				return false
			}
		case errors.Is(err, fs.ErrNotExist):
			if !p.survivingAncestorOK(dir) || !p.routesRecorded(repoURL) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

var grokPathKeys = []string{"target_file", "file_path", "path", "target_directory", "directory", "cwd", "worktree_path", "files", "paths"}

func explicitPaths(t *grokTool) ([]string, bool) {
	out := slices.Clone(t.locations)
	for _, raw := range []json.RawMessage{t.input, t.xaiInput} {
		if len(raw) == 0 {
			continue
		}
		var args map[string]json.RawMessage
		if json.Unmarshal(raw, &args) != nil || args == nil {
			return nil, false
		}
		for _, key := range grokPathKeys {
			v, ok := args[key]
			if !ok || string(v) == "null" {
				continue
			}
			var one string
			var many []string
			switch {
			case json.Unmarshal(v, &one) == nil:
				many = []string{one}
			case json.Unmarshal(v, &many) == nil:
			default:
				return nil, false
			}
			for _, p := range many {
				if p != "" && !slices.Contains(out, p) {
					out = append(out, p)
				}
			}
		}
	}
	return out, true
}

func pathLike(s string) bool {
	return strings.HasPrefix(s, "/") || strings.HasPrefix(s, "~/") || s == "~" || strings.HasPrefix(s, "file://")
}

func scanPathStrings(raw json.RawMessage) ([]string, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, true
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil, false
	}
	var out []string
	complete := true
	add := func(p string) {
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	var walk func(x any, keyed bool, depth int)
	walk = func(x any, keyed bool, depth int) {
		if depth > 64 {
			complete = false
			return
		}
		switch t := x.(type) {
		case string:
			if keyed || pathLike(t) {
				add(t)
			}
		case []any:
			for _, e := range t {
				walk(e, keyed, depth+1)
			}
		case map[string]any:
			for k, e := range t {
				walk(e, slices.Contains(grokPathKeys, k), depth+1)
			}
		}
	}
	walk(v, false, 0)
	return out, complete
}

func targetKey(abs string) string {
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return filepath.Clean(abs)
}

func originMatches(dir, repoURL string) bool {
	want := gitx.RepositoryID(repoURL)
	if config.Owner(want) == "" {
		return true
	}
	resolved, ok := gitx.ResolveFolderFS(dir)
	if !ok {
		return false
	}
	_, gitDir, place := gitx.PlaceFolderFS(resolved)
	if place != gitx.InCheckout {
		return false
	}
	got, _ := gitx.OriginFS(gitDir)
	return config.Owner(got) != "" && strings.EqualFold(got, want)
}
