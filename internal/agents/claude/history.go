package claude

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/pisession"
	"github.com/miradorlabs/terma-cli/internal/session"
)

const claudeSourceSystem = "claude"

const (
	claudePeekLineMax = 1 << 20
	claudeLineMax     = 64 << 20
)

var errLineTooLong = errors.New("a transcript line is larger than terma reads")

func (Agent) SourceSystem() string { return claudeSourceSystem }

func claudeProjectsDir() (string, error) {
	cfgPath, err := (exporter{}).ConfigPath()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(cfgPath), "projects"), nil
}

func (Agent) DiscoverHistory(ctx context.Context, opts agents.HistoryDiscoverOptions) ([]agents.HistoryFile, error) {
	projectsDir, err := claudeProjectsDir()
	if err != nil {
		return nil, err
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	activeWindow := max(0, opts.ActiveWindow)
	projEntries, err := os.ReadDir(projectsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}

	bySession := map[string]agents.HistoryFile{}
	var unreadable []agents.HistoryFile
	noteUnreadable := func(path string) {
		h := sha256.Sum256([]byte(path))
		unreadable = append(unreadable, agents.HistoryFile{SourceSystem: claudeSourceSystem, SessionID: fmt.Sprintf("unreadable-%x", h[:8]), Path: path, ModTime: now, OutsideSince: !opts.Since.IsZero() && now.Before(opts.Since), CompanionReadError: path})
	}
	for _, pe := range projEntries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !pe.IsDir() || pe.Type()&os.ModeSymlink != 0 {
			continue
		}
		projPath := filepath.Join(projectsDir, pe.Name())
		entries, err := os.ReadDir(projPath)
		if err != nil {
			if opts.Verify {
				noteUnreadable(projPath)
			}
			continue
		}
		for _, ent := range entries {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if ent.IsDir() || ent.Type()&os.ModeSymlink != 0 || !strings.HasSuffix(ent.Name(), ".jsonl") {
				continue
			}
			mainPath := filepath.Join(projPath, ent.Name())
			info, err := ent.Info()
			if err != nil && opts.Verify {
				noteUnreadable(mainPath)
			}
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			stem := strings.TrimSuffix(ent.Name(), ".jsonl")
			modTime := info.ModTime()
			subDir := filepath.Join(projPath, stem, "subagents")
			extras, extraMod, subErr := findClaudeSubagents(subDir)
			if extraMod.After(modTime) {
				modTime = extraMod
			}
			active := activeWindow > 0 && now.Sub(modTime) < activeWindow
			outside := !opts.Since.IsZero() && modTime.Before(opts.Since)
			sid := stem
			if !session.ValidID(sid) && !outside && !active {
				if parsed := peekClaudeSessionID(mainPath); parsed != "" {
					sid = parsed
				}
			}
			if !session.ValidID(sid) {
				continue
			}
			hf := agents.HistoryFile{
				SourceSystem:       claudeSourceSystem,
				SessionID:          sid,
				Path:               mainPath,
				ExtraPaths:         extras,
				WatchDirs:          []string{subDir},
				ModTime:            modTime,
				Active:             active,
				OutsideSince:       outside,
				CompanionReadError: subErr,
			}
			if opts.Verify {
				for _, sub := range extras {
					hf.OptionalPaths = append(hf.OptionalPaths, strings.TrimSuffix(sub, ".jsonl")+".meta.json")
				}
			}
			if prev, exists := bySession[sid]; exists && opts.Verify {
				hf.Ambiguous = true
				prev.Ambiguous = true
				bySession[sid] = prev
			}
			if prev, exists := bySession[sid]; !exists || hf.ModTime.After(prev.ModTime) {
				bySession[sid] = hf
			}
		}
	}

	out := unreadable
	for _, hf := range bySession {
		out = append(out, hf)
	}
	slices.SortFunc(out, func(a, b agents.HistoryFile) int {
		return cmp.Or(a.ModTime.Compare(b.ModTime), strings.Compare(a.SessionID, b.SessionID))
	})
	return out, nil
}

func findClaudeSubagents(dir string) ([]string, time.Time, string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, time.Time{}, ""
		}
		return nil, time.Time{}, dir
	}
	var paths []string
	var latest time.Time
	readErr := ""
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".jsonl") {
			continue
		}
		if ent.Type()&os.ModeSymlink != 0 {
			continue
		}
		info, err := ent.Info()
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) && readErr == "" {
				readErr = filepath.Join(dir, ent.Name())
			}
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		paths = append(paths, filepath.Join(dir, ent.Name()))
		if info.ModTime().After(latest) {
			latest = info.ModTime()
		}
	}
	slices.Sort(paths)
	return paths, latest, readErr
}

func peekClaudeSessionID(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	br := bufio.NewReader(f)
	for range 64 {
		line, over, err := pisession.ReadLineBounded(br, claudePeekLineMax)
		if over {
			return ""
		}
		if len(line) > 0 {
			var rec struct {
				SessionID string `json:"sessionId"`
			}
			if json.Unmarshal(line, &rec) == nil && session.ValidID(rec.SessionID) {
				return rec.SessionID
			}
		}
		if err != nil {
			break
		}
	}
	return ""
}

func (Agent) ReadHistory(ctx context.Context, file agents.HistoryFile, opts agents.HistoryReadOptions, emit func(agents.HistorySegment) error) error {
	p := newClaudeHistoryParser(file.SessionID, emit)
	p.onLoss = opts.OnLoss
	p.activity = opts.Activity
	p.observeFile = opts.ObserveFile
	p.scanOnly = opts.ScanOnly
	if err := p.readFile(ctx, file.Path, ""); err != nil {
		return err
	}
	for _, subPath := range file.ExtraPaths {
		if err := ctx.Err(); err != nil {
			return err
		}
		agentID := claudeSubagentIDFromPath(subPath)
		if !opts.ScanOnly {
			p.loadSubagentMeta(subPath, agentID)
		}
		if err := p.readFile(ctx, subPath, agentID); err != nil {
			return err
		}
		if err := p.flushPendingCall(); err != nil {
			return err
		}
		if !opts.ScanOnly {
			p.bytes.Delete(agentID)
		}
	}
	return p.finish()
}

func claudeSubagentIDFromPath(path string) string {
	base := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	return strings.TrimPrefix(base, "agent-")
}

var _ agents.HistorySource = Agent{}

func readJSONLLines(ctx context.Context, path string, observe func(string, io.Reader) io.Reader, handle func(line []byte) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	var input io.Reader = f
	if observe != nil {
		input = observe(path, f)
	}
	br := bufio.NewReaderSize(input, 64<<10)
	var scratch []byte
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, _, over, rerr := pisession.ReadLineScratch(br, &scratch, claudeLineMax)
		if over {
			return fmt.Errorf("%s: %w", path, errLineTooLong)
		}
		if len(line) > 0 {
			if err := handle(line); err != nil {
				return err
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return nil
			}
			return rerr
		}
	}
}

func (Agent) HistoryProofSource() {}
