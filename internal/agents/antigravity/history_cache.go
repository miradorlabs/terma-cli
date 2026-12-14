package antigravity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/miradorlabs/terma-cli/internal/session"
)

type freshRead struct{}

const antigravityCacheMax = 4096

type boundedCache[K comparable, V any] struct {
	mu sync.Mutex
	m  map[K]V
}

func (c *boundedCache[K, V]) get(k K) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.m[k]
	return v, ok
}

func (c *boundedCache[K, V]) put(k K, v V) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[K]V{}
	}
	if _, exists := c.m[k]; !exists && len(c.m) >= antigravityCacheMax {
		clear(c.m)
	}
	c.m[k] = v
}

type summaryDBEntry struct {
	stamp     string
	summaries map[string]antigravitySummary
	absent    map[string]bool
}

var antigravitySummaryDBCache boundedCache[string, *summaryDBEntry]

func summaryDBStamp(path string) string {
	h := sha256.New()
	for _, p := range []string{path, path + "-wal", path + "-journal"} {
		fi, err := os.Lstat(p)
		if err != nil {
			_, _ = fmt.Fprintf(h, "%s\x00absent\x00", p)
			continue
		}
		_, _ = fmt.Fprintf(h, "%s\x00%d\x00%d\x00%d\x00", p, fi.Size(), fi.ModTime().UnixNano(), fi.Mode())
	}
	return hex.EncodeToString(h.Sum(nil))
}

func cachedSummariesDB(ctx context.Context, path string, ids []string) (map[string]antigravitySummary, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if ctx.Value(freshRead{}) != nil {
		return readAntigravitySummariesDB(ctx, path, ids)
	}
	stamp := summaryDBStamp(path)
	entry, ok := antigravitySummaryDBCache.get(path)
	if !ok || entry.stamp != stamp {
		entry = &summaryDBEntry{stamp: stamp, summaries: map[string]antigravitySummary{}, absent: map[string]bool{}}
	}
	var missing []string
	for _, id := range ids {
		if _, hit := entry.summaries[id]; !hit && !entry.absent[id] {
			missing = append(missing, id)
		}
	}
	out := map[string]antigravitySummary{}
	if len(missing) > 0 {
		loaded, err := readAntigravitySummariesDB(ctx, path, missing)
		if err != nil {
			return nil, err
		}
		next := &summaryDBEntry{stamp: stamp, summaries: maps.Clone(entry.summaries), absent: maps.Clone(entry.absent)}
		for _, id := range missing {
			if s, found := loaded[id]; found {
				next.summaries[id] = s
			} else {
				next.absent[id] = true
			}
		}
		entry = next
		if len(entry.summaries)+len(entry.absent) <= antigravityCacheMax {
			antigravitySummaryDBCache.put(path, entry)
		}
	}
	for _, id := range ids {
		if s, found := entry.summaries[id]; found {
			out[id] = s
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

type metaParentsEntry struct {
	fingerprint string
	parents     map[string]string
}

var antigravityMetaParentsCache boundedCache[string, metaParentsEntry]

func metaParentsFingerprint(brain string) (string, bool) {
	entries, err := os.ReadDir(brain)
	if err != nil {
		return "", false
	}
	h := sha256.New()
	names := make([]string, 0, len(entries))
	for _, ent := range entries {
		if ent.IsDir() && ent.Type()&os.ModeSymlink == 0 && session.ValidID(ent.Name()) {
			names = append(names, ent.Name())
		}
	}
	slices.Sort(names)
	for _, id := range names {
		transcript, unreadable, ok := antigravityHistoryTranscript(filepath.Join(brain, id))
		_, _ = fmt.Fprintf(h, "%s\x00%s\x00%s\x00%t\x00", id, transcript, unreadable, ok)
		if !ok || unreadable != "" {
			continue
		}
		if fi, err := os.Lstat(transcript); err == nil {
			_, _ = fmt.Fprintf(h, "%d\x00%d\x00", fi.Size(), fi.ModTime().UnixNano())
		}
	}
	return hex.EncodeToString(h.Sum(nil)), true
}

func antigravityMetaParents(ctx context.Context, appData string) map[string]string {
	brain := filepath.Join(appData, "brain")
	if ctx.Value(freshRead{}) != nil {
		return scanAntigravityMetaParents(ctx, brain)
	}
	fp, ok := metaParentsFingerprint(brain)
	if !ok {
		return nil
	}
	if hit, found := antigravityMetaParentsCache.get(brain); found && hit.fingerprint == fp {
		return hit.parents
	}
	parents := scanAntigravityMetaParents(ctx, brain)
	if ctx.Err() == nil && parents != nil {
		antigravityMetaParentsCache.put(brain, metaParentsEntry{fingerprint: fp, parents: parents})
	}
	return parents
}
