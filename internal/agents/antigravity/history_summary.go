package antigravity

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/session"
)

const (
	antigravitySummariesName     = "jetbox_summaries_proto.pb"
	antigravitySummariesMaxBytes = 64 << 20
	antigravitySummaryRetries    = 2
	antigravitySummaryBackoff    = 25 * time.Millisecond
)

type antigravityWorkspace struct {
	folder, repoURL, branch string
}

type antigravitySummary struct {
	workspaces []antigravityWorkspace
	parentID   string
	agentName  string
	pbErr      bool
}

type cachedSummaries struct {
	size      int64
	modTime   time.Time
	summaries map[string]antigravitySummary
}

var antigravitySummaryCache = struct {
	sync.Mutex
	byPath map[string]cachedSummaries
}{byPath: map[string]cachedSummaries{}}

type antigravitySummaries struct {
	dbPath, pbPath string
	db             map[string]antigravitySummary
	dbErr          error
	pb             func() (func(id string) (antigravitySummary, bool), error)
}

func readAntigravitySummaries(ctx context.Context, appData string, ids []string) antigravitySummaries {
	s := antigravitySummaries{
		dbPath: filepath.Join(appData, antigravitySummariesDBName),
		pbPath: filepath.Join(appData, antigravitySummariesName),
	}
	s.db, s.dbErr = readAntigravitySummariesDB(ctx, s.dbPath, ids)
	s.pb = sync.OnceValues(func() (func(id string) (antigravitySummary, bool), error) {
		return readAntigravitySummariesPB(s.pbPath)
	})
	return s
}

func (s antigravitySummaries) lookup(id string) (antigravitySummary, string, error) {
	if s.dbErr != nil {
		return antigravitySummary{}, s.dbPath, s.dbErr
	}
	summary, inDB := s.db[id]
	if inDB && len(summary.workspaces) > 0 {
		return summary, "", nil
	}
	summaryOf, err := s.pb()
	switch {
	case err != nil && inDB:
		summary.pbErr = true
		return summary, "", nil
	case err != nil:
		return antigravitySummary{}, s.pbPath, err
	}
	fromPB, ok := summaryOf(id)
	switch {
	case !inDB:
		return fromPB, "", nil
	case ok:
		if len(summary.workspaces) == 0 {
			summary.workspaces = fromPB.workspaces
		}
		summary.parentID = cmp.Or(summary.parentID, fromPB.parentID)
		summary.agentName = cmp.Or(summary.agentName, fromPB.agentName)
	}
	return summary, "", nil
}

func readAntigravitySummariesPB(path string) (func(id string) (antigravitySummary, bool), error) {
	var lastErr error
	for attempt := 0; attempt <= antigravitySummaryRetries; attempt++ {
		if attempt > 0 {
			time.Sleep(antigravitySummaryBackoff)
		}
		summaries, size, modTime, err := loadAntigravitySummaries(path)
		if err == nil {
			return func(id string) (antigravitySummary, bool) {
				s, ok := summaries[id]
				return s, ok
			}, nil
		}
		if errors.Is(err, fs.ErrNotExist) {
			return func(string) (antigravitySummary, bool) { return antigravitySummary{}, false }, nil
		}
		lastErr = err
		info, statErr := os.Lstat(path)
		if statErr != nil || info.Size() == size && info.ModTime().Equal(modTime) {
			break
		}
	}
	return nil, lastErr
}

func loadAntigravitySummaries(path string) (map[string]antigravitySummary, int64, time.Time, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|hookrun.EvidenceOpenFlags, 0)
	if err != nil {
		return nil, 0, time.Time{}, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, 0, time.Time{}, err
	}
	if !info.Mode().IsRegular() {
		return nil, 0, time.Time{}, errors.New("summaries are not a regular file")
	}
	size, modTime := info.Size(), info.ModTime()
	antigravitySummaryCache.Lock()
	hit, ok := antigravitySummaryCache.byPath[path]
	antigravitySummaryCache.Unlock()
	if ok && hit.size == size && hit.modTime.Equal(modTime) {
		return hit.summaries, size, modTime, nil
	}
	b, err := io.ReadAll(io.LimitReader(f, antigravitySummariesMaxBytes+1))
	if err != nil {
		return nil, size, modTime, err
	}
	if len(b) > antigravitySummariesMaxBytes {
		return nil, size, modTime, errors.New("summaries are too long")
	}
	if int64(len(b)) != size {
		return nil, size, modTime, errors.New("summaries changed while read")
	}
	summaries, err := parseAntigravitySummaries(b)
	if err != nil {
		return nil, size, modTime, err
	}
	antigravitySummaryCache.Lock()
	antigravitySummaryCache.byPath[path] = cachedSummaries{size: size, modTime: modTime, summaries: summaries}
	antigravitySummaryCache.Unlock()
	return summaries, size, modTime, nil
}

func eachProtoField(b []byte, fn func(num protowire.Number, typ protowire.Type, v []byte) error) error {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return fmt.Errorf("summaries: %w", protowire.ParseError(n))
		}
		b = b[n:]
		if typ == protowire.BytesType {
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return fmt.Errorf("summaries: %w", protowire.ParseError(m))
			}
			if err := fn(num, typ, v); err != nil {
				return err
			}
			b = b[m:]
			continue
		}
		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			return fmt.Errorf("summaries: %w", protowire.ParseError(m))
		}
		b = b[m:]
	}
	return nil
}

