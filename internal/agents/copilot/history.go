package copilot

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/pisession"
	"github.com/miradorlabs/terma-cli/internal/procinfo"
	"github.com/miradorlabs/terma-cli/internal/session"
)

const (
	copilotEventsName    = "events.jsonl"
	copilotWorkspaceName = "workspace.yaml"
	copilotLineMax       = 32 << 20
	copilotChainMax      = 64
	copilotHeadLines     = 16
)

var (
	errCopilotNotDir      = errors.New("copilot history: not a plain folder")
	errCopilotNotFile     = errors.New("copilot history: not a plain file")
	errCopilotMoved       = errors.New("copilot history: a folder or file changed while it was opened")
	errCopilotTooLarge    = errors.New("copilot history: workspace.yaml is larger than terma reads")
	errCopilotLineTooLong = errors.New("copilot history: a line in events.jsonl is over 32 MiB")
	errCopilotChain       = errors.New("copilot history: a rotated journal link is broken")
	errCopilotDetached    = errors.New("copilot history: a detached child session is not uploaded")
	errUnverifiedLineage  = errors.New("copilot history: the session's fork lineage could not be verified")
)

var _ agents.HistorySource = Agent{}

func (Agent) SourceSystem() string { return name }

type copilotWorkspace struct {
	ID         string `yaml:"id"`
	Cwd        string `yaml:"cwd"`
	Name       string `yaml:"name"`
	ClientName string `yaml:"client_name"`
	UpdatedAt  string `yaml:"updated_at"`
}

func copilotSessionsDir() (string, error) {
	home, err := copilotHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "session-state"), nil
}

func (Agent) DiscoverHistory(ctx context.Context, opts agents.HistoryDiscoverOptions) ([]agents.HistoryFile, error) {
	dir, err := copilotSessionsDir()
	if err != nil {
		return nil, err
	}
	root, err := openCopilotRoot(dir)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errCopilotNotDir) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, err
	}
	now := cmp.Or(opts.Now, time.Now())
	var out []agents.HistoryFile
	for _, ent := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		id := ent.Name()
		if strings.HasPrefix(id, ".") || !ent.IsDir() || ent.Type()&os.ModeSymlink != 0 || !session.ValidID(id) {
			continue
		}
		if hf, ok := discoverCopilotSession(root, dir, id, opts, now); ok {
			out = append(out, hf)
		}
	}
	slices.SortFunc(out, func(a, b agents.HistoryFile) int {
		return cmp.Or(a.ModTime.Compare(b.ModTime), strings.Compare(a.SessionID, b.SessionID), strings.Compare(a.Path, b.Path))
	})
	return out, nil
}

func discoverCopilotSession(root *os.Root, rootPath, id string, opts agents.HistoryDiscoverOptions, now time.Time) (agents.HistoryFile, bool) {
	dirPath := filepath.Join(rootPath, id)
	hf := agents.HistoryFile{SourceSystem: name, SessionID: id, Path: filepath.Join(dirPath, copilotEventsName)}
	dir, err := openCopilotDir(root, id)
	if errors.Is(err, errCopilotNotDir) {
		return hf, false
	}
	if err != nil {
		hf.CompanionReadError = dirPath
		return hf, true
	}
	defer func() { _ = dir.Close() }()
	events, err := dir.Lstat(copilotEventsName)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return hf, false
	case err != nil:
		hf.CompanionReadError = hf.Path
		return hf, true
	case events.Mode()&os.ModeSymlink != 0 || !events.Mode().IsRegular():
		return hf, false
	}
	f, info, err := openCopilotFile(dir, copilotEventsName)
	if err != nil {
		hf.CompanionReadError = hf.Path
		return hf, true
	}
	_ = f.Close()
	mod := info.ModTime()
	ws, wsInfo, err := readCopilotWorkspace(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case errors.Is(err, errCopilotNotFile):
		return hf, false
	case err != nil:
		hf.CompanionReadError = filepath.Join(dirPath, copilotWorkspaceName)
		return hf, true
	case ws.ID != "" && ws.ID != id:
		return hf, false
	default:
		hf.ExtraPaths = append(hf.ExtraPaths, filepath.Join(dirPath, copilotWorkspaceName))
		mod = later(mod, wsInfo.ModTime())
	}
	live := copilotLiveLock(dir)
	chain, chainMod, err := copilotChain(dir, id)
	if err != nil {
		hf.CompanionReadError, hf.ExtraPaths = hf.Path, nil
		return hf, true
	}
	for _, p := range chain {
		hf.ExtraPaths = append(hf.ExtraPaths, filepath.Join(dirPath, p))
	}
	hf.ModTime = later(mod, chainMod)
	hf.Active = live || opts.ActiveWindow > 0 && now.Sub(hf.ModTime) < opts.ActiveWindow
	hf.OutsideSince = !opts.Since.IsZero() && hf.ModTime.Before(opts.Since)
	if !hf.Active && !hf.OutsideSince {
		oldest := cmp.Or(firstOf(chain), copilotEventsName)
		if detached, err := copilotDetached(dir, oldest); err != nil || detached {
			return agents.HistoryFile{SourceSystem: name, SessionID: id, Path: hf.Path, CompanionReadError: hf.Path}, true
		}
	}
	return hf, true
}

