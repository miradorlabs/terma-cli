package history

import (
	"cmp"
	"context"
	"slices"
	"sync"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type segSummary struct {
	input            cachedSegment
	requiresCheckout bool
	target           RouteTarget
	ok               bool
	skipReason       string
	records          int
}

type fileScan struct {
	loss       bool
	content    string
	activity   map[string]int64
	key        string
	companions []agents.HistoryFile
	skip       string
	unreadable string
	segs       []segSummary
	observed   []cachedSegment
	err        error
}

type fileScans struct {
	scan    func(i int) fileScan
	results []chan fileScan
	slots   chan struct{}
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

func (s *fileScans) get(i int) fileScan {
	if s.results == nil {
		return s.scan(i)
	}
	res := <-s.results[i]
	select {
	case <-s.slots:
	default:
	}
	return res
}

func (s *fileScans) stop() {
	if s.cancel != nil {
		s.cancel()
		s.wg.Wait()
	}
}

func scanHistoryFiles(
	ctx context.Context,
	src agents.HistorySource,
	files []agents.HistoryFile,
	resumableKeys map[string]bool,
	resolver *cwdResolver,
	consented func(global bool) bool,
	cache *scanCache,
) *fileScans {
	fam := newFamilyIndex(files)
	s := &fileScans{}
	workers := cache.workerCount()
	if len(files) < workers {
		s.scan = func(i int) fileScan {
			return scanHistoryFile(ctx, src, files[i], fam, resumableKeys, resolver, consented, cache)
		}
		return s
	}
	workCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.results = make([]chan fileScan, len(files))
	for i := range s.results {
		s.results[i] = make(chan fileScan, 1)
	}
	s.slots = make(chan struct{}, 2*workers)
	jobs := make(chan int)
	s.wg.Go(func() {
		defer close(jobs)
		for i := range files {
			select {
			case s.slots <- struct{}{}:
			case <-workCtx.Done():
				for ; i < len(files); i++ {
					s.results[i] <- fileScan{err: workCtx.Err()}
				}
				return
			}
			jobs <- i
		}
	})
	for range workers {
		s.wg.Go(func() {
			for i := range jobs {
				if err := workCtx.Err(); err != nil {
					s.results[i] <- fileScan{err: err}
					continue
				}
				s.results[i] <- scanHistoryFile(workCtx, src, files[i], fam, resumableKeys, resolver, consented, cache)
			}
		})
	}
	return s
}

func activeFile(f agents.HistoryFile) bool { return f.Active }

func (fam *familyIndex) needsParentRoute(id string, companions []agents.HistoryFile, resumable map[string]bool) bool {
	if !slices.ContainsFunc(fam.children[id], func(c agents.HistoryFile) bool { return c.RequireParentRoute }) {
		return false
	}
	return slices.ContainsFunc(companions, func(c agents.HistoryFile) bool {
		return !c.OutsideSince || resumable[SessionKey(c.SourceSystem, c.SessionID)]
	})
}

func scanHistoryFile(
	ctx context.Context,
	src agents.HistorySource,
	f agents.HistoryFile,
	fam *familyIndex,
	resumableKeys map[string]bool,
	resolver *cwdResolver,
	consented func(global bool) bool,
	cache *scanCache,
) fileScan {
	res := fileScan{key: SessionKey(f.SourceSystem, f.SessionID)}
	companions := fam.companions(f)
	if f.Active || slices.ContainsFunc(companions, activeFile) {
		res.skip = SkipActive
		return res
	}
	if f.OutsideSince && !resumableKeys[res.key] {
		res.skip = SkipOutsideSince
		if !fam.needsParentRoute(f.SessionID, companions, resumableKeys) {
			return res
		}
	}
	if unreadable := familyReadError(f, companions); unreadable != "" {
		res.skip, res.unreadable = SkipUnreadable, unreadable
		return res
	}
	if res.skip == "" {
		res.companions = companions
	}
	fp, cacheable := scanFingerprint{}, false
	if cache.enabled() {
		fp, cacheable = fingerprintHistoryFile(src, f)
	}
	verify := cache != nil && cache.verify
	if verify {
		digest, err := sourceDigest(ctx, src, f)
		if err != nil {
			res.err = err
			return res
		}
		res.content = digest
		res.loss = f.Ambiguous
		cacheable = cacheable && proofSource(src) && len(companions) == 0
		fp.tokenHash = digest
	}
	var priorOrigins map[string]string
	if cacheable {
		segs, hit, refresh := cache.lookup(ctx, f.SourceSystem, f.SessionID, fp)
		if hit && !f.RequiresCheckout && (!verify || len(segs) > 0) {
			copied := false
			for i, cs := range segs {
				if err := ctx.Err(); err != nil {
					res.err = err
					return res
				}
				if verify {
					if res.activity == nil {
						res.activity = map[string]int64{}
					}
					res.activity[cs.Cwd] = cs.Activity
					res.loss = res.loss || cs.Loss || cs.Ambiguous
				}
				remote := res.addSegment(ctx, cs.segment(f.SourceSystem, f.SessionID), resolver, consented)
				if cache.store != nil && cs.WorktreeRemote == "" && remote != "" {
					if !copied {
						segs = slices.Clone(segs)
						copied = true
					}
					refresh = true
					segs[i].WorktreeRemote = remote
				}
			}
			if !slices.ContainsFunc(res.segs, func(s segSummary) bool { return s.ok && s.target.Location.Kind == routing.Unknown }) {
				if refresh {
					cache.stage(scanCacheRow{sourceSystem: f.SourceSystem, sessionID: f.SessionID, fp: fp, segments: segs})
				}
				return res
			}
			res.segs = nil
		}
		for _, cs := range segs {
			if cs.WorktreeRemote != "" {
				if priorOrigins == nil {
					priorOrigins = make(map[string]string)
				}
				priorOrigins[cs.Cwd] = cs.WorktreeRemote
			}
		}
	}
	var fresh []cachedSegment
	var disableReuse bool
	opts := agents.HistoryReadOptions{
		ScanOnly:         true,
		DisableScanCache: func() { disableReuse = true },
		ObserveOrigin: func(cwd, remote string) {
			if cachedWorktreeRoot(cwd) != "" {
				res.observed = append(res.observed, cachedSegment{Cwd: cwd, FallbackRepoURL: sanitizeCachedRemote(remote), UnverifiedRepo: true})
			}
		},
	}
	var stream inputDigest
	if verify {
		opts.OnLoss = func() { res.loss = true }
		opts.Activity = res.recordActivity
		opts.ObserveFile = stream.observe
		opts.ScanOnly = proofSource(src)
	}
	res.err = src.ReadHistory(ctx, f, opts, func(seg agents.HistorySegment) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if verify && !opts.ScanOnly {
			res.observeSegment(seg)
		}
		remote := res.addSegment(ctx, seg, resolver, consented)
		worktree := cachedWorktreeRoot(seg.Cwd) != ""
		if seg.RecordCount > 0 && (cacheable && !disableReuse || worktree) {
			cs := cachedSegmentOf(seg)
			cs.WorktreeRemote = cmp.Or(priorOrigins[cs.Cwd], remote)
			if worktree && (cs.FallbackRepoURL != "" || cs.WorktreeRemote != "") {
				res.observed = append(res.observed, cs)
			}
			if cacheable && !disableReuse {
				fresh = append(fresh, cs)
			}
		}
		return nil
	})
	if verify {
		if proofSource(src) && stream.digest(ctx, f) != res.content {
			res.loss = true
			disableReuse = true
		}
		if res.loss && len(res.segs) == 0 {
			res.skip = SkipUnreadable
			disableReuse = true
		}
		for i := range fresh {
			fresh[i].Activity = res.activity[fresh[i].Cwd]
			fresh[i].Loss = res.loss
			fresh[i].Ambiguous = f.Ambiguous
		}
	}
	if !disableReuse && res.err == nil && cacheable {
		cache.stage(scanCacheRow{sourceSystem: f.SourceSystem, sessionID: f.SessionID, fp: fp, segments: fresh})
	}
	return res
}

func (res *fileScan) addSegment(ctx context.Context, seg agents.HistorySegment, resolver *cwdResolver, consented func(global bool) bool) string {
	target, ok, skipReason := resolver.resolve(ctx, seg)
	if ok && !consented(target.Project.Policy.Global()) {
		ok, skipReason = false, SkipNotSelected
	}
	if seg.RecordCount > 0 {
		res.segs = append(res.segs, segSummary{input: cachedSegmentOf(seg), requiresCheckout: seg.RequiresCheckout, target: target, ok: ok, skipReason: skipReason, records: seg.RecordCount})
	}
	if ok && target.Checkout.Worktree != "" && target.Checkout.Root == seg.Cwd && seg.IsWorktreePath() {
		return sanitizeCachedRemote(target.Checkout.Remote)
	}
	return ""
}
