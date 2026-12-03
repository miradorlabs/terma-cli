package history

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type Options struct {
	StateDir         string
	Profile          string
	Account          string
	ServerKey        bool
	ServerKeyProject string
	ServerKeyAuthURL string
	AuthURL          string
	Version          string
	State            routing.State
	ReloadState      func() (routing.State, error)
	OnOrgAccessLost  func(orgID, authURL string, epochs map[string]int64, at time.Time)
	Sources          []agents.HistorySource
	SourcesChosen    bool
	Filter           *relay.ContentFilter
	Holdings         HoldingsChecker
	Transport        *Transport
	EndpointFor      func(projectID string) string
	ServerKeyFor     func(projectID string) (string, error)
	UserIDFor        func(project routing.Project, endpoint string) string
	ProjectLabel     func(project routing.Project) string
	Since            time.Time
	ActiveWindow     *time.Duration
	MaxReqBytes      int
	DryRun           bool
	RetryFailed      bool
	PlanFirst        bool
	FailOnSignInLost bool
	CheckSignInLost  func(ctx context.Context, account string) error
	Now              func() time.Time
	Progress         func(ProgressEvent)
	ConsentFor       func(global bool) hookrun.Consent
}

func sourceConsented(src agents.HistorySource, opts Options, global bool) bool {
	c, ok := src.(agents.ContentConsent)
	if !ok {
		return true
	}
	return opts.ConsentFor != nil && c.ContentConsented(opts.ConsentFor(global))
}

func sourceConsentMemo(src agents.HistorySource, opts Options) func(global bool) bool {
	known := map[bool]bool{}
	return func(global bool) bool {
		c, ok := known[global]
		if !ok {
			c = sourceConsented(src, opts, global)
			known[global] = c
		}
		return c
	}
}

type routeSessionPlan struct {
	key            string
	file           agents.HistoryFile
	companions     []agents.HistoryFile
	source         agents.HistorySource
	records        int
	estimatedBytes int64
	sourceBytes    int64
	overall        int
}

type routeBucket struct {
	project  routing.Project
	label    string
	sessions map[string]*routeSessionPlan
	rejected int
}

