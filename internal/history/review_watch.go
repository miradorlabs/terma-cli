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
	add(string) error
	clean() bool
	close()
}

type sourceWatch struct {
	mu      sync.Mutex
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
			remaining--
			if remaining < 0 || d.Type()&os.ModeSymlink != 0 {
				return fs.ErrInvalid
			}
			return monitor.add(name)
		})
		if err != nil {
			monitor.close()
			return nil
		}
	}
	return w
}

func (w *sourceWatch) unchanged() bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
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
	if !w.watch.clean() {
		w.watch.close()
		w.watch = nil
		return false
	}
	return true
}
