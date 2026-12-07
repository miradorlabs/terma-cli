package antigravity

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

var antigravityShowsFilesInNoRepository = true

type antigravityPathTool struct {
	keys   []string
	folder bool
}

var antigravityPathTools = func() map[string]antigravityPathTool {
	file := antigravityPathTool{keys: append(slices.Clone(antigravityPathKeys), "AbsolutePath")}
	tools := map[string]antigravityPathTool{
		"read_file": file, "view_file": file, "sed_file": file,
		"list_dir":     {keys: []string{"DirectoryPath"}, folder: true},
		"grep_search":  {keys: []string{"SearchPath"}, folder: true},
		"find_by_name": {keys: []string{"SearchDirectory"}, folder: true},
	}
	for name := range antigravityEditTools {
		tools[name] = file
	}
	return tools
}()

func contentConsented(c hookrun.Consent) bool {
	return c.Global || slices.Contains(c.Agents, Agent{}.Name())
}

type antigravityContent struct{ prompts, tools bool }

func antigravityContentFor(e hookrun.Env, r *hookrun.Repo, in *antigravityHookInput, paths *antigravityPaths) antigravityContent {
	prompts, tools := e.PolicyFor(r).Content()
	if !prompts && !tools || !contentConsented(e.Consent(r)) || !paths.workspacesCollected(e.Cwd, in) {
		return antigravityContent{}
	}
	return antigravityContent{prompts: prompts, tools: tools}
}

type antigravityOwner int

const (
	ownerUnresolved antigravityOwner = iota
	ownerNone
	ownerCollected
	ownerExcluded
)

type antigravityPaths struct {
	e      hookrun.Env
	r      *hookrun.Repo
	owners map[string]antigravityOwner
}

func newAntigravityPaths(e hookrun.Env, r *hookrun.Repo) *antigravityPaths {
	return &antigravityPaths{e: e, r: r, owners: map[string]antigravityOwner{}}
}

func (p *antigravityPaths) global() bool { return p.e.RoutesWith(p.r, "", "") }

func (p *antigravityPaths) owner(cwd, path string) antigravityOwner {
	switch {
	case strings.HasPrefix(path, "~"):
		return ownerUnresolved
	case !filepath.IsAbs(path) && cwd == "":
		return ownerUnresolved
	case !filepath.IsAbs(path):
		path = cwd + string(filepath.Separator) + path
	}
	dir, ok := gitx.ResolveFolderFS(path)
	if !ok {
		return ownerUnresolved
	}
	if owner, ok := p.owners[dir]; ok {
		return owner
	}
	owner := ownerUnresolved
	switch _, gitDir, place := gitx.PlaceFolderFS(dir); place {
	case gitx.NoCheckout:
		owner = ownerNone
	case gitx.InCheckout:
		owner = ownerExcluded
		if origin, _ := gitx.OriginFS(gitDir); p.e.RoutesWith(p.r, gitDir, origin) {
			owner = ownerCollected
		}
	}
	p.owners[dir] = owner
	return owner
}

func (p *antigravityPaths) workspacesCollected(cwd string, in *antigravityHookInput) bool {
	workspaces := in.WorkspacePaths
	if len(workspaces) == 0 {
		workspaces = []string{cwd}
	}
	appData, acp := antigravityTrajectoryAppData(in)
	var roots []string
	for _, w := range workspaces {
		if w == "" || !filepath.IsAbs(w) {
			return false
		}
		if acp && isAbsentACPSkillDir(appData, w, roots) {
			continue
		}
		if info, err := os.Stat(w); err != nil || !info.IsDir() {
			return false
		}
		switch p.owner("", w) {
		case ownerCollected:
		case ownerNone:
			if !p.global() {
				return false
			}
		default:
			return false
		}
		roots = append(roots, filepath.Clean(w))
	}
	return true
}

func isAbsentACPSkillDir(appData, w string, roots []string) bool {
	if _, err := os.Lstat(w); !errors.Is(err, fs.ErrNotExist) {
		return false
	}
	clean := filepath.Clean(w)
	if clean == filepath.Join(appData, "skills") || clean == filepath.Join(filepath.Dir(appData), "config", "skills") {
		return true
	}
	for _, r := range roots {
		if clean == filepath.Join(r, ".gemini", "skills") || clean == filepath.Join(r, ".agents", "skills") {
			return true
		}
	}
	return false
}

func (p *antigravityPaths) refuses(cwd, name string, raw json.RawMessage) bool {
	return antigravityRefuses(name, raw, func(path string, folder bool) bool {
		switch p.owner(cwd, path) {
		case ownerCollected:
			return true
		case ownerNone:
			return folder && p.global() || !folder && antigravityShowsFilesInNoRepository
		}
		return false
	})
}

func antigravityHistoryRefuses(cwdsOf func() []string, admit func(cwd, target string, isDir bool) bool) func(string, json.RawMessage) bool {
	var cwds []string
	if admit != nil {
		cwds = cwdsOf()
	}
	seen := map[string]bool{}
	return func(name string, raw json.RawMessage) bool {
		return antigravityRefuses(name, raw, func(path string, folder bool) bool {
			if admit == nil || len(cwds) == 0 {
				return false
			}
			key := path + "\x00" + strconv.FormatBool(folder)
			ok, hit := seen[key]
			if !hit {
				if filepath.IsAbs(path) {
					ok = admit("", path, folder)
				} else {
					ok = !slices.ContainsFunc(cwds, func(cwd string) bool { return !admit(cwd, path, folder) })
				}
				seen[key] = ok
			}
			return ok
		})
	}
}

func antigravityRefuses(name string, raw json.RawMessage, admits func(path string, folder bool) bool) bool {
	tool, judged := antigravityPathTools[name]
	if !judged {
		return false
	}
	var args map[string]json.RawMessage
	if json.Unmarshal(raw, &args) != nil || args == nil {
		return true
	}
	named := false
	for _, key := range tool.keys {
		value, ok := args[key]
		if !ok || string(value) == "null" {
			continue
		}
		var path string
		if json.Unmarshal(value, &path) != nil {
			return true
		}
		if path == "" {
			continue
		}
		named = true
		if !admits(path, tool.folder) {
			return true
		}
	}
	return !named
}