func Upload(ctx context.Context, opts Options) (Summary, error) {
	sum := newSummary(opts.DryRun)
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()
	activeWindow := DefaultActiveWindow
	if opts.ActiveWindow != nil {
		activeWindow = max(0, *opts.ActiveWindow)
	}
	maxReqBytes := opts.MaxReqBytes
	if maxReqBytes <= 0 {
		maxReqBytes = MaxRequestBytes
	}
	labelFor := func(t routing.Project) string {
		if opts.ProjectLabel != nil {
			if l := opts.ProjectLabel(t); l != "" {
				return l
			}
		}
		return t.ProjectID
	}
	planTotal := 0
	report := func(ev ProgressEvent) {
		if opts.Progress == nil {
			return
		}
		if ev.Overall > 0 {
			ev.OverallTotal = planTotal
		}
		opts.Progress(ev)
	}

	if !opts.DryRun {
		unlock, err := LockUpload(opts.StateDir, opts.Account, opts.Profile)
		if err != nil {
			return sum, err
		}
		defer unlock()
	}

	userCache := map[string]string{}
	cachedUserID := func(project routing.Project, endpoint string) string {
		if opts.UserIDFor == nil {
			return ""
		}
		k := project.EnrollmentID + "\x00" + endpoint
		if v, ok := userCache[k]; ok {
			return v
		}
		v := opts.UserIDFor(project, endpoint)
		userCache[k] = v
		return v
	}

	existingStates, resumableByRoute, resumableKeys, err := preloadStates(opts)
	if err != nil {
		return sum, err
	}
	report(ProgressEvent{Kind: ProgressStart})
	if err := ctx.Err(); err != nil {
		sum.Interrupted = true
		return sum, err
	}

	resolver := newCwdResolver(opts.State, opts.AuthURL, opts.ServerKey, opts.ServerKeyProject, opts.ServerKeyAuthURL, now)
	buckets, held, err := discoverAndPlan(ctx, opts, resolver, existingStates, resumableByRoute, resumableKeys, labelFor, cachedUserID, now, activeWindow, &sum)
	if err != nil {
		if opts.PlanFirst && errors.Is(err, context.Canceled) {
			sum.Interrupted = true
		}
		return sum, err
	}
	report(ProgressEvent{Kind: ProgressDiscover, Total: sum.DiscoveredFiles, Skips: maps.Clone(sum.SkippedSessions)})

	enrollmentIDs := make([]string, 0, len(buckets))
	for id := range buckets {
		enrollmentIDs = append(enrollmentIDs, id)
	}
	slices.Sort(enrollmentIDs)

	orgBlocked := map[string]string{}
	if !opts.PlanFirst {
		for _, eid := range enrollmentIDs {
			if err := ctx.Err(); err != nil {
				sum.Interrupted = true
				return sum, err
			}
			if err := runRouteLegacy(ctx, opts, existingStates, buckets[eid], activeWindow, maxReqBytes, cachedUserID, nowFn, report, orgBlocked, &sum); err != nil {
				if errors.Is(err, context.Canceled) {
					sum.Interrupted = true
				}
				return sum, err
			}
		}
		appendAgedOutFailures(opts.State.Projects, opts.chosenSources(), existingStates, labelFor, &sum)
		return sum, nil
	}

	emitDiscoveryBlocked(held, report)

	sortProjectIssues := func() {
		slices.SortStableFunc(sum.ProjectIssues, func(a, b ProjectIssue) int {
			return strings.Compare(a.EnrollmentID, b.EnrollmentID)
		})
	}

	works := make([]*routeWork, 0, len(enrollmentIDs))
	for _, eid := range enrollmentIDs {
		if err := ctx.Err(); err != nil {
			sum.Interrupted = true
			sortProjectIssues()
			return sum, err
		}
		w, err := planRoute(ctx, opts, existingStates, buckets[eid], nowFn, report, orgBlocked, &sum)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				sum.Interrupted = true
			}
			sortProjectIssues()
			return sum, err
		}
		works = append(works, w)
	}
	if !opts.DryRun {
		applyOrgBlocksToPlanned(works, orgBlocked, report, &sum)
	}
	plan := buildUploadPlan(works, !opts.DryRun)
	planTotal = plan.Sessions
	report(ProgressEvent{Kind: ProgressPlan, Plan: &plan})
	if opts.DryRun {
		appendAgedOutFailures(opts.State.Projects, opts.chosenSources(), existingStates, labelFor, &sum)
		sortProjectIssues()
		return sum, nil
	}

	for _, w := range works {
		if len(w.resume)+len(w.upload) == 0 {
			continue
		}
		if err := ctx.Err(); err != nil {
			sum.Interrupted = true
			sortProjectIssues()
			return sum, err
		}
		if err := uploadRoute(ctx, opts, w, activeWindow, maxReqBytes, cachedUserID, nowFn, report, orgBlocked, &sum); err != nil {
			if errors.Is(err, context.Canceled) {
				sum.Interrupted = true
			}
			sortProjectIssues()
			return sum, err
		}
	}
	appendAgedOutFailures(opts.State.Projects, opts.chosenSources(), existingStates, labelFor, &sum)
	sortProjectIssues()
	return sum, nil
}

type heldRoute struct {
	project    routing.Project
	label      string
	skipReason string
	sessions   map[string]bool
}

