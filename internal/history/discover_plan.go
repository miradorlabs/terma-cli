package history

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type discoveredSource struct {
	src   agents.HistorySource
	files []agents.HistoryFile
}

func discoverSources(ctx context.Context, opts Options, now time.Time, activeWindow time.Duration, sum *Summary) ([]discoveredSource, error) {
	if opts.BeforeDiscover != nil {
		if err := opts.BeforeDiscover(opts.Sources); err != nil {
			return nil, err
		}
	}
	claims := make(map[string]worktreeClaim)
	out := make([]discoveredSource, 0, len(opts.Sources))
	sources := opts.Sources
	if opts.onFullUpload != nil {
		sources = slices.Concat(sources, opts.OmittedSources)
	}
	for i, src := range sources {
		if err := ctx.Err(); err != nil {
			sum.Interrupted = true
			return nil, err
		}
		if i >= len(opts.Sources) {
			files, err := src.DiscoverHistory(ctx, agents.HistoryDiscoverOptions{Since: opts.Since, Now: now, ActiveWindow: activeWindow})
			if err != nil || len(files) > 0 {
				opts.onFullUpload = nil
				break
			}
			continue
		}
		files, err := src.DiscoverHistory(ctx, agents.HistoryDiscoverOptions{
			Since:        opts.Since,
			Now:          now,
			ActiveWindow: activeWindow,
			ObserveOrigin: func(cwd, remote string) {
				if root := cachedWorktreeRoot(cwd); root != "" {
					observeWorktree(claims, worktreeKey(root), cachedSegment{FallbackRepoURL: sanitizeCachedRemote(remote)})
				}
			},
		})
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
				if opts.PlanFirst && errors.Is(err, context.Canceled) {
					sum.Interrupted = true
					return nil, err
				}
				return nil, fmt.Errorf("discover %s history: %w", src.SourceSystem(), err)
			}
			sum.addUnreadable(src.SourceSystem() + " history (" + err.Error() + ")")
			sum.UnreadableRoots++
			sum.addSkippedSession(SkipUnreadable, 1)
			sum.addDeferred(DeferredUnreadableRoot, src.SourceSystem(), src.SourceSystem())
			continue
		}
		out = append(out, discoveredSource{src: src, files: files})
	}
	if opts.onFullUpload != nil {
		opts.onFullUpload()
	}
	return out, opts.applyWorktreeClaims(claims, nil)
}

func deferWorktreeRecovery[T any](ctx context.Context, opts Options, items []T, files func(T) []agents.HistoryFile) ([]T, []T) {
	if len(opts.worktrees) == 0 {
		return items, nil
	}
	candidate := agents.WorktreeRecoveryCandidate(ctx)
	var recovery []T
	regular := slices.DeleteFunc(items, func(item T) bool {
		if !slices.ContainsFunc(files(item), candidate) {
			return false
		}
		recovery = append(recovery, item)
		return true
	})
	return regular, recovery
}

type routePlanner struct {
	opts             Options
	resolver         *cwdResolver
	existingStates   map[string]RouteState
	resumableByRoute map[string]map[string]bool
	resumableKeys    map[string]bool
	labelFor         func(routing.Project) string
	sum              *Summary
	buckets          map[string]*routeBucket
	held             map[string]*heldRoute
	cache            *scanCache
}

func (p *routePlanner) addBucketPlan(eid string, project routing.Project, key string, f agents.HistoryFile, companions []agents.HistoryFile, src agents.HistorySource, recs int, bytes int64) *routeSessionPlan {
	b := p.buckets[eid]
	if b == nil {
		b = &routeBucket{project: project, label: p.labelFor(project), sessions: map[string]*routeSessionPlan{}}
		p.buckets[eid] = b
	}
	sp := b.sessions[key]
	if sp == nil {
		sp = &routeSessionPlan{key: key, file: f, companions: companions, source: src}
		b.sessions[key] = sp
	}
	sp.records += recs
	sp.estimatedBytes += bytes
	return sp
}

