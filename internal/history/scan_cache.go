package history

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/gitx"
)

const (
	scanCacheParserVersion = 5
	scanCacheWriteBatch    = 100
	scanCachePruneAge      = 90 * 24 * time.Hour
)

func cacheParserVersion(verified bool) int {
	if verified {
		return 6
	}
	return scanCacheParserVersion
}

type cachedSegment struct {
	Activity           int64  `json:"activity,omitempty"`
	Loss               bool   `json:"loss,omitempty"`
	Ambiguous          bool   `json:"ambiguous,omitempty"`
	WorktreeRemote     string `json:"worktree_remote,omitempty"`
	Cwd                string `json:"cwd,omitempty"`
	FallbackRepoURL    string `json:"fallback_repo_url,omitempty"`
	FallbackBranch     string `json:"fallback_branch,omitempty"`
	UnverifiedRepo     bool   `json:"unverified_repo,omitempty"`
	ExpectedOutsideGit bool   `json:"expected_outside_git,omitempty"`
	RecordCount        int    `json:"record_count"`
}

type scanFingerprint struct {
	filePath    string
	modTimeNS   int64
	sizeBytes   int64
	fileCount   int
	extraDigest string
	tokenHash   string
}

type scanCacheRow struct {
	verified     bool
	seenNS       int64
	sourceSystem string
	sessionID    string
	fp           scanFingerprint
	segments     []cachedSegment
}

type scanCache struct {
	store    *Store
	snapshot map[string]scanCacheRow
	workers  int
	verify   bool
	now      time.Time
	mu       sync.Mutex
	pending  []scanCacheRow
	hits     int
	misses   int
}

func discoverWorkersFor(opts Options) int {
	switch {
	case opts.DiscoverWorkers > 0:
		return opts.DiscoverWorkers
	case opts.Supervised:
		return 1
	}
	return min(4, max(2, runtime.NumCPU()/2))
}

func newScanCache(opts Options, now time.Time) *scanCache {
	c := &scanCache{verify: opts.ReviewUploads && !opts.DryRun && !opts.ServerKey, workers: discoverWorkersFor(opts), now: now}
	if opts.worktrees != nil {
		c.store = opts.store
	}
	return c
}

func (c *scanCache) loadPreview(ctx context.Context, opts Options, sources []discoveredSource, resumable map[string]bool) {
	path, err := DBPath(opts.StateDir, opts.Account, opts.Profile)
	if err != nil || !dbExists(path) {
		return
	}
	if snap, err := loadScanCacheSnapshot(ctx, path, opts.Account, opts.Profile, sources, resumable); err == nil {
		c.snapshot = snap
	}
}

func (c *scanCache) loadWave(ctx context.Context, files []agents.HistoryFile, resumable map[string]bool) {
	c.snapshot = nil
	if c.store == nil || len(files) > defaultWaveFamilies {
		return
	}
	snap := make(map[string]scanCacheRow, len(files))
	if err := c.store.read(func(_ context.Context, q queryer) error {
		return loadScanCacheBatch(ctx, q, files, resumable, snap)
	}); err == nil {
		c.snapshot = snap
	}
}

func (c *scanCache) workerCount() int {
	if c == nil || c.workers <= 0 {
		return min(4, max(2, runtime.NumCPU()/2))
	}
	return c.workers
}

func (c *scanCache) enabled() bool {
	return c != nil && (c.store != nil || c.snapshot != nil)
}

func scanCacheKey(sourceSystem, sessionID string) string {
	return sourceSystem + "\x00" + sessionID
}

