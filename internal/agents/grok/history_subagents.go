package grok

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/miradorlabs/terma-cli/internal/session"
)

type grokChildVerdict struct{ sameTeam, tainted bool }

func (c grokChildVerdict) verdict() grokVerdict {
	if !c.sameTeam || c.tainted {
		return grokTaint
	}
	return grokAllow
}

func worstChild(a, b grokChildVerdict) grokChildVerdict {
	return grokChildVerdict{sameTeam: a.sameTeam && b.sameTeam, tainted: a.tainted || b.tainted}
}

type grokHistory struct {
	ctx      context.Context
	root     *os.Root
	rootPath string
	paths    *grokPaths
	scanned  map[string]bool
	visiting map[string]bool
}

func (r *grokReplay) sameTeamChild(id string) bool {
	if r.mode == grokCount {
		return true
	}
	return r.linkedChild(id) && r.childOf(id, nil).sameTeam
}

func (r *grokReplay) linkedChild(id string) bool {
	if _, launched := r.tasks[id]; launched {
		return true
	}
	if r.dir == nil {
		return false
	}
	_, ok := childMeta(r.dir, r.id, id)
	return ok
}

func (r *grokReplay) spawnVerdict(t *grokTool) grokVerdict {
	var in struct {
		Cwd string `json:"cwd"`
	}
	var out struct {
		WorktreePath string `json:"worktree_path"`
	}
	if len(t.input) > 0 && string(t.input) != "null" && json.Unmarshal(t.input, &in) != nil {
		return grokTaint
	}
	_ = json.Unmarshal(t.output, &out)
	attrs, child, err := parseSubagentCall(t.output, r.id, t.id)
	if err != nil {
		if in.Cwd == "" {
			return grokAllow
		}
		v, _, _ := r.paths.judge(r.summary.Info.Cwd, in.Cwd, true, false)
		return v
	}
	hintCwd := in.Cwd
	if in.Cwd != "" {
		abs, _, ok := r.paths.resolve(r.summary.Info.Cwd, in.Cwd)
		if !ok {
			return grokTaint
		}
		hintCwd = abs
	}
	r.tasks[child] = grokAllow
	cv := r.childOf(child, []string{hintCwd, out.WorktreePath})
	t.child, t.childVerdict, t.childCallAttrs = child, cv, attrs
	r.tasks[child] = cv.verdict()
	return cv.verdict()
}

func (r *grokReplay) childOf(id string, hints []string) grokChildVerdict {
	if r.h == nil {
		return grokChildVerdict{sameTeam: true}
	}
	if r.dir != nil {
		if meta, ok := childMeta(r.dir, r.id, id); ok {
			hints = append(hints, meta.ChildCwd)
		}
	}
	v := r.h.child(id, hints)
	if prev, ok := r.children[id]; ok {
		v = worstChild(prev, v)
	}
	r.children[id] = v
	return v
}

func childMeta(dir *os.Root, parentID, childID string) (grokMeta, bool) {
	if !session.ValidID(childID) {
		return grokMeta{}, false
	}
	sub, err := openGrokDir(dir, grokSubagents)
	if err != nil {
		return grokMeta{}, false
	}
	defer func() { _ = sub.Close() }()
	cdir, err := openGrokDir(sub, childID)
	if err != nil {
		return grokMeta{}, false
	}
	defer func() { _ = cdir.Close() }()
	meta, _, err := readGrokMeta(cdir)
	if err != nil || meta.ParentSessionID != parentID || meta.ChildSessionID != childID {
		return grokMeta{}, false
	}
	return meta, true
}

func (h *grokHistory) child(id string, hints []string) grokChildVerdict {
	loc, err := locateGrokSession(h.root, h.rootPath, id)
	if err != nil {
		return grokChildVerdict{}
	}
	defer loc.close()
	s := loc.summary
	p := h.paths.forSession(s)
	repo := grokRepoURL(s.GitRemotes)
	if !p.workspaceCollected(s.Info.Cwd, s.GitRootDir, repo) {
		return grokChildVerdict{}
	}
	for _, hint := range hints {
		if hint != "" && !filepath.IsAbs(hint) && filepath.IsAbs(s.Info.Cwd) {
			hint = s.Info.Cwd + string(filepath.Separator) + hint
		}
		if resolved, err := filepath.EvalSymlinks(hint); err == nil && filepath.IsAbs(hint) {
			hint = resolved
		}
		if hint != "" && !p.workspaceCollected(hint, "", repo) {
			return grokChildVerdict{}
		}
	}
	return grokChildVerdict{sameTeam: true, tainted: h.scanTaint(loc, id)}
}

