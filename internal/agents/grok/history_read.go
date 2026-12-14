package grok

import (
	"context"
	"os"
	"runtime"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/histmeta"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func (Agent) ReadHistory(ctx context.Context, file agents.HistoryFile, opts agents.HistoryReadOptions, emit func(agents.HistorySegment) error) error {
	emit = histmeta.Emit(opts, emit)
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
	loc, err := openGrokSessionAt(root, rootPath, file.Path, file.SessionID)
	if err != nil {
		return err
	}
	defer loc.close()
	s := loc.summary
	remote, verified := s.observeOrigin(opts.ObserveOrigin)
	f, _, err := openGrokFile(loc.dir, grokUpdatesName)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	seg := agents.HistorySegment{SourceSystem: name, SessionID: file.SessionID, Cwd: s.Info.Cwd, FallbackRepoURL: remote}
	seg.RequiresCheckout = !verified
	if s.HeadBranch != "HEAD" {
		seg.FallbackBranch = s.HeadBranch
	}
	child := !file.OneWayParent && (file.ParentSessionID != "" || s.subagent())
	if child && file.ParentSessionID == "" {
		return nil
	}
	r := newGrokReplay(file.SessionID, s, grokCount)
	r.onLoss = opts.OnLoss
	r.dir, r.home = loc.dir, home
	parentID := ""
	if child {
		parentID = file.ParentSessionID
		r.parentID = parentID
		r.meta = parentMeta(root, rootPath, file)
		r.start = map[string]any{semconv.TermaSessionParentIDKey: parentID}
		r.identity().ApplyMap(r.start)
		hookrun.BoundedAttr(r.start, semconv.GenAIRequestModelKey, s.CurrentModelID)
	}
	r.sink = &grokSink{mode: grokCount}
	if opts.IncludeSupplemental {
		r.mode = grokEmit
		r.usage = newGrokUsageIndex(ctx, loc.dir, r.forkedAtMs)
		r.sink = &grokSink{mode: grokEmit, seg: seg, parent: parentID, entry: grokEntrypoint(s), emit: emit}
	}
	if err := r.run(ctx, f); err != nil {
		return err
	}
	if err := r.finish(); err != nil || r.mode == grokEmit || r.sink.count == 0 {
		return err
	}
	seg.RecordCount = r.sink.count
	return emit(seg)
}

func (s grokSummary) observeOrigin(observe func(string, string)) (string, bool) {
	remote, verified := grokRepoURL(s.GitRemotes)
	if observe != nil {
		if verified {
			observe(s.Info.Cwd, remote)
		} else {
			observe(s.Info.Cwd, "")
		}
	}
	return remote, verified
}

func grokEntrypoint(s grokSummary) string {
	switch s.SessionKind {
	case "headless", "subagent":
		return s.SessionKind
	}
	return "tui"
}
