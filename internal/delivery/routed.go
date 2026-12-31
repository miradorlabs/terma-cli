package delivery

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const maxParcelConcurrency = 4

func (p *pass) routed(ctx context.Context, events []spool.Event) ([]spool.Event, error) {
	now := p.r.currentTime()
	res := p.res
	lane := p.lane()
	b := &batchRoutes{
		stateDir: p.r.StateDir,
		cache:    p.routes,
		load:     p.r.loadState,
		read:     map[string]*profileRoute{},
	}
	parcels := map[parcelKey]*parcel{}
	var held, noDest, later []spool.Event

	for _, e := range events {
		if !p.inLane(e) {
			held = append(held, e)
			continue
		}
		if e.Enrollment == "" || e.Profile == "" {
			noDest = append(noDest, e)
			continue
		}
		pr := b.profile(e.Profile)
		project, out, action := p.admit(e, pr, lane, now)
		switch {
		case action == admitHold:
			held = append(held, e)
		case action == admitSend && !p.force && setAside(e, now):
			later = append(later, e)
		case action == admitSend:
			k := parcelKey{profile: e.Profile, enrollment: e.Enrollment}
			if parcels[k] == nil {
				parcels[k] = &parcel{profile: e.Profile, enrollment: e.Enrollment, state: pr.state, project: project}
			}
			parcels[k].raw = append(parcels[k].raw, e)
			parcels[k].events = append(parcels[k].events, out)
		}
	}

	keys := slices.Collect(maps.Keys(parcels))
	slices.SortFunc(keys, func(a, b parcelKey) int {
		return cmp.Or(strings.Compare(a.profile, b.profile), strings.Compare(a.enrollment, b.enrollment))
	})

	var jobs []parcelJob
	undelivered := later
	var errs []error
	var userKey string
	var userKeyErr error
	userKeyFetched := false
	for _, k := range keys {
		pc := parcels[k]
		cfg, ok := p.profileConfig(pc.profile)
		if !ok || p.wrongEnvironment(cfg, pc.project) || p.wrongServerKeyProject(cfg, pc.project) {
			held = append(held, pc.raw...)
			continue
		}
		dest := retryDest(pc.enrollment)
		if p.skipSend(dest, pc.project.ProjectID) {
			undelivered = append(undelivered, pc.raw...)
			continue
		}
		var key string
		var err error
		if p.serverKey {
			key, err = p.r.credential(ctx, true, p.account, pc.project.ProjectID)
			if first, read := p.serverKeys[dest]; !read && err == nil {
				p.serverKeys[dest] = key
			} else if read && first != key {
				key = ""
			}
		} else {
			if !userKeyFetched {
				userKey, userKeyErr = p.r.credential(ctx, false, p.account, pc.project.ProjectID)
				userKeyFetched = true
			}
			key, err = userKey, userKeyErr
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", pc.project.ProjectID, err))
			undelivered = append(undelivered, pc.raw...)
			continue
		}
		if key == "" {
			held = append(held, pc.raw...)
			continue
		}
		jobs = append(jobs, parcelJob{pc: pc, cfg: cfg, dest: dest, key: key})
	}

	if len(jobs) > 0 {
		outcomes := p.sendParcels(ctx, jobs, lane)
		for i, job := range jobs {
			out := outcomes[i]
			held = append(held, out.reheld...)
			undelivered = append(undelivered, out.undone...)
			if out.deferred {
				errs = append(errs, out.err)
				continue
			}
			if recErr := p.recordOutcome(ctx, job.dest, out.project.ProjectID, job.key, out.endpoint, out.accepted, out.err); recErr != nil {
				errs = append(errs, recErr)
			}
			p.extra[job.dest] = out.extra
			if out.refusal != nil && out.err == nil {
				p.failed[job.dest] = true
				p.res.Failures = append(p.res.Failures, Failure{ProjectID: out.project.ProjectID, Endpoint: out.endpoint, Err: out.refusal})
				errs = append(errs, fmt.Errorf("%s (%s): %w", out.project.ProjectID, out.endpoint, out.refusal))
			}
		}
	}

	if len(noDest) > 0 {
		if ctx.Err() != nil {
			undelivered = append(undelivered, noDest...)
		} else if err := p.recordNoDestination(ctx, noDest); err != nil {
			errs = append(errs, fmt.Errorf("record dropped events: %w", err))
			undelivered = append(undelivered, noDest...)
		} else {
			res.Unroutable += len(noDest)
		}
	}
	return p.settle(held, undelivered, errs)
}