func hashHex(s string) string {
	if s == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func fingerprintHistoryFile(src agents.HistorySource, f agents.HistoryFile) (scanFingerprint, bool) {
	if u, ok := src.(agents.HistoryScanUncacheable); ok && u.ScanUncacheable() {
		return scanFingerprint{}, false
	}
	if _, ok := src.(agents.HistorySessionStatter); ok {
		if f.CacheToken == "" {
			return scanFingerprint{}, false
		}
		return scanFingerprint{filePath: f.Path, tokenHash: hashHex(f.CacheToken)}, true
	}
	if f.Path == "" {
		return scanFingerprint{}, false
	}
	snap, reason := statHistoryFile(f)
	if reason != "" {
		return scanFingerprint{}, false
	}
	digest, ok := extraDigest(f)
	if !ok {
		return scanFingerprint{}, false
	}
	return scanFingerprint{
		filePath:    filepath.Clean(f.Path),
		modTimeNS:   snap.modTime.UnixNano(),
		sizeBytes:   snap.size,
		fileCount:   snap.count,
		extraDigest: digest,
		tokenHash:   hashHex(f.CacheToken),
	}, true
}

func extraDigest(f agents.HistoryFile) (string, bool) {
	h := sha256.New()
	stat := func(tag, path string) bool {
		clean := filepath.Clean(path)
		fi, err := os.Lstat(clean)
		if err != nil || !fi.Mode().IsRegular() {
			return false
		}
		_, _ = fmt.Fprintf(h, "%s\x00%s\x00%d\x00%d\n", tag, clean, fi.Size(), fi.ModTime().UnixNano())
		return true
	}
	if !stat("p", f.Path) {
		return "", false
	}
	extras := slices.Clone(f.ExtraPaths)
	slices.Sort(extras)
	for _, p := range extras {
		if !stat("x", p) {
			return "", false
		}
	}
	for _, group := range []struct {
		tag  string
		list []string
	}{{"w", f.WatchDirs}, {"s", f.SeenWatchFiles}} {
		tag := group.tag
		sorted := slices.Clone(group.list)
		for i := range sorted {
			sorted[i] = filepath.Clean(sorted[i])
		}
		slices.Sort(sorted)
		for _, p := range sorted {
			_, _ = fmt.Fprintf(h, "%s\x00%s\n", tag, p)
		}
	}
	_, _ = fmt.Fprintf(h, "id\x00%s\x00%s\x00%s\n", f.SessionID, f.ParentSessionID, strconv.FormatBool(f.OneWayParent))
	return hex.EncodeToString(h.Sum(nil)), true
}

func sanitizeCachedRemote(raw string) string {
	n := gitx.NormalizeRemote(raw)
	if n == "" {
		return ""
	}
	u, err := url.Parse(n)
	if err != nil || u.Host == "" {
		return ""
	}
	u.User = nil
	u.RawQuery, u.Fragment, u.RawFragment, u.ForceQuery = "", "", "", false
	return u.String()
}

func cachedSegmentOf(seg agents.HistorySegment) cachedSegment {
	return cachedSegment{
		Cwd:                seg.Cwd,
		FallbackRepoURL:    sanitizeCachedRemote(seg.FallbackRepoURL),
		FallbackBranch:     seg.FallbackBranch,
		UnverifiedRepo:     seg.UnverifiedRepo || seg.RequiresCheckout,
		ExpectedOutsideGit: seg.ExpectedOutsideGit,
		RecordCount:        seg.RecordCount,
	}
}

func (cs cachedSegment) segment(sourceSystem, sessionID string) agents.HistorySegment {
	return agents.HistorySegment{
		SourceSystem:       sourceSystem,
		SessionID:          sessionID,
		Cwd:                cs.Cwd,
		FallbackRepoURL:    cs.FallbackRepoURL,
		FallbackBranch:     cs.FallbackBranch,
		UnverifiedRepo:     cs.UnverifiedRepo,
		ExpectedOutsideGit: cs.ExpectedOutsideGit,
		RecordCount:        cs.RecordCount,
	}
}

func (c *scanCache) lookup(ctx context.Context, sourceSystem, sessionID string, fp scanFingerprint) ([]cachedSegment, bool, bool) {
	if !c.enabled() {
		return nil, false, false
	}
	var (
		row scanCacheRow
		ok  bool
	)
	if c.snapshot != nil {
		row, ok = c.snapshot[scanCacheKey(sourceSystem, sessionID)]
	} else {
		_ = c.store.read(func(_ context.Context, q queryer) error {
			var err error
			row, ok, err = loadScanCacheRow(ctx, q, sourceSystem, sessionID, c.verify)
			return err
		})
	}
	hit := ok && row.fp == fp
	c.mu.Lock()
	if hit {
		c.hits++
	} else {
		c.misses++
	}
	c.mu.Unlock()
	return row.segments, hit, c.now.Sub(fromNS(row.seenNS)) >= 24*time.Hour
}

func (c *scanCache) stage(row scanCacheRow) {
	if c == nil || c.store == nil {
		return
	}
	c.mu.Lock()
	row.verified = c.verify
	c.pending = append(c.pending, row)
	var batch []scanCacheRow
	if len(c.pending) >= scanCacheWriteBatch {
		batch, c.pending = c.pending, nil
	}
	c.mu.Unlock()
	if batch != nil {
		_ = c.store.putScanCacheRows(batch, c.now)
	}
}

func (c *scanCache) finish(prune bool) {
	if c == nil || c.store == nil {
		return
	}
	c.mu.Lock()
	batch := c.pending
	c.pending = nil
	c.mu.Unlock()
	if len(batch) > 0 {
		_ = c.store.putScanCacheRows(batch, c.now)
	}
	if prune {
		_ = c.store.pruneScanCache(c.now.Add(-scanCachePruneAge))
	}
}
