package antigravity

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/gitx"
)

type antigravityHistoryScope struct {
	routesWith func(origin string, outsideGit bool) bool
	workspaces []antigravityWorkspace
}

func newAntigravityHistoryPaths(routesWith func(origin string, outsideGit bool) bool, workspaces []antigravityWorkspace) *antigravityPaths {
	if routesWith == nil {
		routesWith = func(string, bool) bool { return false }
	}
	scope := &antigravityHistoryScope{routesWith: routesWith, workspaces: workspaces}
	return &antigravityPaths{
		routes: func(gitDir, origin string) bool {
			if gitDir != "" && config.Owner(origin) != "" {
				return routesWith(origin, false)
			}
			return routesWith("", true)
		},
		owners:  map[string]antigravityOwner{},
		history: scope,
	}
}

func (p *antigravityPaths) routesRecorded(repoURL string) bool {
	origin := gitx.RepositoryID(repoURL)
	return config.Owner(origin) != "" && p.history.routesWith(origin, false)
}

func (p *antigravityPaths) historyWorkspacesCollected(workspaces []antigravityWorkspace) bool {
	if len(workspaces) == 0 {
		return false
	}
	for _, w := range workspaces {
		if w.folder == "" || !filepath.IsAbs(w.folder) {
			return false
		}
		info, err := os.Stat(w.folder)
		switch {
		case err == nil && info.IsDir():
			switch p.owner("", w.folder) {
			case ownerCollected:
			case ownerNone:
				if !p.global() {
					return false
				}
			default:
				return false
			}
		case errors.Is(err, fs.ErrNotExist):
			if !p.survivingAncestorCollected(w.folder) || !p.routesRecorded(w.repoURL) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (p *antigravityPaths) historyOwner(cwd, path string, folder bool) antigravityOwner {
	switch {
	case strings.HasPrefix(path, "~"):
		return ownerUnresolved
	case !filepath.IsAbs(path) && cwd == "":
		return ownerUnresolved
	case !filepath.IsAbs(path):
		path = cwd + string(filepath.Separator) + path
	}
	_, err := os.Lstat(path)
	switch {
	case err == nil:
		return p.owner("", path)
	case !errors.Is(err, fs.ErrNotExist):
		return ownerUnresolved
	}
	if p.insideDeletedRoot(path) {
		return ownerCollected
	}
	if folder {
		return ownerUnresolved
	}
	if _, err := os.Lstat(filepath.Dir(path)); err != nil {
		return ownerUnresolved
	}
	if owner := p.owner("", path); owner != ownerNone {
		return owner
	}
	return ownerUnresolved
}

func (p *antigravityPaths) insideDeletedRoot(path string) bool {
	if slices.Contains(strings.Split(filepath.ToSlash(path), "/"), "..") {
		return false
	}
	cleanPath := filepath.Clean(path)
	for _, w := range p.history.workspaces {
		for _, root := range []string{w.gitRoot, w.folder} {
			if root == "" || !filepath.IsAbs(root) {
				continue
			}
			cleanRoot := filepath.Clean(root)
			if cleanPath != cleanRoot && !strings.HasPrefix(cleanPath, strings.TrimSuffix(cleanRoot, string(filepath.Separator))+string(filepath.Separator)) {
				continue
			}
			if _, err := os.Lstat(cleanRoot); !errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if !p.survivingAncestorCollected(cleanRoot) {
				continue
			}
			if p.routesRecorded(w.repoURL) {
				return true
			}
		}
	}
	return false
}

func (p *antigravityPaths) survivingAncestorCollected(missing string) bool {
	owner := p.owner("", missing)
	return owner == ownerCollected || owner == ownerNone
}