func protoStrings(b []byte, want ...protowire.Number) (map[protowire.Number][]byte, error) {
	out := map[protowire.Number][]byte{}
	err := eachProtoField(b, func(num protowire.Number, _ protowire.Type, v []byte) error {
		for _, w := range want {
			if num == w {
				out[num] = v
			}
		}
		return nil
	})
	return out, err
}

func parseAntigravitySummaries(b []byte) (map[string]antigravitySummary, error) {
	out := map[string]antigravitySummary{}
	err := eachProtoField(b, func(num protowire.Number, _ protowire.Type, entry []byte) error {
		if num != 1 {
			return nil
		}
		fields, err := protoStrings(entry, 1, 2)
		if err != nil {
			return err
		}
		id := string(fields[1])
		if !session.ValidID(id) {
			return nil
		}
		s, err := parseAntigravitySummary(fields[2])
		if err != nil {
			return err
		}
		out[id] = s
		return nil
	})
	return out, err
}

func parseAntigravitySummary(b []byte) (antigravitySummary, error) {
	var s antigravitySummary
	var metaWorkspaces []antigravityWorkspace
	fallbackURI := ""
	err := eachProtoField(b, func(num protowire.Number, _ protowire.Type, v []byte) error {
		switch num {
		case 9:
			w, err := parseAntigravityWorkspace(v)
			if err != nil {
				return err
			}
			s.workspaces = append(s.workspaces, w)
		case 17:
			return eachProtoField(v, func(num protowire.Number, _ protowire.Type, mv []byte) error {
				switch num {
				case 1:
					w, err := parseAntigravityWorkspace(mv)
					if err != nil {
						return err
					}
					metaWorkspaces = append(metaWorkspaces, w)
				case 5:
					s.parentID = string(mv)
				case 7:
					fallbackURI = string(mv)
				case 8:
					agent, err := protoStrings(mv, 1)
					if err != nil {
						return err
					}
					s.agentName = string(agent[1])
				}
				return nil
			})
		}
		return nil
	})
	if err != nil {
		return antigravitySummary{}, err
	}
	switch {
	case len(s.workspaces) > 0:
	case len(metaWorkspaces) > 0:
		s.workspaces = metaWorkspaces
	case fallbackURI != "":
		s.workspaces = []antigravityWorkspace{{folder: parseFileURI(fallbackURI)}}
	}
	return s, nil
}

func parseAntigravityWorkspace(b []byte) (antigravityWorkspace, error) {
	fields, err := protoStrings(b, 1, 3, 4)
	if err != nil {
		return antigravityWorkspace{}, err
	}
	w := antigravityWorkspace{folder: parseFileURI(string(fields[1])), branch: string(fields[4])}
	if fields[3] != nil {
		repo, err := protoStrings(fields[3], 2)
		if err != nil {
			return antigravityWorkspace{}, err
		}
		w.repoURL = string(repo[2])
	}
	return w, nil
}

func parseFileURI(uri string) string {
	if uri == "" {
		return ""
	}
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return ""
	}
	if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
		return ""
	}
	p := u.Path
	if len(p) >= 3 && p[0] == '/' && p[2] == ':' && isDriveLetter(p[1]) {
		p = p[1:]
	}
	p = filepath.FromSlash(p)
	if !filepath.IsAbs(p) {
		return ""
	}
	return p
}

func isDriveLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

type antigravityPlace struct {
	cwd, repoURL, branch string
}

func resolveSummaryWorkspace(s antigravitySummary) (antigravityPlace, bool) {
	var distinct []antigravityWorkspace
	for _, w := range s.workspaces {
		if w.folder == "" || slices.Contains(strings.Split(filepath.ToSlash(w.folder), "/"), "..") {
			return antigravityPlace{}, false
		}
		w.folder = filepath.Clean(w.folder)
		known := false
		for _, d := range distinct {
			if d.folder == w.folder {
				if d.repoURL != w.repoURL {
					return antigravityPlace{}, false
				}
				known = true
			}
		}
		if !known {
			distinct = append(distinct, w)
		}
	}
	switch len(distinct) {
	case 0:
		return antigravityPlace{}, false
	case 1:
	default:
		first := gitx.RepositoryID(distinct[0].repoURL)
		for _, w := range distinct {
			origin := gitx.RepositoryID(w.repoURL)
			if config.Owner(origin) == "" || !strings.EqualFold(origin, first) || !workspaceOnDiskIs(w.folder, first) {
				return antigravityPlace{}, false
			}
		}
	}
	w := distinct[0]
	place := antigravityPlace{cwd: w.folder, repoURL: w.repoURL}
	if w.branch != "HEAD" {
		place.branch = w.branch
	}
	return place, true
}

func workspaceOnDiskIs(folder, origin string) bool {
	info, err := os.Stat(folder)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		_, lerr := os.Lstat(folder)
		return errors.Is(lerr, fs.ErrNotExist)
	case err != nil || !info.IsDir():
		return false
	}
	dir, ok := gitx.ResolveFolderFS(folder)
	if !ok {
		return false
	}
	_, gitDir, place := gitx.PlaceFolderFS(dir)
	if place != gitx.InCheckout {
		return false
	}
	onDisk, _ := gitx.OriginFS(gitDir)
	return strings.EqualFold(onDisk, origin)
}