func (h *grokHistory) scanTaint(loc *grokLocated, id string) bool {
	if tainted, ok := h.scanned[id]; ok {
		return tainted
	}
	if h.visiting[id] {
		return true
	}
	h.visiting[id] = true
	defer delete(h.visiting, id)
	r, ok := h.replayer(loc, id)
	tainted := !ok || r.tainted
	h.scanned[id] = tainted
	return tainted
}

func (h *grokHistory) replayer(loc *grokLocated, id string, stop ...func(*grokUpdate) bool) (*grokReplay, bool) {
	f, _, err := openGrokFile(loc.dir, grokUpdatesName)
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()
	r := newGrokReplay(id, loc.summary, grokScan)
	r.h, r.dir, r.paths = h, loc.dir, h.paths.forSession(loc.summary)
	if len(stop) > 0 {
		r.stopAt = stop[0]
	}
	if err := r.run(h.ctx, f); err != nil {
		return nil, false
	}
	return r, true
}

func (h *grokHistory) parentLink(childID, parentID string) (grokMeta, bool, bool) {
	ploc, err := locateGrokSession(h.root, h.rootPath, parentID)
	if err != nil {
		return grokMeta{}, false, false
	}
	defer ploc.close()
	meta, ok := childMeta(ploc.dir, parentID, childID)
	if !ok {
		return grokMeta{}, false, false
	}
	s := ploc.summary
	if !h.paths.forSession(s).workspaceCollected(s.Info.Cwd, s.GitRootDir, grokRepoURL(s.GitRemotes)) {
		return grokMeta{}, false, false
	}
	return meta, h.launchTaint(ploc, parentID, childID), true
}

func (h *grokHistory) launchTaint(ploc *grokLocated, parentID, childID string) bool {
	if h.visiting[parentID] {
		return true
	}
	h.visiting[parentID] = true
	defer delete(h.visiting, parentID)
	if ploc.summary.subagent() {
		gp, ok := h.findParent(parentID)
		if !ok {
			return true
		}
		gploc, err := locateGrokSession(h.root, h.rootPath, gp)
		if err != nil {
			return true
		}
		g := gploc.summary
		tainted := !h.paths.forSession(g).workspaceCollected(g.Info.Cwd, g.GitRootDir, grokRepoURL(g.GitRemotes)) || h.launchTaint(gploc, gp, parentID)
		gploc.close()
		if tainted {
			return true
		}
	}
	r, ok := h.replayer(ploc, parentID, func(u *grokUpdate) bool {
		if u.Kind == "subagent_spawned" {
			return u.ChildSessionID == childID
		}
		if u.Kind != "tool_call_update" || u.status() != "completed" {
			return false
		}
		_, child, err := parseSubagentCall(u.RawOutput, parentID, "")
		return err == nil && child == childID
	})
	return !ok || !r.stopped || r.tainted
}

func (h *grokHistory) findParent(childID string) (string, bool) {
	groups, err := fs.ReadDir(h.root.FS(), ".")
	if err != nil {
		return "", false
	}
	found := ""
	for _, g := range groups {
		if !g.IsDir() || g.Type()&os.ModeSymlink != 0 {
			continue
		}
		group, err := openGrokDir(h.root, g.Name())
		if err != nil {
			return "", false
		}
		entries, err := fs.ReadDir(group.FS(), ".")
		if err != nil {
			_ = group.Close()
			return "", false
		}
		for _, ent := range entries {
			id := ent.Name()
			if !ent.IsDir() || !session.ValidID(id) || id == childID {
				continue
			}
			if _, err := group.Lstat(id + "/" + grokSubagents + "/" + childID); errors.Is(err, fs.ErrNotExist) {
				continue
			}
			dir, err := openGrokDir(group, id)
			if err != nil {
				continue
			}
			if _, ok := childMeta(dir, id, childID); ok {
				if found != "" && found != id {
					_ = dir.Close()
					_ = group.Close()
					return "", false
				}
				found = id
			}
			_ = dir.Close()
		}
		_ = group.Close()
	}
	return found, found != ""
}
