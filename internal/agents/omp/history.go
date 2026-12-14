package omp

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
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

const (
	ompSourceSystem = name
	ompServiceName  = "oh-my-pi"
	ompTermaScope   = "terma-cli"
)

var ompFilenameRe = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d-\d\d-\d\d-\d{3}Z_(.+)\.jsonl$`)

func (Agent) SourceSystem() string { return ompSourceSystem }

func ompSessionsDirs() ([]string, error) {
	roots, err := pisession.OMPSessionRoots()
	if err != nil {
		return nil, err
	}
	dirs := make([]string, 0, len(roots))
	for _, r := range roots {
		dirs = append(dirs, r.Dir)
	}
	return dirs, nil
}

func (Agent) DiscoverHistory(ctx context.Context, opts agents.HistoryDiscoverOptions) ([]agents.HistoryFile, error) {
	sessionsDirs, err := ompSessionsDirs()
	if err != nil {
		return nil, err
	}
	var piRoots []pisession.Root
	if runtime.GOOS != "windows" {
		piRoots, _ = pisession.PiSessionRoots()
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	activeWindow := max(0, opts.ActiveWindow)

	bySession := map[string]agents.HistoryFile{}
	addFile := func(hf agents.HistoryFile) {
		if prev, exists := bySession[hf.SessionID]; !exists || hf.ModTime.After(prev.ModTime) {
			bySession[hf.SessionID] = hf
		}
	}
	for _, sessionsDir := range sessionsDirs {
		projEntries, err := os.ReadDir(sessionsDir)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, err
		}
		for _, pe := range projEntries {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if !pe.IsDir() || pe.Type()&os.ModeSymlink != 0 {
				continue
			}
			projPath := filepath.Join(sessionsDir, pe.Name())
			shared := pisession.Overlaps(projPath, piRoots)
			entries, err := os.ReadDir(projPath)
			if err != nil {
				continue
			}
			topStems := map[string]bool{}
			for _, ent := range entries {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				if ent.IsDir() || ent.Type()&os.ModeSymlink != 0 || !strings.HasSuffix(ent.Name(), ".jsonl") {
					continue
				}
				mainPath := filepath.Join(projPath, ent.Name())
				info, err := ent.Info()
				if err != nil || !info.Mode().IsRegular() {
					continue
				}
				stem := strings.TrimSuffix(ent.Name(), ".jsonl")
				topStems[stem] = true
				modTime := info.ModTime()
				sid := ompSessionIDFromFilename(ent.Name())
				var parentID string
				inspected, peekErr := pisession.Inspect(mainPath, shared)
				if peekErr == nil && !ompOwns(inspected.Dialect, shared) {
					continue
				}
				hdr := inspected.Header
				if hdr.Type == "session" {
					if !session.ValidID(sid) && session.ValidID(hdr.ID) {
						sid = hdr.ID
					}
					if ref := cmp.Or(strings.TrimSpace(hdr.ParentSession), strings.TrimSpace(hdr.ContinuationOf)); ref != "" {
						parentID = ompParentSessionID(ref)
					}
				}
				if !session.ValidID(sid) {
					continue
				}
				subDir := filepath.Join(projPath, stem)
				extras, watchDirs, seenWatch, extraMod, subErr := findOmpSubagents(ctx, mainPath, sid, subDir, shared)
				if peekErr != nil && !errors.Is(peekErr, fs.ErrNotExist) && subErr == "" {
					subErr = mainPath
				}
				if extraMod.After(modTime) {
					modTime = extraMod
				}
				active := activeWindow > 0 && now.Sub(modTime) < activeWindow
				outside := !opts.Since.IsZero() && modTime.Before(opts.Since)
				addFile(agents.HistoryFile{
					SourceSystem:       ompSourceSystem,
					SessionID:          sid,
					ParentSessionID:    parentID,
					OneWayParent:       parentID != "",
					Path:               mainPath,
					ExtraPaths:         extras,
					WatchDirs:          watchDirs,
					SeenWatchFiles:     seenWatch,
					ModTime:            modTime,
					Active:             active,
					OutsideSince:       outside,
					CompanionReadError: subErr,
				})
			}
			for _, ent := range entries {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				if !ent.IsDir() || ent.Type()&os.ModeSymlink != 0 || topStems[ent.Name()] {
					continue
				}
				orphanParentPath := filepath.Join(projPath, ent.Name()+".jsonl")
				orphanDir := filepath.Join(projPath, ent.Name())
				missingParentID := ompSessionIDFromFilename(ent.Name() + ".jsonl")
				if !session.ValidID(missingParentID) {
					missingParentID = "missing-parent-" + ent.Name()
				}
				for _, hf := range findOrphanOmpSubagents(ctx, orphanParentPath, orphanDir, missingParentID, now, activeWindow, opts.Since, shared) {
					addFile(hf)
				}
			}
		}
	}

	out := make([]agents.HistoryFile, 0, len(bySession))
	for _, hf := range bySession {
		out = append(out, hf)
	}
	slices.SortFunc(out, func(a, b agents.HistoryFile) int {
		return cmp.Or(a.ModTime.Compare(b.ModTime), strings.Compare(a.SessionID, b.SessionID))
	})
	return out, nil
}

type ompSessionHeader = pisession.Header

func ompOwns(d pisession.Dialect, shared bool) bool {
	return d == pisession.DialectOMP || (d == pisession.DialectUnknown && !shared)
}

func ompCompanion(d pisession.Dialect) bool {
	return d != pisession.DialectPi && d != pisession.DialectConflict
}

func findOmpSubagents(ctx context.Context, parentPath, parentID, stemDir string, shared bool) (paths, watchDirs, seenWatch []string, latest time.Time, readErr string) {
	watchDirs = []string{stemDir}
	var walk func(curParent, curParentID, curDir string, depth int)
	walk = func(curParent, curParentID, curDir string, depth int) {
		if depth > 8 || ctx.Err() != nil {
			return
		}
		entries, err := os.ReadDir(curDir)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) && readErr == "" {
				readErr = curDir
			}
			return
		}
		jsonStems := map[string]bool{}
		for _, ent := range entries {
			if ctx.Err() != nil {
				return
			}
			if ent.IsDir() || ent.Type()&os.ModeSymlink != 0 || !strings.HasSuffix(ent.Name(), ".jsonl") {
				continue
			}
			subPath := filepath.Join(curDir, ent.Name())
			if isOmpChangesJournal(subPath, ent.Name()) {
				seenWatch = append(seenWatch, subPath)
				continue
			}
			jsonStems[strings.TrimSuffix(ent.Name(), ".jsonl")] = true
			info, err := ent.Info()
			if err != nil {
				if !errors.Is(err, fs.ErrNotExist) && readErr == "" {
					readErr = subPath
				}
				continue
			}
			if !info.Mode().IsRegular() {
				continue
			}
			inspected, err := pisession.Inspect(subPath, shared)
			if err != nil {
				if !errors.Is(err, fs.ErrNotExist) && readErr == "" {
					readErr = subPath
				}
				continue
			}
			if !ompCompanion(inspected.Dialect) {
				seenWatch = append(seenWatch, subPath)
				continue
			}
			hdr := inspected.Header
			if hdr.Type != "session" || !session.ValidID(hdr.ID) {
				continue
			}
			if !matchesParentSession(subPath, curParent, curParentID, hdr.ParentSession, runtime.GOOS == "windows") {
				seenWatch = append(seenWatch, subPath)
				continue
			}
			paths = append(paths, subPath)
			if info.ModTime().After(latest) {
				latest = info.ModTime()
			}
			nestedDir := strings.TrimSuffix(subPath, ".jsonl")
			watchDirs = append(watchDirs, nestedDir)
			if depth < 8 {
				walk(subPath, hdr.ID, nestedDir, depth+1)
			} else if info, err := os.Stat(nestedDir); (err == nil && info.IsDir() && dirHasJSONLOrErr(ctx, nestedDir, 0)) || (err != nil && !errors.Is(err, fs.ErrNotExist)) {
				if readErr == "" {
					readErr = nestedDir
				}
			}
		}
		for _, ent := range entries {
			if ctx.Err() != nil {
				return
			}
			if !ent.IsDir() || ent.Type()&os.ModeSymlink != 0 || jsonStems[ent.Name()] {
				continue
			}
			orphanSubDir := filepath.Join(curDir, ent.Name())
			if scanForTranscripts(ctx, orphanSubDir, depth+1, isOmpLocalDir(ent.Name(), jsonStems)) && readErr == "" {
				readErr = orphanSubDir
			}
		}
	}
	walk(parentPath, parentID, stemDir, 0)
	sortPathsParentFirst(paths)
	slices.Sort(watchDirs)
	watchDirs = slices.Compact(watchDirs)
	slices.Sort(seenWatch)
	seenWatch = slices.Compact(seenWatch)
	return paths, watchDirs, seenWatch, latest, readErr
}

func findOrphanOmpSubagents(ctx context.Context, expectedParent, dir, missingParentID string, now time.Time, activeWindow time.Duration, since time.Time, shared bool) []agents.HistoryFile {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []agents.HistoryFile
	for _, ent := range entries {
		if ctx.Err() != nil {
			return out
		}
		if ent.IsDir() || ent.Type()&os.ModeSymlink != 0 || !strings.HasSuffix(ent.Name(), ".jsonl") {
			continue
		}
		subPath := filepath.Join(dir, ent.Name())
		info, err := ent.Info()
		if err != nil || !info.Mode().IsRegular() || isOmpChangesJournal(subPath, ent.Name()) {
			continue
		}
		inspected, err := pisession.Inspect(subPath, shared)
		hdr := inspected.Header
		if err != nil || !ompCompanion(inspected.Dialect) || hdr.Type != "session" || !session.ValidID(hdr.ID) {
			continue
		}
		if !matchesParentSession(subPath, expectedParent, missingParentID, hdr.ParentSession, runtime.GOOS == "windows") {
			continue
		}
		modTime := info.ModTime()
		out = append(out, agents.HistoryFile{
			SourceSystem:    ompSourceSystem,
			SessionID:       hdr.ID,
			ParentSessionID: missingParentID,
			Path:            subPath,
			ModTime:         modTime,
			Active:          activeWindow > 0 && now.Sub(modTime) < activeWindow,
			OutsideSince:    !since.IsZero() && modTime.Before(since),
		})
	}
	return out
}

func peekOmpSessionHeader(path string) (ompSessionHeader, error) {
	return pisession.ReadHeader(path)
}

func (Agent) ReadHistory(ctx context.Context, file agents.HistoryFile, opts agents.HistoryReadOptions, emit func(agents.HistorySegment) error) error {
	p := newOmpHistoryParser(file.SessionID, opts.IncludeSupplemental, emit)
	p.onLoss = opts.OnLoss
	p.metaOnly = opts.ScanOnly
	pathToID := map[string]string{}

	isSubagent := false
	if file.ParentSessionID != "" && !file.OneWayParent {
		if hdr, err := peekOmpSessionHeader(file.Path); err == nil && hdr.Type == "session" &&
			matchesParentSession(file.Path, filepath.Dir(file.Path)+".jsonl", file.ParentSessionID, hdr.ParentSession, runtime.GOOS == "windows") {
			isSubagent = true
		}
	}
	if err := p.readFile(ctx, file.Path, file.SessionID, file.ParentSessionID, "", isSubagent); err != nil {
		return err
	}
	if p.curSessionID != "" {
		pathToID[filepath.Clean(file.Path)] = p.curSessionID
	}

	extras := slices.Clone(file.ExtraPaths)
	sortPathsParentFirst(extras)
	for _, subPath := range extras {
		if err := ctx.Err(); err != nil {
			return err
		}
		parentPath := filepath.Dir(subPath) + ".jsonl"
		parentID := cmp.Or(pathToID[filepath.Clean(parentPath)], ompSessionIDFromFilename(filepath.Base(parentPath)))
		if parentID == "" {
			if hdr, err := peekOmpSessionHeader(parentPath); err == nil && session.ValidID(hdr.ID) {
				parentID = hdr.ID
			}
		}
		parentID = cmp.Or(parentID, file.SessionID)
		agentID := strings.TrimSuffix(filepath.Base(subPath), ".jsonl")
		if err := p.readFile(ctx, subPath, "", parentID, agentID, true); err != nil {
			return err
		}
		if p.curSessionID != "" {
			pathToID[filepath.Clean(subPath)] = p.curSessionID
		}
	}
	return nil
}

func readOmpJSONLLines(ctx context.Context, path string, handle func(line []byte) error) error {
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
	br := bufio.NewReaderSize(f, 64<<10)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, over, rerr := pisession.ReadLineBounded(br, ompLineMax)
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

const ompLineMax = 64 << 20

var errLineTooLong = errors.New("a session line is larger than terma reads")

var _ agents.HistorySource = Agent{}