func discoverAndPlan(
	ctx context.Context,
	opts Options,
	resolver *cwdResolver,
	existingStates map[string]RouteState,
	resumableByRoute map[string]map[string]bool,
	resumableKeys map[string]bool,
	labelFor func(routing.Project) string,
	now time.Time,
	activeWindow time.Duration,
	sum *Summary,
) (map[string]*routeBucket, map[string]*heldRoute, error) {
	sources, err := discoverSources(ctx, opts, now, activeWindow, sum)
	if err != nil {
		return nil, nil, err
	}
	cache := newScanCache(opts, now)
	if opts.DryRun {
		cache.loadPreview(ctx, opts, sources, resumableKeys)
	}
	completed := false
	defer func() { cache.finish(completed) }()
	p := &routePlanner{
		opts: opts, resolver: resolver, existingStates: existingStates, resumableByRoute: resumableByRoute, resumableKeys: resumableKeys,
		labelFor: labelFor, sum: sum, buckets: map[string]*routeBucket{}, held: map[string]*heldRoute{}, cache: cache,
	}
	regular, recovery := deferWorktreeRecovery(ctx, opts, sources, func(ds discoveredSource) []agents.HistoryFile { return ds.files })
	for _, ds := range append(regular, recovery...) {
		if err := p.planFiles(ctx, ds.src, ds.files); err != nil {
			return nil, nil, err
		}
	}
	completed = true
	return p.buckets, p.held, nil
}

func (p *routePlanner) planFiles(ctx context.Context, src agents.HistorySource, files []agents.HistoryFile) error {
	opts, sum := p.opts, p.sum
	scanned := scanHistoryFiles(ctx, src, files, p.resumableKeys, p.resolver, sourceConsentMemo(src, opts), p.cache)
	defer scanned.stop()
	claims := make(map[string]worktreeClaim)
	witnesses := make(map[string][]agents.WorktreeWitness)
	parents := newParentRoutes(files)
	for i, f := range files {
		if err := ctx.Err(); err != nil {
			sum.Interrupted = true
			return err
		}
		sum.DiscoveredFiles++
		scan := scanned.get(i)
		parents.record(f.SessionID, scan)
		scan.collectWorktrees(f, claims, witnesses)
		if scan.skip != "" {
			if scan.unreadable != "" {
				sum.addUnreadable(scan.unreadable)
			}
			sum.addSkippedSession(scan.skip, 1)
			if scan.skip == SkipActive || scan.skip == SkipUnreadable {
				sum.addDeferred(scan.skip, f.SourceSystem, f.SessionID)
			}
			continue
		}
		key, companions, segSums := scan.key, scan.companions, scan.segs
		if err := scan.err; err != nil {
			if errors.Is(err, context.Canceled) {
				sum.Interrupted = true
				return err
			}
			if errors.Is(err, fs.ErrNotExist) {
				sum.addSkippedSession(SkipMissingFile, 1)
			} else {
				sum.addSkippedSession(SkipUnreadable, 1)
				sum.addDeferred(SkipUnreadable, f.SourceSystem, f.SessionID)
			}
			continue
		}
		anyRouted := false
		var unknownCwds map[string]bool
		for _, rs := range segSums {
			if !rs.ok {
				p.noteUnrouted(f, key, rs)
				continue
			}
			eid := rs.target.Project.EnrollmentID
			if opts.blockedLegacy[eid] != nil {
				sum.addSkippedSegment(SkipUnreadable, 1)
				continue
			}
			if f.OutsideSince && !p.resumableByRoute[eid][key] {
				continue
			}
			anyRouted = true
			if rs.target.Location.Kind == routing.Unknown {
				if unknownCwds == nil {
					unknownCwds = make(map[string]bool)
				}
				unknownCwds[rs.target.Checkout.Cwd] = true
			}
			if !opts.DryRun {
				sp := p.addBucketPlan(eid, rs.target.Project, key, f, companions, src, rs.records, 0)
				if f.RequireParentRoute {
					sp.parentRoute = parents.forEnrollment(eid)
				}
				sp.unknownCwds = unknownCwds
				if rs.requiresCheckout || f.RequiresCheckout {
					if sp.requiredCheckouts == nil {
						sp.requiredCheckouts = make(map[string]routing.Location)
					}
					sp.requiredCheckouts[rs.target.Checkout.Cwd] = rs.target.Location
				}
				if rs.target.recovered {
					if sp.recoveredCwds == nil {
						sp.recoveredCwds = make(map[string]bool)
					}
					sp.recoveredCwds[rs.target.Checkout.Cwd] = true
				}
			}
		}
		if !opts.DryRun || !anyRouted {
			continue
		}
		if err := p.measureDryRun(ctx, src, f, key, companions, unknownCwds); err != nil {
			return err
		}
	}
	return opts.applyWorktreeClaims(claims, witnesses)
}