type parcelJob struct {
	pc   *parcel
	cfg  *config.Config
	dest string
	key  string
}

type parcelOutcome struct {
	deferred bool
	retried  bool
	project  routing.Project
	endpoint string
	reheld   []spool.Event
	shipped
}

const (
	minAckHeadroom = 50 * time.Millisecond
	maxAckHeadroom = 2 * time.Second
)

func (p *pass) sendParcels(ctx context.Context, jobs []parcelJob, lane string) []parcelOutcome {
	outcomes := make([]parcelOutcome, len(jobs))
	limit := p.r.maxConcurrency
	if limit <= 0 {
		limit = maxParcelConcurrency
	}
	sendCtx := ctx
	var waveTimeout time.Duration
	if deadline, ok := ctx.Deadline(); ok {
		rem := time.Until(deadline)
		headroom := min(maxAckHeadroom, max(minAckHeadroom, rem/5))
		if rem <= headroom {
			for i, job := range jobs {
				outcomes[i] = parcelOutcome{deferred: true, shipped: shipped{undone: job.pc.raw, err: context.DeadlineExceeded}}
			}
			return outcomes
		}
		sendBudget := rem - headroom
		var cancelSend context.CancelFunc
		sendCtx, cancelSend = context.WithDeadline(ctx, deadline.Add(-headroom))
		defer cancelSend()
		if waves := (len(jobs) + limit - 1) / limit; waves > 1 {
			waveTimeout = sendBudget / time.Duration(waves)
		}
	}

	var mu sync.Mutex
	send := func(ctx context.Context, job parcelJob, part []spool.Event, out *parcelOutcome) ([]spool.Event, error) {
		recheck := p.serverKey && out.retried
		keyChanged := recheck && p.serverKeyChanged(job)
		mu.Lock()
		project, sendEvents, sendRaw, reheld := p.revalidate(job.pc, part, lane)
		var sender *otlpSender
		var wireEvents []spool.Event
		if len(sendEvents) > 0 {
			if keyChanged || recheck && p.keySignInChanged(job) || p.wrongEnvironment(job.cfg, project) || p.wrongServerKeyProject(job.cfg, project) || (p.serverKey && project.ProjectID != job.pc.project.ProjectID) {
				reheld = append(reheld, sendRaw...)
				sendEvents = nil
			} else {
				out.project = project
				if out.endpoint == "" {
					out.endpoint = p.r.Endpoint(job.cfg, project.ProjectID)
				}
				sender = &otlpSender{
					Endpoint:    out.endpoint,
					APIKey:      job.key,
					ProjectID:   project.ProjectID,
					NameProject: !p.serverKey,
					Version:     p.r.Version,
					HTTP:        p.http,
				}
				if !p.serverKey && p.r.EnrolledUser != nil {
					sender.UserID = p.r.EnrolledUser(job.pc.profile, project, out.endpoint, p.account)
				}
				wireEvents = wire(sendEvents)
			}
		}
		if len(sendEvents) > 0 && !p.serverKey && p.r.SignIn != nil && p.r.SignIn.Account() != p.account {
			reheld = append(reheld, sendRaw...)
			sendEvents = nil
		}
		mu.Unlock()
		out.reheld = append(out.reheld, reheld...)
		if len(sendEvents) == 0 {
			return nil, nil
		}
		_, err := sender.Send(ctx, wireEvents)
		return sendRaw, err
	}
	flushEnd, _ := sendCtx.Deadline()
	runOne := func(i int, job parcelJob) {
		reqCtx := sendCtx
		if waveTimeout > 0 {
			var cancelReq context.CancelFunc
			reqCtx, cancelReq = context.WithTimeout(sendCtx, waveTimeout)
			defer cancelReq()
		}
		out := &outcomes[i]
		failedBefore := !p.s.RetryAt(job.dest).IsZero()
		out.retried = failedBefore || p.extra[job.dest] > 0 || slices.ContainsFunc(job.pc.raw, func(e spool.Event) bool { return !e.RefusedAt.IsZero() })
		out.shipped = ship(reqCtx, flushEnd, func(ctx context.Context, part []spool.Event) ([]spool.Event, error) {
			return send(ctx, job, part, out)
		}, job.pc.raw, failedBefore, p.extra[job.dest], p.r.currentTime())
	}

	if len(jobs) == 1 || limit == 1 {
		for i, job := range jobs {
			runOne(i, job)
		}
		return outcomes
	}
	sem := make(chan struct{}, min(limit, len(jobs)))
	var wg sync.WaitGroup
	for i, job := range jobs {
		sem <- struct{}{}
		wg.Add(1)
		go func(idx int, j parcelJob) {
			defer wg.Done()
			defer func() { <-sem }()
			runOne(idx, j)
		}(i, job)
	}
	wg.Wait()
	return outcomes
}

