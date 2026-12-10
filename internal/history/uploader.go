package history

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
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
	Workers          int
	DiscoverWorkers  int
	Supervised       bool
	OfflineWait      time.Duration
	InfiniteOffline  bool
	InfiniteThrottle bool
	JobGeneration    uint64
	AcquireLock      func() (func(), error)
	OnStoreOpened    func(fenceAndClose func())
	OnFinish         func(ctx context.Context, status StatusStore, sum Summary, uploadErr error) error
}

type StatusStore interface {
	WriteBackfillStatus(ctx context.Context, st backfillmeta.Status) error
	ReadBackfillStatus(ctx context.Context) (backfillmeta.Status, bool, error)
}

func (opts Options) serialized() Options {
	var mu sync.Mutex
	if reload := opts.ReloadState; reload != nil {
		opts.ReloadState = func() (routing.State, error) {
			mu.Lock()
			defer mu.Unlock()
			return reload()
		}
	}
	if consent := opts.ConsentFor; consent != nil {
		opts.ConsentFor = func(global bool) hookrun.Consent {
			mu.Lock()
			defer mu.Unlock()
			return consent(global)
		}
	}
	if check := opts.CheckSignInLost; check != nil {
		opts.CheckSignInLost = func(ctx context.Context, account string) error {
			mu.Lock()
			defer mu.Unlock()
			return check(ctx, account)
		}
	}
	return opts
}

func sourceConsented(src agents.HistorySource, opts Options, global bool) bool {
	c, ok := src.(agents.ContentConsent)
	if !ok {
		return true
	}
	return opts.ConsentFor != nil && c.ContentConsented(opts.ConsentFor(global))
}

func sourceConsentMemo(src agents.HistorySource, opts Options) func(global bool) bool {
	var mu sync.Mutex
	known := map[bool]bool{}
	return func(global bool) bool {
		mu.Lock()
		defer mu.Unlock()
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
	struck   bool
	carry    *routeCarry
}

type routeCarry struct {
	stopped        bool
	stopSkipReason string
	stopIssueIdx   int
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

	opts = opts.serialized()
	var userMu sync.Mutex
	userCache := map[string]string{}
	cachedUserID := func(project routing.Project, endpoint string) string {
		if opts.UserIDFor == nil {
			return ""
		}
		userMu.Lock()
		defer userMu.Unlock()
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
	if !opts.PlanFirst && !opts.DryRun {
		werr := runWaves(ctx, opts, resolver, existingStates, resumableByRoute, resumableKeys, labelFor, cachedUserID, now, nowFn, activeWindow, maxReqBytes, report, &sum)
		return sum, werr
	}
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
