package grok

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/pisession"
	"github.com/miradorlabs/terma-cli/internal/session"
)

const (
	grokSummaryName = "summary.json"
	grokUpdatesName = "updates.jsonl"
	grokUsageName   = "usage.json"
	grokMetaName    = "meta.json"
	grokCwdName     = ".cwd"
	grokSubagents   = "subagents"

	grokSummaryMax = 4 << 20
	grokUsageMax   = 16 << 20
	grokCwdMax     = 4 << 10
	grokLineMax    = 32 << 20
)

var (
	errGrokNotDir      = errors.New("grok history: not a plain folder")
	errGrokNotFile     = errors.New("grok history: not a plain file")
	errGrokMoved       = errors.New("grok history: a folder or file changed while it was opened")
	errGrokTooLarge    = errors.New("grok history: a file is larger than terma reads")
	errGrokLineTooLong = errors.New("grok history: a line in updates.jsonl is over 32 MiB")
	errGrokSummary     = errors.New("grok history: summary.json names another session")
)

type grokSummary struct {
	Info struct {
		ID  string `json:"id"`
		Cwd string `json:"cwd"`
	} `json:"info"`
	GeneratedTitle  string   `json:"generated_title"`
	CreatedAt       string   `json:"created_at"`
	UpdatedAt       string   `json:"updated_at"`
	CurrentModelID  string   `json:"current_model_id"`
	GitRootDir      string   `json:"git_root_dir"`
	GitRemotes      []string `json:"git_remotes"`
	HeadBranch      string   `json:"head_branch"`
	SessionKind     string   `json:"session_kind"`
	AgentName       string   `json:"agent_name"`
	ParentSessionID string   `json:"parent_session_id"`
	ForkedAt        string   `json:"forked_at"`
}

func (s grokSummary) subagent() bool { return s.SessionKind == "subagent" }

func (s grokSummary) forked() bool { return s.ParentSessionID != "" || s.ForkedAt != "" }

type grokMeta struct {
	SubagentID      string `json:"subagent_id"`
	ParentSessionID string `json:"parent_session_id"`
	ChildSessionID  string `json:"child_session_id"`
	SubagentType    string `json:"subagent_type"`
	Status          string `json:"status"`
	StartedAt       string `json:"started_at"`
	ChildCwd        string `json:"child_cwd"`
}

func grokSessionsDir() (string, error) {
	home, err := grokHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "sessions"), nil
}

func openGrokRoot(path string) (*os.Root, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, errGrokNotDir
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	if err := sameGrokDir(root, info); err != nil {
		_ = root.Close()
		return nil, err
	}
	return root, nil
}

func openGrokDir(parent *os.Root, name string) (*os.Root, error) {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return nil, errGrokNotDir
	}
	info, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, errGrokNotDir
	}
	sub, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	if err := sameGrokDir(sub, info); err != nil {
		_ = sub.Close()
		return nil, err
	}
	return sub, nil
}

func sameGrokDir(root *os.Root, want fs.FileInfo) error {
	got, err := root.Stat(".")
	if err != nil {
		return err
	}
	if !got.IsDir() || !os.SameFile(want, got) {
		return errGrokMoved
	}
	return nil
}

func openGrokFile(dir *os.Root, name string) (*os.File, fs.FileInfo, error) {
	info, err := dir.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, nil, errGrokNotFile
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
		return nil, nil, errGrokMoved
	}
	return f, got, nil
}

func readGrokFile(dir *os.Root, name string, limit int64) ([]byte, fs.FileInfo, error) {
	f, info, err := openGrokFile(dir, name)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, nil, err
	}
	if int64(len(b)) > limit {
		return nil, nil, errGrokTooLarge
	}
	return b, info, nil
}

func decodeGrokJSON(b []byte, v any) error {
	err := json.Unmarshal(b, v)
	if _, typed := errors.AsType[*json.UnmarshalTypeError](err); typed {
		return nil
	}
	return err
}

func readGrokSummary(dir *os.Root, id string) (grokSummary, fs.FileInfo, error) {
	var s grokSummary
	b, info, err := readGrokFile(dir, grokSummaryName, grokSummaryMax)
	if err != nil {
		return s, nil, err
	}
	if err := decodeGrokJSON(b, &s); err != nil {
		return s, nil, err
	}
	if s.Info.ID != id {
		return s, nil, errGrokSummary
	}
	return s, info, nil
}

