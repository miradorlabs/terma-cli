package sqliteread

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"sync"
)

type FileKey struct {
	Size       int64 `json:"size"`
	ModNano    int64 `json:"mod_nano"`
	WALExists  bool  `json:"wal_exists,omitempty"`
	WALSize    int64 `json:"wal_size,omitempty"`
	WALModNano int64 `json:"wal_mod_nano,omitempty"`
}

func StatKey(path string, checkWAL bool) (FileKey, bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return FileKey{}, false, nil
	}
	if err != nil {
		return FileKey{}, false, err
	}
	if !info.Mode().IsRegular() {
		return FileKey{}, false, ErrNotRegular
	}
	key := FileKey{Size: info.Size(), ModNano: info.ModTime().UnixNano()}
	if checkWAL {
		wal, err := os.Lstat(path + "-wal")
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return FileKey{}, false, err
		case !wal.Mode().IsRegular():
			return FileKey{}, false, ErrNotRegular
		default:
			key.WALExists = true
			key.WALSize = wal.Size()
			key.WALModNano = wal.ModTime().UnixNano()
		}
	}
	return key, true, nil
}

type cacheEntry[T any] struct {
	key FileKey
	val T
	seq uint64
}

type cacheCall[T any] struct {
	done chan struct{}
	key  FileKey
	val  T
	err  error
}

type SnapshotCache[T any] struct {
	mu       sync.Mutex
	max      int
	nextSeq  uint64
	entries  map[string]cacheEntry[T]
	inflight map[string]*cacheCall[T]
}

func NewSnapshotCache[T any](maxEntries int) *SnapshotCache[T] {
	if maxEntries < 1 {
		maxEntries = 1
	}
	return &SnapshotCache[T]{
		max:      maxEntries,
		entries:  map[string]cacheEntry[T]{},
		inflight: map[string]*cacheCall[T]{},
	}
}

func (c *SnapshotCache[T]) GetOrLoad(ctx context.Context, path string, checkWAL bool, load func(context.Context) (T, error)) (T, bool, error) {
	var zero T
	preKey, exists, err := StatKey(path, checkWAL)
	if err != nil || !exists {
		return zero, false, err
	}
	for {
		c.mu.Lock()
		if ent, ok := c.entries[path]; ok && ent.key == preKey {
			c.nextSeq++
			ent.seq = c.nextSeq
			c.entries[path] = ent
			c.mu.Unlock()
			return ent.val, true, nil
		}
		if call, loading := c.inflight[path]; loading && call.key == preKey {
			c.mu.Unlock()
			select {
			case <-call.done:
				if call.err == nil {
					return call.val, true, nil
				}
				if ctx.Err() != nil {
					return zero, false, ctx.Err()
				}
				if errors.Is(call.err, context.Canceled) || errors.Is(call.err, context.DeadlineExceeded) {
					continue
				}
				if errors.Is(call.err, fs.ErrNotExist) {
					return zero, false, nil
				}
				return zero, false, call.err
			case <-ctx.Done():
				return zero, false, ctx.Err()
			}
		}
		call := &cacheCall[T]{done: make(chan struct{}), key: preKey}
		c.inflight[path] = call
		c.mu.Unlock()

		val, loadErr := c.runLoad(ctx, path, checkWAL, preKey, call, load)

		if errors.Is(loadErr, fs.ErrNotExist) {
			return zero, false, nil
		}
		if loadErr != nil {
			return zero, false, loadErr
		}
		return val, true, nil
	}
}

func (c *SnapshotCache[T]) runLoad(ctx context.Context, path string, checkWAL bool, preKey FileKey, call *cacheCall[T], load func(context.Context) (T, error)) (val T, loadErr error) {
	completed := false
	defer func() {
		shouldCache := false
		if completed && loadErr == nil {
			if postKey, postExists, postErr := StatKey(path, checkWAL); postErr == nil && postExists && postKey == preKey {
				shouldCache = true
			}
		}
		if !completed {
			call.err = context.Canceled
		} else {
			call.val, call.err = val, loadErr
		}
		c.mu.Lock()
		if cur, ok := c.inflight[path]; ok && cur == call {
			delete(c.inflight, path)
		}
		if shouldCache {
			c.putLocked(path, preKey, val)
		}
		c.mu.Unlock()
		close(call.done)
	}()
	val, loadErr = load(ctx)
	completed = true
	return val, loadErr
}

func (c *SnapshotCache[T]) putLocked(path string, key FileKey, val T) {
	if _, exists := c.entries[path]; !exists && len(c.entries) >= c.max {
		var (
			oldestKey string
			oldestSeq uint64
			first     = true
		)
		for k, ent := range c.entries {
			if first || ent.seq < oldestSeq {
				oldestKey, oldestSeq, first = k, ent.seq, false
			}
		}
		if !first {
			delete(c.entries, oldestKey)
		}
	}
	c.nextSeq++
	c.entries[path] = cacheEntry[T]{key: key, val: val, seq: c.nextSeq}
}
