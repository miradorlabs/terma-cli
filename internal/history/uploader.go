package history

import (
	"context"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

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
	review            *reviewMember
	key               string
	file              agents.HistoryFile
	companions        []agents.HistoryFile
	parentRoute       func(string) (RouteTarget, bool)
	source            agents.HistorySource
	unknownCwds       map[string]bool
	recoveredCwds     map[string]bool
	requiredCheckouts map[string]routing.Location
	records           int
	estimatedBytes    int64
	sourceBytes       int64
	overall           int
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

func Upload(ctx context.Context, opts Options) (sum Summary, err error) {
	if opts.ReviewUploads && (!ReviewBuild || opts.ReviewAllowed == nil || opts.ReviewGeneration == "" || !opts.ReviewAllowed()) {
		return sum, errInventory
	}
	sum = newSummary(opts.DryRun)
	if opts.Now == nil {
		opts.Now = time.Now
	}
	now := opts.Now()
	activeWindow := DefaultActiveWindow
	if opts.ActiveWindow != nil {
		activeWindow = max(0, *opts.ActiveWindow)
	}
	labelFor := func(t routing.Project) string {
		if opts.ProjectLabel != nil {
			if l := opts.ProjectLabel(t); l != "" {
				return l
			}
		}
		return t.ProjectID
	}
	planTotal, listed := 0, 0
	var progress *progressWriter
	report := func(ev ProgressEvent) {
		if ev.Overall > 0 {
			ev.OverallTotal = planTotal
		}
		if ev.Kind == ProgressDiscover {
			listed = ev.Total
		}
		if opts.Progress != nil {
			opts.Progress(ev)
		}
		if progress != nil && progressKinds[ev.Kind] && (ev.Kind != ProgressDiscover || opts.PlanFirst) {
			remaining := max(0, listed-handledSessions(&sum))
			if planTotal > 0 {
				remaining = ev.OverallTotal - ev.Overall
			}
			progress.observe(&sum, remaining, false)
		}
	}

	var store *Store
	if !opts.DryRun {
		acquire := opts.AcquireLock
		if acquire == nil {
			acquire = func() (func(), error) { return LockUpload(opts.StateDir, opts.Account, opts.Profile) }
		}
		unlock, lockErr := acquire()
		if lockErr != nil {
			return sum, lockErr
		}
		defer unlock()
		defer func() {
			remaining := -1
			if err == nil && !sum.Interrupted {
				remaining = 0
			}
			progress.observe(&sum, remaining, true)
			if opts.OnFinish != nil {
				var status StatusStore
				if store != nil {
					status = store
				}
				if ferr := opts.OnFinish(ctx, status, sum, err); ferr != nil && err == nil {
					err = ferr
				}
			}
			if cerr := store.Close(); cerr != nil && err == nil {
				err = cerr
			}
		}()
	}

	opts = opts.serialized()
	if userIDFor := opts.UserIDFor; userIDFor != nil && (!opts.ReviewUploads || opts.DryRun || opts.ServerKey) {
		var userMu sync.Mutex
		userCache := map[string]string{}
		opts.UserIDFor = func(project routing.Project, endpoint string) string {
			userMu.Lock()
			defer userMu.Unlock()
			k := project.EnrollmentID + "\x00" + endpoint
			if v, ok := userCache[k]; ok {
				return v
			}
			v := userIDFor(project, endpoint)
			userCache[k] = v
			return v
		}
	}

	report(ProgressEvent{Kind: ProgressStart})
	opts.blockedLegacy = make(map[string]error)
	if !opts.DryRun {
		if store, err = openUploadStore(opts.StateDir, opts.Account, opts.Profile, opts.blockedLegacy); err != nil {
			store = nil
			return sum, err
		}
		if opts.OnStoreOpened != nil {
			opts.OnStoreOpened(store.FenceAndClose)
		}
		opts.store = store
		if opts.Supervised {
			job := backfillmeta.Job{Generation: opts.JobGeneration, FirstGeneration: opts.FirstGeneration}
			progress = newProgressWriter(store, job, os.Getpid(), opts.Now, opts.Transport.WireBytesSent)
			progress.observe(&sum, -1, true)
			defer progress.startTicker()()
			if t := opts.Transport; t != nil {
				prevPause := t.OnPauseState
				t.OnPauseState = func(state, lastErr string) {
					progress.setPause(state)
					if prevPause != nil {
						prevPause(state, lastErr)
					}
				}
				defer func() { t.OnPauseState = prevPause }()
			}
		}
	}
	if opts.DryRun {
		for _, project := range opts.State.Projects {
			path, err := StatePath(opts.StateDir, opts.Account, opts.Profile, project.EnrollmentID)
			if err != nil {
				return sum, err
			}
			if _, err := readLegacyState(path, opts.Account, opts.Profile, project.EnrollmentID); err != nil && !isNotExist(err) {
				opts.blockedLegacy[project.EnrollmentID] = err
			}
		}
	}
	for _, project := range opts.State.Projects {
		if problem := opts.blockedLegacy[project.EnrollmentID]; problem != nil {
			sum.ProjectIssues = append(sum.ProjectIssues, ProjectIssue{EnrollmentID: project.EnrollmentID, ProjectID: project.ProjectID, ProjectLabel: labelFor(project), Reason: problem.Error()})
		}
	}
	existingStates, resumableByRoute, resumableKeys, err := preloadStates(opts, store)
	if err != nil {
		return sum, err
	}
	if err := ctx.Err(); err != nil {
		sum.Interrupted = true
		return sum, err
	}

	opts.worktrees = worktreeOrigins(ctx, opts)
	resolver := newCwdResolver(opts.State, opts.AuthURL, opts.ServerKey, opts.ServerKeyProject, opts.ServerKeyAuthURL, now)
	resolver.worktrees = opts.worktrees
	if ReviewBuild && opts.ReviewUploads && !opts.ServerKey && !opts.DryRun {
		planner := &routePlanner{opts: opts, resolver: resolver, existingStates: existingStates, resumableByRoute: resumableByRoute, resumableKeys: resumableKeys, labelFor: labelFor, sum: &sum, buckets: map[string]*routeBucket{}, held: map[string]*heldRoute{}}
		err = reviewUpload(ctx, planner, activeWindow, report, &planTotal)
		if errors.Is(err, context.Canceled) {
			sum.Interrupted = true
		}
		return sum, err
	}
	if !opts.PlanFirst && !opts.DryRun {
		wavePlanned := func(remaining int) {
			listed = remaining + handledSessions(&sum)
			progress.observe(&sum, remaining, true)
		}
		werr := runWaves(ctx, opts, resolver, existingStates, resumableByRoute, resumableKeys, labelFor, now, activeWindow, wavePlanned, report, &sum)
		return sum, werr
	}
	buckets, held, err := discoverAndPlan(ctx, opts, resolver, existingStates, resumableByRoute, resumableKeys, labelFor, now, activeWindow, &sum)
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
			if err := runRouteLegacy(ctx, opts, existingStates, buckets[eid], activeWindow, report, orgBlocked, &sum); err != nil {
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
		w, err := planRoute(ctx, opts, existingStates, buckets[eid], report, orgBlocked, &sum)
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
		if err := uploadRoute(ctx, opts, w, activeWindow, report, orgBlocked, &sum); err != nil {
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
