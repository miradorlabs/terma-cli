package grok

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func (Agent) ReadHistory(ctx context.Context, file agents.HistoryFile, opts agents.HistoryReadOptions, emit func(agents.HistorySegment) error) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	rootPath, err := grokSessionsDir()
	if err != nil {
		return err
	}
	home, _ := os.UserHomeDir()
	return readGrokHistory(ctx, rootPath, home, file, opts, emit)
}

func readGrokHistory(ctx context.Context, rootPath, home string, file agents.HistoryFile, opts agents.HistoryReadOptions, emit func(agents.HistorySegment) error) error {
	root, err := openGrokRoot(rootPath)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	loc, err := locateGrokSession(root, rootPath, file.SessionID)
	if err != nil {
		return err
	}
	defer loc.close()
	if filepath.Join(loc.path, grokUpdatesName) != filepath.Clean(file.Path) {
		return fmt.Errorf("grok history: the session moved: %w", fs.ErrNotExist)
	}
	f, _, err := openGrokFile(loc.dir, grokUpdatesName)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	s := loc.summary
	seg := agents.HistorySegment{SourceSystem: name, SessionID: file.SessionID, Cwd: s.Info.Cwd, FallbackRepoURL: grokRepoURL(s.GitRemotes)}
	if s.HeadBranch != "HEAD" {
		seg.FallbackBranch = s.HeadBranch
	}
	child := !file.OneWayParent && (file.ParentSessionID != "" || s.subagent())
	r := newGrokReplay(file.SessionID, s, grokCount)
	r.dir = loc.dir
	if !opts.IncludeSupplemental {
		r.sink = &grokSink{mode: grokCount}
		if child && file.ParentSessionID != "" {
			r.start = map[string]any{semconv.TermaSessionParentIDKey: file.ParentSessionID}
		}
		if err := r.run(ctx, f); err != nil {
			return err
		}
		if err := r.finish(); err != nil || r.sink.count == 0 {
			return err
		}
		seg.RecordCount = r.sink.count
		return emit(seg)
	}
	if opts.RoutesWith == nil {
		return nil
	}
	h := &grokHistory{ctx: ctx, root: root, rootPath: rootPath, scanned: map[string]bool{}, visiting: map[string]bool{file.SessionID: true},
		paths: &grokPaths{home: home, owners: map[string]grokOwner{}, routesWith: func(origin string, outsideGit bool) bool {
			return opts.RoutesWith(seg.Cwd, seg.FallbackRepoURL, origin, outsideGit)
		}}}
	r.mode, r.h, r.paths = grokEmit, h, h.paths.forSession(s)
	if !r.paths.workspaceCollected(s.Info.Cwd, s.GitRootDir, seg.FallbackRepoURL) {
		return nil
	}
	parentID := ""
	if child {
		parentID = file.ParentSessionID
		if parentID == "" || opts.ParentPresent == nil || !opts.ParentPresent(parentID) {
			return nil
		}
		meta, tainted, ok := h.parentLink(file.SessionID, parentID)
		if !ok {
			return nil
		}
		r.meta, r.tainted = meta, tainted
		r.start = map[string]any{semconv.TermaSessionParentIDKey: parentID}
		if kind := r.subagentType(); hookrun.ShortLabel(kind) {
			r.start[semconv.GenAIAgentNameKey] = kind
		}
		hookrun.BoundedAttr(r.start, semconv.GenAIRequestModelKey, s.CurrentModelID)
	}
	r.usage = newGrokUsageIndex(ctx, loc.dir, r.forkedAtMs)
	r.sink = &grokSink{mode: grokEmit, seg: seg, parent: parentID, entry: grokEntrypoint(s), emit: emit}
	if err := r.run(ctx, f); err != nil {
		return err
	}
	return r.finish()
}

func grokEntrypoint(s grokSummary) string {
	switch s.SessionKind {
	case "headless", "subagent":
		return s.SessionKind
	}
	return "tui"
}
