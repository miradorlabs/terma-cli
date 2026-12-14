package muse

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/histmeta"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const historyBatch = 256

func (Agent) SourceSystem() string { return museTool }

func (Agent) DiscoverHistory(ctx context.Context, opts agents.HistoryDiscoverOptions) ([]agents.HistoryFile, error) {
	root, ok := sessionsRoot(os.Getenv)
	if !ok {
		return nil, nil
	}
	now := cmp.Or(opts.Now, time.Now())
	var out []agents.HistoryFile
	for _, y := range sortedDirs(root, 4) {
		for _, m := range sortedDirs(y, 2) {
			for _, d := range sortedDirs(m, 2) {
				entries, err := os.ReadDir(d)
				if err != nil {
					continue
				}
				for _, ent := range entries {
					if err := ctx.Err(); err != nil {
						return nil, err
					}
					id := ent.Name()
					if !ent.IsDir() || !session.ValidID(id) {
						continue
					}
					path, ok := sessionLogIn(d, id)
					if !ok {
						continue
					}
					out = append(out, discovered(path, id, opts, now))
				}
			}
		}
	}
	slices.SortFunc(out, func(a, b agents.HistoryFile) int {
		return cmp.Or(a.ModTime.Compare(b.ModTime), strings.Compare(a.SessionID, b.SessionID))
	})
	return out, nil
}

func discovered(path, id string, opts agents.HistoryDiscoverOptions, now time.Time) agents.HistoryFile {
	f := agents.HistoryFile{SourceSystem: museTool, SessionID: id, Path: path}
	if info, err := os.Lstat(path); err == nil {
		f.ModTime = info.ModTime()
	}
	dir := filepath.Join(filepath.Dir(path), "subagent")
	children := boundChildren(path)
	if entries, err := os.ReadDir(dir); err == nil {
		for _, ent := range entries {
			if ent.IsDir() && session.ValidID(ent.Name()) && !slices.Contains(children, ent.Name()) {
				children = append(children, ent.Name())
			}
		}
	}
	slices.Sort(children)
	for _, id := range children {
		if child, ok := childLog(path, id); ok {
			f.ExtraPaths = append(f.ExtraPaths, child)
			if info, err := os.Lstat(child); err == nil && info.ModTime().After(f.ModTime) {
				f.ModTime = info.ModTime()
			}
			continue
		}
		f.WatchDirs = append(f.WatchDirs, filepath.Join(dir, id))
	}
	window := max(0, opts.ActiveWindow)
	f.Active = !f.ModTime.IsZero() && window > 0 && now.Sub(f.ModTime) < window
	f.OutsideSince = !f.ModTime.IsZero() && !opts.Since.IsZero() && f.ModTime.Before(opts.Since)
	return f
}

func boundChildren(path string) []string {
	f, _, err := openLog(path)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	var out []string
	br := bufio.NewReaderSize(f, 64<<10)
	for {
		line, _, complete, err := readLine(br)
		if err != nil || !complete {
			return out
		}
		if !bytes.Contains(line, []byte(typeChildBound)) {
			continue
		}
		var e envelope
		if json.Unmarshal(line, &e) != nil || !handled(e) || e.PayloadType != typeChildBound {
			continue
		}
		if b, ok := decodeRecord[bound](e.Payload); ok && session.ValidID(b.ChildSessionID) && !slices.Contains(out, b.ChildSessionID) {
			out = append(out, b.ChildSessionID)
		}
	}
}

func validHistoryPath(path, id string) bool {
	return session.ValidID(id) && filepath.Base(path) == sessionFile && filepath.Base(filepath.Dir(path)) == id
}

type counter struct{ n int }

func (c *counter) emit(spool.Event) bool { c.n++; return true }
func (c *counter) touch(string, time.Time, string, []string, map[string]any, bool) bool {
	c.n++
	return true
}

func (Agent) ReadHistory(ctx context.Context, file agents.HistoryFile, opts agents.HistoryReadOptions, emit func(agents.HistorySegment) error) error {
	emit = histmeta.Emit(opts, emit)
	if !validHistoryPath(file.Path, file.SessionID) {
		return fmt.Errorf("muse history: %w", fs.ErrNotExist)
	}
	f, _, err := openLog(file.Path)
	if err != nil {
		return err
	}
	_ = f.Close()
	pre := prescan(file.Path, false, time.Time{})
	if !pre.found {
		return nil
	}
	c := newCursor()
	c.Workspace, c.Branch = filepath.Clean(pre.meta.WorkspaceRoot), pre.branch
	rule := contentRule{prompts: true, tools: true, admit: cachedAdmit(opts.AdmitPath)}
	seg := func() agents.HistorySegment {
		return agents.HistorySegment{SourceSystem: museTool, SessionID: file.SessionID, Cwd: c.Workspace, FallbackBranch: c.Branch}
	}
	if !opts.IncludeSupplemental {
		n := &counter{}
		p := &parser{onLoss: opts.OnLoss, c: c, root: file.SessionID, rule: rule, out: n}
		if _, err := p.sweepAll(ctx, file.Path, &limits{}, nil); err != nil || n.n == 0 {
			return err
		}
		out := seg()
		out.RecordCount = n.n
		return emit(out)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	col := &collector{}
	p := &parser{onLoss: opts.OnLoss, c: c, root: file.SessionID, rule: rule, out: col}
	offsets, frozen := map[string]int64{}, map[string]bool{}
	var emitErr error
	flush := func() {
		if len(col.events) == 0 || emitErr != nil {
			return
		}
		out := seg()
		out.SupplementalLogs, out.RecordCount, out.StreamOffsets = museLogs(col.events), len(col.events), maps.Clone(offsets)
		col.events = nil
		if emitErr = emit(out); emitErr != nil {
			cancel()
		}
	}
	lim := &limits{onLine: func(name string, offset int64, at time.Time) {
		if frozen[name] = frozen[name] || !opts.MaxRecordTime.IsZero() && at.After(opts.MaxRecordTime); !frozen[name] {
			offsets[name] = offset
		}
		if len(col.events) >= historyBatch {
			flush()
		}
	}}
	if _, err := p.sweepAll(ctx, file.Path, lim, nil); err != nil && emitErr == nil {
		return err
	}
	if flush(); emitErr != nil {
		return emitErr
	}
	return ctx.Err()
}