func emitDiscoveryBlocked(held map[string]*heldRoute, report func(ProgressEvent)) {
	if len(held) == 0 {
		return
	}
	ids := make([]string, 0, len(held))
	for id := range held {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, eid := range ids {
		hr := held[eid]
		state := strings.TrimPrefix(hr.skipReason, SkipProjectBlockedPrefix)
		report(ProgressEvent{
			Kind:         ProgressRouteBlocked,
			RouteLabel:   hr.label,
			EnrollmentID: hr.project.EnrollmentID,
			ProjectID:    hr.project.ProjectID,
			SkipReason:   hr.skipReason,
			Phase:        BlockPhaseDiscovery,
			Reason:       "project is currently blocked (" + state + ")",
			Skipped:      len(hr.sessions),
		})
	}
}

func discoverAndPlan(
	ctx context.Context,
	opts Options,
	resolver *cwdResolver,
	existingStates map[string]RouteState,
	resumableByRoute map[string]map[string]bool,
	resumableKeys map[string]bool,
	labelFor func(routing.Project) string,
	userIDFor func(routing.Project, string) string,
	now time.Time,
	activeWindow time.Duration,
	sum *Summary,
) (map[string]*routeBucket, map[string]*heldRoute, error) {
	buckets := map[string]*routeBucket{}
	held := map[string]*heldRoute{}
	addBucketPlan := func(eid string, project routing.Project, key string, f agents.HistoryFile, companions []agents.HistoryFile, src agents.HistorySource, recs int, bytes int64) {
		b := buckets[eid]
		if b == nil {
			b = &routeBucket{project: project, label: labelFor(project), sessions: map[string]*routeSessionPlan{}}
			buckets[eid] = b
		}
		sp := b.sessions[key]
		if sp == nil {
			sp = &routeSessionPlan{key: key, file: f, companions: companions, source: src}
			b.sessions[key] = sp
		}
		sp.records += recs
		sp.estimatedBytes += bytes
	}
	for _, src := range opts.Sources {
		if err := ctx.Err(); err != nil {
			sum.Interrupted = true
			return nil, nil, err
		}
		files, err := src.DiscoverHistory(ctx, agents.HistoryDiscoverOptions{
			Since:        opts.Since,
			Now:          now,
			ActiveWindow: activeWindow,
		})
		if err != nil {
			if opts.PlanFirst && errors.Is(err, context.Canceled) {
				sum.Interrupted = true
				return nil, nil, err
			}
			return nil, nil, fmt.Errorf("discover %s history: %w", src.SourceSystem(), err)
		}
		consented := sourceConsentMemo(src, opts)
		bySession := indexBySession(files)
		childrenByParent := buildChildrenMap(files)
		for _, f := range files {
			if err := ctx.Err(); err != nil {
				sum.Interrupted = true
				return nil, nil, err
			}
			sum.DiscoveredFiles++
			key := SessionKey(f.SourceSystem, f.SessionID)
			companions := collectFamily(f, bySession, childrenByParent)
			if f.Active || slices.ContainsFunc(companions, func(c agents.HistoryFile) bool { return c.Active }) {
				sum.addSkippedSession(SkipActive, 1)
				continue
			}
			if f.OutsideSince && !resumableKeys[key] {
				sum.addSkippedSession(SkipOutsideSince, 1)
				continue
			}
			if unreadable := familyReadError(f, companions); unreadable != "" {
				sum.addUnreadable(unreadable)
				sum.addSkippedSession(SkipUnreadable, 1)
				continue
			}
			type segSummary struct {
				target     RouteTarget
				ok         bool
				skipReason string
				records    int
			}
			var segSums []segSummary
			err := src.ReadHistory(ctx, f, agents.HistoryReadOptions{IncludeSupplemental: false}, func(seg agents.HistorySegment) error {
				if err := ctx.Err(); err != nil {
					return err
				}
				target, ok, skipReason := resolver.resolve(ctx, seg)
				if ok && !consented(target.Project.Policy.Global()) {
					ok, skipReason = false, SkipNotSelected
				}
				if seg.RecordCount > 0 {
					segSums = append(segSums, segSummary{target: target, ok: ok, skipReason: skipReason, records: seg.RecordCount})
				}
				return nil
			})
			if err != nil {
				if errors.Is(err, context.Canceled) {
					sum.Interrupted = true
					return nil, nil, err
				}
				if errors.Is(err, fs.ErrNotExist) {
					sum.addSkippedSession(SkipMissingFile, 1)
				} else {
					sum.addSkippedSession(SkipUnreadable, 1)
				}
				continue
			}
			anyRouted := false
			for _, rs := range segSums {
				if !rs.ok {
					eid := rs.target.Project.EnrollmentID
					projectBlocked := eid != "" && strings.HasPrefix(rs.skipReason, SkipProjectBlockedPrefix)
					if !f.OutsideSince || resumableByRoute[eid][key] && (rs.skipReason == SkipNotSelected || opts.PlanFirst && projectBlocked) {
						sum.addSkippedSegment(rs.skipReason, 1)
						if opts.PlanFirst && projectBlocked {
							hr := held[eid]
							if hr == nil {
								hr = &heldRoute{
									project:    rs.target.Project,
									label:      labelFor(rs.target.Project),
									skipReason: rs.skipReason,
									sessions:   map[string]bool{},
								}
								held[eid] = hr
							}
							hr.sessions[key] = true
						}
					}
					continue
				}
				eid := rs.target.Project.EnrollmentID
				if f.OutsideSince && !resumableByRoute[eid][key] {
					continue
				}
				anyRouted = true
				if !opts.DryRun {
					addBucketPlan(eid, rs.target.Project, key, f, companions, src, rs.records, 0)
				}
			}
			if !opts.DryRun || !anyRouted {
				continue
			}
			if _, statSkip := statSessionFiles(f, companions); statSkip != "" {
				sum.addSkippedSession(statSkip, 1)
				continue
			}
			byRoute, merr := measureDryRunSession(ctx, opts, src, f, key, resolver, existingStates, resumableByRoute, userIDFor, sum)
			if merr != nil {
				if errors.Is(merr, context.Canceled) {
					sum.Interrupted = true
					return nil, nil, merr
				}
				if errors.Is(merr, fs.ErrNotExist) {
					sum.addSkippedSession(SkipMissingFile, 1)
				} else {
					sum.addSkippedSession(SkipUnreadable, 1)
				}
				continue
			}
			for eid, est := range byRoute {
				addBucketPlan(eid, est.project, key, f, companions, src, est.records, est.bytes)
			}
		}
	}
	return buckets, held, nil
}