func readGrokMeta(dir *os.Root) (grokMeta, fs.FileInfo, error) {
	var m grokMeta
	b, info, err := readGrokFile(dir, grokMetaName, grokSummaryMax)
	if err != nil {
		return m, nil, err
	}
	return m, info, decodeGrokJSON(b, &m)
}

func readGrokCwd(group *os.Root, groupName string) (string, bool) {
	if b, _, err := readGrokFile(group, grokCwdName, grokCwdMax); err == nil {
		if cwd := strings.TrimSpace(string(b)); filepath.IsAbs(cwd) {
			return cwd, true
		}
	}
	if cwd, err := url.PathUnescape(groupName); err == nil && filepath.IsAbs(cwd) && !strings.ContainsRune(cwd, 0) {
		return cwd, false
	}
	return "", false
}

func eachGrokLine(ctx context.Context, f io.Reader, fn func(lineNo int64, line []byte) (bool, error)) error {
	br := bufio.NewReaderSize(f, 64<<10)
	for n := int64(1); ; n++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, over, rerr := pisession.ReadLineBounded(br, grokLineMax)
		if over {
			return errGrokLineTooLong
		}
		if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
			more, err := fn(n, trimmed)
			if err != nil || !more {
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

type grokLocated struct {
	dir     *os.Root
	path    string
	summary grokSummary
	modTime time.Time
}

func (l *grokLocated) close() {
	if l != nil && l.dir != nil {
		_ = l.dir.Close()
	}
}

func locateGrokSession(root *os.Root, rootPath, id string) (*grokLocated, error) {
	if !session.ValidID(id) {
		return nil, fs.ErrNotExist
	}
	groups, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, err
	}
	var best *grokLocated
	for _, g := range groups {
		if !g.IsDir() || g.Type()&os.ModeSymlink != 0 {
			continue
		}
		group, err := openGrokDir(root, g.Name())
		if err != nil {
			best.close()
			return nil, err
		}
		found, err := locateInGroup(group, g.Name(), filepath.Join(rootPath, g.Name()), id)
		_ = group.Close()
		if err != nil {
			best.close()
			return nil, err
		}
		if found == nil {
			continue
		}
		if best == nil || found.modTime.After(best.modTime) || found.modTime.Equal(best.modTime) && found.path < best.path {
			best.close()
			best = found
		} else {
			found.close()
		}
	}
	if best == nil {
		return nil, fs.ErrNotExist
	}
	return best, nil
}

func locateInGroup(group *os.Root, groupName, groupPath, id string) (*grokLocated, error) {
	if _, err := group.Lstat(id); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	dir, err := openGrokDir(group, id)
	if errors.Is(err, errGrokNotDir) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s, info, err := readGrokSummary(dir, id)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errGrokNotFile) {
		_ = dir.Close()
		return nil, nil
	}
	if err != nil {
		_ = dir.Close()
		return nil, err
	}
	if s.Info.Cwd == "" {
		s.Info.Cwd, _ = readGrokCwd(group, groupName)
	}
	mod := info.ModTime()
	if u, err := dir.Lstat(grokUpdatesName); err == nil && u.ModTime().After(mod) {
		mod = u.ModTime()
	}
	return &grokLocated{dir: dir, path: filepath.Join(groupPath, id), summary: s, modTime: mod}, nil
}

func openGrokSessionAt(root *os.Root, rootPath, updatesPath, id string) (*grokLocated, error) {
	rel, err := filepath.Rel(rootPath, filepath.Clean(updatesPath))
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if err != nil || len(parts) != 3 || parts[1] != id || parts[2] != grokUpdatesName {
		return nil, fs.ErrNotExist
	}
	group, err := openGrokDir(root, parts[0])
	if err != nil {
		return nil, err
	}
	defer func() { _ = group.Close() }()
	found, err := locateInGroup(group, parts[0], filepath.Join(rootPath, parts[0]), id)
	if err == nil && found == nil {
		err = fs.ErrNotExist
	}
	return found, err
}
