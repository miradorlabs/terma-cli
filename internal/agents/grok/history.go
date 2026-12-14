package grok

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/session"
)

var _ agents.HistorySource = Agent{}

func (Agent) SourceSystem() string { return name }

type grokFound struct {
	id         string
	dir        string
	summary    grokSummary
	unreadable string
	updates    string
	extra      []string
	modTime    time.Time
	children   map[string]string
	lineageBad string
}

type grokDiscovery struct {
	observeOrigin func(cwd, remote string)
	byID          map[string]*grokFound
	unreadable    string
}

func (Agent) DiscoverHistory(ctx context.Context, opts agents.HistoryDiscoverOptions) ([]agents.HistoryFile, error) {
	if runtime.GOOS == "windows" {
		return nil, nil
	}
	dir, err := grokSessionsDir()
	if err != nil {
		return nil, err
	}
	root, err := openGrokRoot(dir)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errGrokNotDir) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	scan, err := scanGrokSessions(ctx, root, dir, opts.ObserveOrigin)
	if err != nil {
		return nil, err
	}
	return scan.files(opts), nil
}

func scanGrokSessions(ctx context.Context, root *os.Root, rootPath string, observeOrigin func(string, string)) (*grokDiscovery, error) {
	groups, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, err
	}
	scan := &grokDiscovery{observeOrigin: observeOrigin, byID: map[string]*grokFound{}}
	for _, g := range groups {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !g.IsDir() || g.Type()&os.ModeSymlink != 0 {
			continue
		}
		groupPath := filepath.Join(rootPath, g.Name())
		group, err := openGrokDir(root, g.Name())
		if err != nil {
			scan.unreadable = cmp.Or(scan.unreadable, groupPath)
			continue
		}
		scan.group(ctx, group, g.Name(), groupPath)
		_ = group.Close()
	}
	return scan, nil
}

func (s *grokDiscovery) group(ctx context.Context, group *os.Root, groupName, groupPath string) {
	entries, err := fs.ReadDir(group.FS(), ".")
	if err != nil {
		s.unreadable = cmp.Or(s.unreadable, groupPath)
		return
	}
	for _, ent := range entries {
		if ctx.Err() != nil {
			return
		}
		id := ent.Name()
		if !ent.IsDir() || ent.Type()&os.ModeSymlink != 0 || !session.ValidID(id) {
			continue
		}
		f := s.session(group, groupName, groupPath, id)
		if f == nil {
			continue
		}
		if prev, ok := s.byID[id]; !ok || f.modTime.After(prev.modTime) || f.modTime.Equal(prev.modTime) && f.updates < prev.updates {
			s.byID[id] = f
		}
	}
}

func (s *grokDiscovery) session(group *os.Root, groupName, groupPath, id string) *grokFound {
	dirPath := filepath.Join(groupPath, id)
	dir, err := openGrokDir(group, id)
	if err != nil {
		if errors.Is(err, errGrokNotDir) {
			return nil
		}
		return &grokFound{id: id, dir: dirPath, updates: filepath.Join(dirPath, grokUpdatesName), unreadable: dirPath}
	}
	defer func() { _ = dir.Close() }()
	f := &grokFound{id: id, dir: dirPath, updates: filepath.Join(dirPath, grokUpdatesName), children: map[string]string{}}
	summaryPath := filepath.Join(dirPath, grokSummaryName)
	summary, info, err := readGrokSummary(dir, id)
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, errGrokNotFile):
		return nil
	case errors.Is(err, errGrokSummary) && summary.Info.ID != "":
		return nil
	case err != nil:
		f.unreadable = summaryPath
		return f
	}
	f.summary, f.modTime = summary, info.ModTime()
	f.extra = append(f.extra, summaryPath)
	if summary.Info.Cwd == "" {
		if cwd, fromFile := readGrokCwd(group, groupName); fromFile {
			f.summary.Info.Cwd = cwd
			if info, err := group.Lstat(grokCwdName); err == nil {
				f.extra = append(f.extra, filepath.Join(groupPath, grokCwdName))
				f.modTime = later(f.modTime, info.ModTime())
			}
		} else {
			f.summary.Info.Cwd = cwd
		}
	}
	f.summary.observeOrigin(s.observeOrigin)
	updates, err := dir.Lstat(grokUpdatesName)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		f.unreadable = f.updates
		return f
	case updates.Mode()&os.ModeSymlink != 0 || !updates.Mode().IsRegular():
		return nil
	}
	uf, _, err := openGrokFile(dir, grokUpdatesName)
	if err != nil {
		f.unreadable = f.updates
		return f
	}
	_ = uf.Close()
	f.modTime = later(f.modTime, updates.ModTime())
	if info, err := dir.Lstat(grokUsageName); err == nil && info.Mode().IsRegular() {
		f.extra = append(f.extra, filepath.Join(dirPath, grokUsageName))
		f.modTime = later(f.modTime, info.ModTime())
	}
	f.lineage(dir, dirPath)
	return f
}