func firstOf(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func copilotLiveLock(dir *os.Root) bool {
	entries, err := fs.ReadDir(dir.FS(), ".")
	if err != nil {
		return false
	}
	for _, ent := range entries {
		n := ent.Name()
		if !strings.HasPrefix(n, "inuse.") || !strings.HasSuffix(n, ".lock") {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(n, "inuse."), ".lock"))
		if err == nil && pid > 0 && procinfo.Alive(pid) {
			return true
		}
	}
	return false
}

type copilotHead struct {
	Type       string          `json:"type"`
	Checkpoint bool            `json:"checkpoint"`
	Data       json.RawMessage `json:"data"`
}

func copilotChain(dir *os.Root, id string) ([]string, time.Time, error) {
	var chain []string
	var mod time.Time
	seen := map[string]bool{copilotEventsName: true}
	cur := copilotEventsName
	for depth := 0; ; depth++ {
		var link struct {
			PreviousFile string `json:"previousFile"`
			SessionID    string `json:"sessionId"`
		}
		found := false
		err := copilotHeadEach(dir, cur, func(h copilotHead) bool {
			if h.Type == "session.journal_link" {
				found = true
				if json.Unmarshal(h.Data, &link) != nil {
					link.PreviousFile = ""
				}
			}
			return false
		})
		if err != nil {
			return nil, mod, err
		}
		if !found {
			return chain, mod, nil
		}
		prev := link.PreviousFile
		if depth >= copilotChainMax || prev == "" || prev != filepath.Base(prev) || strings.ContainsAny(prev, `/\`) || prev == "." || prev == ".." || seen[prev] || link.SessionID != "" && link.SessionID != id {
			return nil, mod, errCopilotChain
		}
		seen[prev] = true
		f, info, err := openCopilotFile(dir, prev)
		if err != nil {
			return nil, mod, errCopilotChain
		}
		_ = f.Close()
		mod = later(mod, info.ModTime())
		chain = append([]string{prev}, chain...)
		cur = prev
	}
}

func copilotHeadEach(dir *os.Root, file string, fn func(copilotHead) bool) error {
	f, _, err := openCopilotFile(dir, file)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	br := bufio.NewReader(f)
	var scratch []byte
	for range copilotHeadLines {
		line, _, over, rerr := pisession.ReadLineScratch(br, &scratch, copilotLineMax)
		if over {
			return errCopilotLineTooLong
		}
		if line = bytes.TrimSpace(line); len(line) > 0 {
			var h copilotHead
			if json.Unmarshal(line, &h) == nil && !h.Checkpoint && !fn(h) {
				return nil
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return nil
			}
			return rerr
		}
	}
	return nil
}

func copilotDetached(dir *os.Root, file string) (bool, error) {
	detached := false
	err := copilotHeadEach(dir, file, func(h copilotHead) bool {
		if h.Type != "session.start" {
			return true
		}
		var s struct {
			Detached string `json:"detachedFromSpawningParentSessionId"`
		}
		_ = json.Unmarshal(h.Data, &s)
		detached = s.Detached != ""
		return false
	})
	return detached, err
}

func openCopilotRoot(path string) (*os.Root, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, errCopilotNotDir
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	if err := sameCopilotDir(root, info); err != nil {
		_ = root.Close()
		return nil, err
	}
	return root, nil
}

func openCopilotDir(parent *os.Root, name string) (*os.Root, error) {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return nil, errCopilotNotDir
	}
	info, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, errCopilotNotDir
	}
	sub, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	if err := sameCopilotDir(sub, info); err != nil {
		_ = sub.Close()
		return nil, err
	}
	return sub, nil
}

func sameCopilotDir(root *os.Root, want fs.FileInfo) error {
	got, err := root.Stat(".")
	if err != nil {
		return err
	}
	if !got.IsDir() || !os.SameFile(want, got) {
		return errCopilotMoved
	}
	return nil
}

func openCopilotFile(dir *os.Root, name string) (*os.File, fs.FileInfo, error) {
	info, err := dir.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, nil, errCopilotNotFile
	}
	f, err := dir.Open(name)
	if err != nil {
		return nil, nil, err
	}
	got, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !got.Mode().IsRegular() || !os.SameFile(info, got) {
		_ = f.Close()
		return nil, nil, errCopilotMoved
	}
	return f, got, nil
}

func readCopilotWorkspace(dir *os.Root) (copilotWorkspace, fs.FileInfo, error) {
	var w copilotWorkspace
	f, info, err := openCopilotFile(dir, copilotWorkspaceName)
	if err != nil {
		return w, nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, workspaceMaxBytes+1))
	if err != nil {
		return w, nil, err
	}
	if len(b) > workspaceMaxBytes {
		return w, nil, errCopilotTooLarge
	}
	if err := yaml.Unmarshal(b, &w); err != nil {
		return w, nil, err
	}
	return w, info, nil
}

func (Agent) RecheckSingleHistory(ctx context.Context, f agents.HistoryFile, opts agents.HistoryDiscoverOptions) bool {
	dir, err := copilotSessionsDir()
	if err != nil || ctx.Err() != nil {
		return false
	}
	root, err := openCopilotRoot(dir)
	if err != nil {
		return false
	}
	defer func() { _ = root.Close() }()
	now, ok := discoverCopilotSession(root, dir, f.SessionID, opts, opts.Now)
	return ok && !now.Active && now.CompanionReadError == "" && f.Path == now.Path && slices.Equal(f.ExtraPaths, now.ExtraPaths)
}
