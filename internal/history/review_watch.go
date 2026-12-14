package history

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

type historyRoots interface {
	HistoryRoots() ([]string, error)
}

type treeWatch interface {
	add(string, fs.DirEntry) error
	clean() bool
	close()
}

type sourceWatch struct {
	mu      sync.Mutex
	current *familyIndex
	paths   []string
	initial []os.FileInfo
	roots   historyRoots
	watch   treeWatch
}

func (p *inventory) watchSources(ctx context.Context) func() {
	p.watches = map[string]*sourceWatch{}
	before := p.opts.BeforeDiscover
	p.opts.BeforeDiscover = func(sources []agents.HistorySource) error {
		if before != nil {
			if err := before(sources); err != nil {
				return err
			}
		}
		for _, src := range sources {
			if roots, ok := src.(historyRoots); ok && p.watches[src.SourceSystem()] == nil {
				p.watches[src.SourceSystem()] = watchRoots(ctx, roots)
			}
		}
		return ctx.Err()
	}
	return func() {
		for _, w := range p.watches {
			if w != nil && w.watch != nil {
				w.watch.close()
			}
		}
	}
}

func watchRoots(ctx context.Context, roots historyRoots) *sourceWatch {
	paths, err := roots.HistoryRoots()
	if err != nil || len(paths) == 0 {
		return nil
	}
	monitor := newTreeWatch()
	if monitor == nil {
		return nil
	}
	w := &sourceWatch{paths: paths, roots: roots, watch: monitor}
	filter, scoped := roots.(interface{ HistorySubtree(string) bool })
	remaining := 32768
	for _, path := range paths {
		info, err := os.Lstat(path)
		w.initial = append(w.initial, info)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || !info.IsDir() {
			monitor.close()
			return nil
		}
		err = filepath.WalkDir(path, func(name string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if scoped && filepath.Dir(name) == path && !filter.HistorySubtree(d.Name()) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				remaining--
			}
			if remaining < 0 || d.Type()&os.ModeSymlink != 0 {
				return fs.ErrInvalid
			}
			return monitor.add(name, d)
		})
		if err != nil {
			monitor.close()
			return nil
		}
	}
	return w
}

func (w *sourceWatch) unchanged() bool {
	if w.watch == nil {
		return false
	}
	paths, err := w.roots.HistoryRoots()
	if err != nil || !slices.Equal(paths, w.paths) {
		return false
	}
	for i, path := range paths {
		cur, err := os.Lstat(path)
		if w.initial[i] == nil && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || w.initial[i] == nil || !os.SameFile(cur, w.initial[i]) {
			return false
		}
	}
	return w.watch.clean()
}

func (w *sourceWatch) snapshot(ctx context.Context, src agents.HistorySource, opts agents.HistoryDiscoverOptions, initial *familyIndex) *familyIndex {
	if w != nil {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.unchanged() {
			if w.current != nil {
				return w.current
			}
			return initial
		}
		if w.watch != nil {
			w.watch.close()
			w.watch = nil
			if next := watchRoots(ctx, w.roots); next != nil {
				w.paths, w.initial, w.watch = next.paths, next.initial, next.watch
			}
		}
	}
	files, err := src.DiscoverHistory(ctx, opts)
	if err != nil {
		if w != nil && w.watch != nil {
			w.watch.close()
			w.watch = nil
		}
		return nil
	}
	current := newFamilyIndex(files)
	if w != nil && w.watch != nil {
		w.current = current
	}
	return current
}