func (f *grokFound) lineage(dir *os.Root, dirPath string) {
	subPath := filepath.Join(dirPath, grokSubagents)
	sub, err := openGrokDir(dir, grokSubagents)
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, errGrokNotDir):
		return
	case err != nil:
		f.lineageBad = subPath
		return
	}
	defer func() { _ = sub.Close() }()
	entries, err := fs.ReadDir(sub.FS(), ".")
	if err != nil {
		f.lineageBad = subPath
		return
	}
	for _, ent := range entries {
		cid := ent.Name()
		if !ent.IsDir() || ent.Type()&os.ModeSymlink != 0 || !session.ValidID(cid) || cid == f.id {
			continue
		}
		metaPath := filepath.Join(subPath, cid, grokMetaName)
		cdir, err := openGrokDir(sub, cid)
		if err != nil {
			f.lineageBad = cmp.Or(f.lineageBad, filepath.Join(subPath, cid))
			continue
		}
		meta, info, err := readGrokMeta(cdir)
		_ = cdir.Close()
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil:
			f.lineageBad = cmp.Or(f.lineageBad, metaPath)
			continue
		case meta.ParentSessionID != f.id || meta.ChildSessionID != cid:
			continue
		}
		f.children[cid] = metaPath
		f.extra = append(f.extra, metaPath)
		f.modTime = later(f.modTime, info.ModTime())
	}
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func (s *grokDiscovery) files(opts agents.HistoryDiscoverOptions) []agents.HistoryFile {
	parentOf := map[string]string{}
	conflict := map[string]bool{}
	lineageBad := s.unreadable
	for _, f := range s.byID {
		lineageBad = cmp.Or(lineageBad, f.lineageBad, f.unreadable)
		for cid := range f.children {
			if prev, ok := parentOf[cid]; ok && prev != f.id {
				conflict[cid] = true
			}
			parentOf[cid] = f.id
		}
	}
	now := cmp.Or(opts.Now, time.Now())
	out := make([]agents.HistoryFile, 0, len(s.byID))
	for id, f := range s.byID {
		hf := agents.HistoryFile{SourceSystem: name, SessionID: id, Path: f.updates, CompanionReadError: f.unreadable}
		parent, linked := parentOf[id]
		switch {
		case f.unreadable != "":
		case conflict[id]:
			hf.CompanionReadError = f.dir
		case linked:
			hf.ParentSessionID = parent
			hf.ExtraPaths = append(slices.Clone(f.extra), s.byID[parent].children[id])
		case f.summary.subagent() && lineageBad != "":
			hf.CompanionReadError = lineageBad
		case f.summary.subagent():
			continue
		case f.summary.ParentSessionID != "" && f.summary.ParentSessionID != id && session.ValidID(f.summary.ParentSessionID):
			hf.ParentSessionID, hf.OneWayParent = f.summary.ParentSessionID, true
		}
		if hf.CompanionReadError == "" && f.lineageBad != "" {
			hf.CompanionReadError = f.lineageBad
		}
		if hf.CompanionReadError != "" {
			hf.ParentSessionID, hf.OneWayParent, hf.ExtraPaths = "", false, nil
			out = append(out, hf)
			continue
		}
		if hf.ExtraPaths == nil {
			hf.ExtraPaths = slices.Clone(f.extra)
		}
		_, verified := grokRepoURL(f.summary.GitRemotes)
		hf.RequiresCheckout = !verified
		hf.ModTime = f.modTime
		for _, p := range hf.ExtraPaths {
			if info, err := os.Lstat(p); err == nil {
				hf.ModTime = later(hf.ModTime, info.ModTime())
			}
		}
		hf.Active = opts.ActiveWindow > 0 && now.Sub(hf.ModTime) < opts.ActiveWindow
		hf.OutsideSince = !opts.Since.IsZero() && hf.ModTime.Before(opts.Since)
		out = append(out, hf)
	}
	slices.SortFunc(out, func(a, b agents.HistoryFile) int {
		return cmp.Or(a.ModTime.Compare(b.ModTime), strings.Compare(a.SessionID, b.SessionID), strings.Compare(a.Path, b.Path))
	})
	return out
}

func (Agent) HistoryRoots() ([]string, error) {
	dir, err := grokSessionsDir()
	if err != nil {
		return nil, err
	}
	return []string{dir}, nil
}