func (opts Options) applyWorktreeClaims(claims map[string]worktreeClaim, witnesses map[string][]agents.WorktreeWitness) error {
	if opts.worktrees == nil {
		return nil
	}
	for key, claim := range claims {
		if hashHex(opts.worktrees[key].remote) != claim.owner {
			opts.worktrees[key] = worktreeOrigin{}
		} else if len(witnesses[key]) > 0 {
			origin := opts.worktrees[key]
			origin.witnesses = append(origin.witnesses, witnesses[key]...)
			opts.worktrees[key] = origin
		}
	}
	return saveWorktreeClaims(opts.store, claims)
}

func (p *routePlanner) noteUnrouted(f agents.HistoryFile, key string, rs segSummary) {
	opts, sum := p.opts, p.sum
	eid := rs.target.Project.EnrollmentID
	projectBlocked := eid != "" && strings.HasPrefix(rs.skipReason, SkipProjectBlockedPrefix)
	if f.OutsideSince && (!p.resumableByRoute[eid][key] || rs.skipReason != SkipNotSelected && (!opts.PlanFirst || !projectBlocked)) {
		return
	}
	sum.addSkippedSegment(rs.skipReason, 1)
	if projectBlocked && !opts.PlanFirst && retryableStop(rs.skipReason) {
		sum.RetryableDiscoveryBlocked++
		sum.addDeferred(DeferredDiscoveryBlocked, f.SourceSystem, eid+"/"+key)
	}
	if !opts.PlanFirst || !projectBlocked {
		return
	}
	hr := p.held[eid]
	if hr == nil {
		hr = &heldRoute{project: rs.target.Project, label: p.labelFor(rs.target.Project), skipReason: rs.skipReason, sessions: map[string]bool{}}
		p.held[eid] = hr
	}
	hr.sessions[key] = true
}

func (p *routePlanner) measureDryRun(ctx context.Context, src agents.HistorySource, f agents.HistoryFile, key string, companions []agents.HistoryFile, unknownCwds map[string]bool) error {
	sum := p.sum
	if _, statSkip, serr := statSession(ctx, src, f, companions); serr != nil {
		sum.Interrupted = true
		return serr
	} else if statSkip != "" {
		sum.addSkippedSession(statSkip, 1)
		return nil
	}
	byRoute, merr := measureDryRunSession(ctx, p.opts, src, f, key, p.resolver, unknownCwds, p.existingStates, p.resumableByRoute, sum)
	if merr != nil {
		if errors.Is(merr, context.Canceled) {
			sum.Interrupted = true
			return merr
		}
		if errors.Is(merr, fs.ErrNotExist) {
			sum.addSkippedSession(SkipMissingFile, 1)
		} else {
			sum.addSkippedSession(SkipUnreadable, 1)
		}
		return nil
	}
	for eid, est := range byRoute {
		if p.opts.blockedLegacy[eid] != nil {
			continue
		}
		p.addBucketPlan(eid, est.project, key, f, companions, src, est.records, est.bytes)
	}
	return nil
}
