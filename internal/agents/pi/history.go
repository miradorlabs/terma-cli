package pi

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/pisession"
	"github.com/miradorlabs/terma-cli/internal/session"
)

var filenameRe = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d-\d\d-\d\d-\d{3}Z_(.+)\.jsonl$`)

var errBadHeader = errors.New("the Pi transcript's session header cannot be read")

var errSessionChanged = errors.New("the Pi transcript names another session than it did when it was found")

func (Agent) SourceSystem() string { return name }

func (Agent) DiscoverHistory(ctx context.Context, opts agents.HistoryDiscoverOptions) ([]agents.HistoryFile, error) {
	if runtime.GOOS == "windows" {
		return nil, nil
	}
	roots, err := pisession.PiSessionRoots()
	if err != nil {
		return nil, err
	}
	ompRoots, _ := pisession.OMPSessionRoots()
	d := discovery{opts: opts, ompRoots: ompRoots, now: cmp.Or(opts.Now, time.Now()), found: map[string]agents.HistoryFile{}}
	for _, root := range roots {
		if root.Flat {
			if err := d.scan(ctx, root.Dir, root.Shared || pisession.Overlaps(root.Dir, ompRoots)); err != nil {
				return nil, err
			}
			continue
		}
		projects, err := os.ReadDir(root.Dir)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, err
		}
		for _, pe := range projects {
			if !pe.IsDir() || pe.Type()&os.ModeSymlink != 0 {
				continue
			}
			dir := filepath.Join(root.Dir, pe.Name())
			if err := d.scan(ctx, dir, pisession.Overlaps(dir, ompRoots)); err != nil {
				return nil, err
			}
		}
	}
	out := slices.Collect(maps.Values(d.found))
	slices.SortFunc(out, func(a, b agents.HistoryFile) int {
		return cmp.Or(a.ModTime.Compare(b.ModTime), strings.Compare(a.SessionID, b.SessionID))
	})
	return out, nil
}

type discovery struct {
	opts     agents.HistoryDiscoverOptions
	ompRoots []pisession.Root
	now      time.Time
	found    map[string]agents.HistoryFile
}

func (d *discovery) scan(ctx context.Context, dir string, shared bool) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	for _, ent := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if ent.IsDir() || ent.Type()&os.ModeSymlink != 0 || !strings.HasSuffix(ent.Name(), ".jsonl") {
			continue
		}
		info, err := ent.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		path := filepath.Join(dir, ent.Name())
		hf := agents.HistoryFile{SourceSystem: name, Path: path, ModTime: info.ModTime()}
		inspected, err := pisession.Inspect(path, shared)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil:
			if pisession.IsOMPProjectDir(dir, d.ompRoots) {
				continue
			}
			hf.SessionID = fallbackID(ent.Name())
			hf.CompanionReadError = path
		case inspected.Dialect == pisession.DialectPi || (inspected.Dialect == pisession.DialectUnknown && !shared):
			hf.SessionID = inspected.Header.ID
			if inspected.Header.Type != "session" {
				continue
			}
			hf.CacheToken = forkCacheToken(inspected.Header.ParentSession)
		default:
			continue
		}
		if !session.ValidID(hf.SessionID) {
			continue
		}
		hf.Active = d.opts.ActiveWindow > 0 && d.now.Sub(hf.ModTime) < d.opts.ActiveWindow
		hf.OutsideSince = !d.opts.Since.IsZero() && hf.ModTime.Before(d.opts.Since)
		if prev, ok := d.found[hf.SessionID]; !ok || hf.ModTime.After(prev.ModTime) {
			d.found[hf.SessionID] = hf
		}
	}
	return nil
}

func fallbackID(base string) string {
	if m := filenameRe.FindStringSubmatch(base); len(m) == 2 {
		return m[1]
	}
	return strings.TrimSuffix(base, ".jsonl")
}

func (Agent) ReadHistory(ctx context.Context, file agents.HistoryFile, opts agents.HistoryReadOptions, emit func(agents.HistorySegment) error) error {
	f, err := os.Open(file.Path)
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
	home, _ := os.UserHomeDir()
	p := &parser{
		sessionID:   file.SessionID,
		home:        home,
		fallbackMs:  float64(info.ModTime().UnixMilli()),
		supplements: opts.IncludeSupplemental,
		metaOnly:    opts.ScanOnly,
		emit:        emit,
		nodes:       map[string]*piNode{},
		pending:     map[pendingKey]pendingTool{},
	}
	br := bufio.NewReaderSize(f, 64<<10)
	header := false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, over, rerr := pisession.ReadLineBounded(br, maxLine)
		if opts.OnLoss != nil && (over || len(bytes.TrimSpace(line)) > 0 && !json.Valid(line)) {
			opts.OnLoss()
		}
		if trimmed := bytes.TrimSpace(line); !over && len(trimmed) > 0 && trimmed[0] == '{' {
			if !header {
				if header, err = p.start(ctx, trimmed); err != nil {
					return err
				}
			} else if e, ok := decodeEntry(trimmed, opts.OnLoss); ok {
				if err := p.handle(e); err != nil {
					return err
				}
			}
		}
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) {
				return rerr
			}
			break
		}
	}
	return p.flush()
}

func (p *parser) start(ctx context.Context, line []byte) (bool, error) {
	var hdr struct {
		Type          string          `json:"type"`
		ID            string          `json:"id"`
		Cwd           string          `json:"cwd"`
		ParentSession json.RawMessage `json:"parentSession"`
		Timestamp     json.RawMessage `json:"timestamp"`
	}
	err := json.Unmarshal(line, &hdr)
	if hdr.Type != "session" {
		return false, nil
	}
	parent, ok := jsonString(hdr.ParentSession)
	if err != nil || !ok {
		return false, errBadHeader
	}
	if hdr.ID != p.sessionID {
		return false, errSessionChanged
	}
	p.cwd = hdr.Cwd
	headerMs, timeOK := parseMs(hdr.Timestamp)
	if timeOK {
		p.headerMs, p.fallbackMs = headerMs, headerMs
	}
	if parent != "" {
		prov, err := loadForkProvenance(ctx, parent, timeOK)
		if err != nil {
			return false, err
		}
		p.fork = prov
	}
	return true, nil
}

var _ agents.HistorySource = Agent{}

func (Agent) SelfContainedHistory() bool { return true }