func (p *pass) profileConfig(profile string) (*config.Config, bool) {
	if profile == p.cfg.ProfileName {
		return p.cfg, true
	}
	if cfg, cached := p.profiles[profile]; cached {
		return cfg, cfg != nil
	}
	file, err := config.LoadFile(p.r.ConfigDir)
	if err != nil || file.Profiles[profile] == nil {
		p.profiles[profile] = nil
		return nil, false
	}
	cfg, err := config.Load(p.r.ConfigDir, p.r.StateDir, config.Overrides{Profile: profile})
	if err != nil || cfg.ServerKeySignIn != p.serverKey {
		p.profiles[profile] = nil
		return nil, false
	}
	if p.r.OTLPPinned {
		cfg.OTLPURL = p.cfg.OTLPURL
	}
	p.profiles[profile] = cfg
	return cfg, true
}

func (p *pass) wrongEnvironment(cfg *config.Config, project routing.Project) bool {
	if cfg == nil {
		return true
	}
	if p.cfg.AuthURL != "" && cfg.AuthURL != "" && !sameHost(cfg.AuthURL, p.cfg.AuthURL) {
		return true
	}
	if cfg.AuthURL == "" {
		return false
	}
	if project.AuthURL != "" && !sameHost(project.AuthURL, cfg.AuthURL) {
		return true
	}
	if p.serverKey && !sameHost(cfg.ServerKeyAuthURL, cfg.AuthURL) {
		return true
	}
	return false
}

func (p *pass) serverKeyChanged(job parcelJob) bool {
	key, err := keystore.Get(p.r.ConfigDir, job.cfg.Project)
	return err != nil || key != job.key
}

func (p *pass) keySignInChanged(job parcelJob) bool {
	file, err := config.LoadFile(p.r.ConfigDir)
	if err != nil || file.Profiles[job.pc.profile] == nil {
		return true
	}
	saved := file.Profiles[job.pc.profile]
	return !saved.ServerKeySignIn || saved.Project != job.cfg.Project || !sameHost(saved.ServerKeyAuthURL, job.cfg.ServerKeyAuthURL)
}

func (p *pass) wrongServerKeyProject(cfg *config.Config, project routing.Project) bool {
	return p.serverKey && (cfg == nil || !cfg.ServerKeySignIn || cfg.Project == "" || project.ProjectID != cfg.Project)
}

func retryDest(enrollment string) string { return "enrollment/" + enrollment }

type parcelKey struct{ profile, enrollment string }

type parcel struct {
	profile    string
	enrollment string
	state      routing.State
	project    routing.Project
	raw        []spool.Event
	events     []spool.Event
}
