package antigravity

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/session"
)

var _ agents.HistorySource = Agent{}

func (Agent) SourceSystem() string { return Agent{}.Name() }

func antigravityAppDataDirs() ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	var out []string
	if realDir(filepath.Join(home, ".gemini", "antigravity-cli")) {
		out = append(out, filepath.Join(home, ".gemini", "antigravity-cli"))
	}
	for _, c := range antigravityClients {
		root := os.Getenv(c.HomeEnv)
		if !filepath.IsAbs(root) {
			root = filepath.Join(home, c.Home)
		}
		providers := filepath.Join(root, c.Providers)
		instances, err := os.ReadDir(providers)
		if err != nil {
			continue
		}
		for _, instance := range instances {
			if !instance.IsDir() || instance.Type()&os.ModeSymlink != 0 {
				continue
			}
			ids, err := os.ReadDir(filepath.Join(providers, instance.Name()))
			if err != nil {
				continue
			}
			for _, id := range ids {
				if !id.IsDir() || id.Type()&os.ModeSymlink != 0 {
					continue
				}
				if appData := filepath.Join(providers, instance.Name(), id.Name(), c.AppData); realDir(appData) {
					out = append(out, appData)
				}
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

func realDir(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}

func (Agent) DiscoverHistory(ctx context.Context, opts agents.HistoryDiscoverOptions) ([]agents.HistoryFile, error) {
	if opts.Verify {
		ctx = context.WithValue(ctx, freshRead{}, true)
	}
	appDatas, err := antigravityAppDataDirs()
	if err != nil {
		return nil, err
	}
	now := cmp.Or(opts.Now, time.Now())
	bySession := map[string]agents.HistoryFile{}
	for _, appData := range appDatas {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		files, err := discoverAntigravityAppData(ctx, appData, opts, now)
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			prev, seen := bySession[f.SessionID]
			if !seen || f.ModTime.After(prev.ModTime) || f.ModTime.Equal(prev.ModTime) && f.Path < prev.Path {
				bySession[f.SessionID] = f
			}
		}
	}
	out := make([]agents.HistoryFile, 0, len(bySession))
	for _, f := range bySession {
		out = append(out, f)
	}
	slices.SortFunc(out, func(a, b agents.HistoryFile) int {
		return cmp.Or(a.ModTime.Compare(b.ModTime), strings.Compare(a.SessionID, b.SessionID), strings.Compare(a.Path, b.Path))
	})
	return out, nil
}

func (Agent) ScanUncacheable() bool { return true }

func discoverAntigravityAppData(ctx context.Context, appData string, opts agents.HistoryDiscoverOptions, now time.Time) ([]agents.HistoryFile, error) {
	brain := filepath.Join(appData, "brain")
	info, err := os.Lstat(brain)
	if errors.Is(err, fs.ErrNotExist) || err == nil && !info.IsDir() {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(brain)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, ent := range entries {
		if ent.IsDir() && ent.Type()&os.ModeSymlink == 0 && session.ValidID(ent.Name()) {
			ids = append(ids, ent.Name())
		}
	}
	summaries := readAntigravitySummaries(ctx, appData, ids)
	activeWindow := max(0, opts.ActiveWindow)
	var metaParents map[string]string
	metaParentsLoaded := false
	var out []agents.HistoryFile
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		transcript, unreadable, ok := antigravityHistoryTranscript(filepath.Join(brain, id))
		if !ok {
			continue
		}
		f := agents.HistoryFile{SourceSystem: Agent{}.Name(), SessionID: id, Path: transcript, CompanionReadError: unreadable}
		if unreadable == "" {
			if info, err := os.Lstat(transcript); err == nil {
				f.ModTime = info.ModTime()
			} else {
				f.CompanionReadError = transcript
			}
		}
		switch s, unreadable, err := summaries.lookup(id); {
		case err != nil:
			f.CompanionReadError = cmp.Or(f.CompanionReadError, unreadable)
		case s.parentID != id && session.ValidID(s.parentID):
			f.ParentSessionID = s.parentID
		case len(s.workspaces) == 0 && !s.pbErr:
			if _, hasMeta, _ := readAntigravityMetaCwd(appData, id); !hasMeta {
				if !metaParentsLoaded {
					metaParents = antigravityMetaParents(ctx, appData)
					metaParentsLoaded = true
				}
				if parentID := metaParents[id]; parentID != "" && parentID != id && session.ValidID(parentID) {
					f.ParentSessionID = parentID
				}
			}
		}
		f.Active = !f.ModTime.IsZero() && activeWindow > 0 && now.Sub(f.ModTime) < activeWindow
		f.OutsideSince = !f.ModTime.IsZero() && !opts.Since.IsZero() && f.ModTime.Before(opts.Since)
		out = append(out, f)
	}
	return out, nil
}

func antigravityHistoryTranscript(conversation string) (path, unreadable string, ok bool) {
	cur := conversation
	for _, name := range []string{".system_generated", "logs", antigravityTranscriptName} {
		cur = filepath.Join(cur, name)
		info, err := os.Lstat(cur)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return "", "", false
		case err != nil:
			return filepath.Join(conversation, ".system_generated", "logs", antigravityTranscriptName), cur, true
		case info.Mode()&os.ModeSymlink != 0:
			return "", "", false
		case name == antigravityTranscriptName && !info.Mode().IsRegular():
			return "", "", false
		case name != antigravityTranscriptName && !info.IsDir():
			return "", "", false
		}
	}
	return cur, "", true
}

func antigravityHistoryAppData(transcript, sessionID string) (string, bool) {
	transcript = filepath.Clean(transcript)
	logs := filepath.Dir(transcript)
	generated := filepath.Dir(logs)
	conversation := filepath.Dir(generated)
	brain := filepath.Dir(conversation)
	if filepath.Base(transcript) != antigravityTranscriptName || filepath.Base(logs) != "logs" ||
		filepath.Base(generated) != ".system_generated" || filepath.Base(conversation) != sessionID ||
		filepath.Base(brain) != "brain" || !session.ValidID(sessionID) {
		return "", false
	}
	return filepath.Dir(brain), true
}

func (Agent) HistoryRoots() ([]string, error) { return antigravityAppDataDirs() }

func (Agent) HistorySubtree(name string) bool {
	return name == "brain" || name == "conversations" || name == antigravitySummariesName || strings.HasPrefix(name, antigravitySummariesDBName)
}
