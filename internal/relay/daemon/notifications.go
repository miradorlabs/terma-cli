package daemon

import (
	"context"
	"math/rand/v2"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/notifications"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

const (
	NotificationsEvery       = time.Minute
	notificationsMinWait     = 30 * time.Second
	notificationsMaxWait     = time.Minute
	notificationsWindow      = 2 * time.Hour
	notificationsFetches     = 4
	notificationsTimeout     = 10 * time.Second
	notificationsUnsupported = 6 * time.Hour
	notificationsSignInRetry = 30 * time.Minute
)

type Notifier struct {
	Deps     Deps
	StateDir string
	Router   relay.Router
	Now      func() time.Time

	mu        sync.Mutex
	hostUntil map[string]time.Time
	signedOut map[string]signedOutPause
}

type signedOutPause struct {
	stamp string
	until time.Time
}

type notifyJob struct {
	sub     notifications.Sub
	cp      committedProfile
	project routing.Project
}

func BindNotifications(d Deps, stateDir string, router relay.Router) func(context.Context) {
	return (&Notifier{Deps: d, StateDir: stateDir, Router: router}).Run
}

func (n *Notifier) Run(ctx context.Context) {
	if n.Deps.PendingNotifications == nil || n.Router == nil {
		return
	}
	wait := time.NewTimer(notificationsWait())
	defer wait.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-wait.C:
			n.Pass(ctx)
			wait.Reset(notificationsWait())
		}
	}
}

func notificationsWait() time.Duration {
	return notificationsMinWait + rand.N(notificationsMaxWait-notificationsMinWait)
}

func (n *Notifier) now() time.Time {
	if n.Now != nil {
		return n.Now()
	}
	return time.Now()
}

func (n *Notifier) Pass(ctx context.Context) {
	if !notifications.ServerNotes || !notifications.Enabled(n.StateDir) {
		return
	}
	now := n.now()
	subs := notifications.Subscriptions(n.StateDir, now, notificationsWindow)
	if len(subs) == 0 || n.Deps.LoadConfig == nil {
		return
	}
	active, err := n.Deps.LoadConfig()
	if err != nil || active == nil {
		return
	}
	sem := make(chan struct{}, notificationsFetches)
	var wg sync.WaitGroup
	for _, sub := range subs {
		select {
		case <-ctx.Done():
			wg.Wait()
			return
		case sem <- struct{}{}:
		}
		job, ok := n.plan(sub, active, n.now())
		if !ok {
			<-sem
			continue
		}
		wg.Go(func() {
			defer func() { <-sem }()
			n.fetch(ctx, job)
		})
	}
	wg.Wait()
}

func (n *Notifier) plan(sub notifications.Sub, active *config.Config, now time.Time) (notifyJob, bool) {
	if !notifications.Enabled(n.StateDir) {
		return notifyJob{}, false
	}
	raw, live := claim.Read(n.StateDir, sub.ID, now)
	if !live || raw.Kind == "" && raw.ProjectID == "" || raw.Account != sub.Account {
		return notifyJob{}, false
	}
	routed := n.Router.Route(relay.Record{Session: sub.ID, Account: sub.Account, Placement: raw, Placed: true, At: now})
	if routed.Outcome != relay.Send || routed.Queued.Account != sub.Account {
		return notifyJob{}, false
	}
	cp, ok := n.Deps.committedFor(routed.Queued.Profile, active)
	if !ok || cp.st.Account != sub.Account || cp.cfg.ServerKeySignIn {
		return notifyJob{}, false
	}
	t, ok := cp.st.Project(routed.Queued.Enrollment)
	if !ok || t.AuthURL != cp.cfg.AuthURL || !t.Policy.Validated() || t.Policy.Expired(now) {
		return notifyJob{}, false
	}
	rc := n.Router.Recheck(routed.Queued.Enrollment, sub.Account)
	if rc.StateID() != cp.st.StateID || rc.Entry(routed.Queued).Verdict != relay.SendNow {
		return notifyJob{}, false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if now.Before(n.hostUntil[t.AuthURL]) {
		return notifyJob{}, false
	}
	key := signedOutKey(cp.cfg.ProfileName, t)
	if pause, stopped := n.signedOut[key]; stopped {
		if now.Before(pause.until) && pause.stamp == routingStamp(cp.st, t) {
			return notifyJob{}, false
		}
		delete(n.signedOut, key)
	}
	return notifyJob{sub: sub, cp: cp, project: t}, true
}

func signedOutKey(profile string, t routing.Project) string {
	return profile + "\x00" + t.EnrollmentID
}

func routingStamp(st routing.State, t routing.Project) string {
	return st.Account + "\x00" + st.StateID + "\x00" + strconv.FormatInt(st.ConsentGeneration, 10) + "\x00" + t.EnrollmentID + "\x00" + string(t.LastError) + "\x00" + strconv.FormatBool(t.SignInNeeded)
}

func (n *Notifier) fetch(ctx context.Context, j notifyJob) {
	ctx, cancel := context.WithTimeout(ctx, notificationsTimeout)
	defer cancel()
	s, owner := j.sub.Session, notifications.Owner{Account: j.sub.Account, Project: j.project.ProjectID}
	req := notifications.Request{Harness: s.Harness, SessionID: s.ID, Since: notifications.ReadCursor(n.StateDir, s, owner)}
	resp, err := n.Deps.PendingNotifications(ctx, j.cp.cfg, owner.Account, j.project, req)
	if err != nil {
		n.refused(err, j)
		return
	}
	if slices.ContainsFunc(resp.Notifications, func(x notifications.Notification) bool {
		return x.Harness != "" && x.Harness != s.Harness || x.SessionID != "" && x.SessionID != s.ID
	}) {
		return
	}
	if notifications.Deliver(n.StateDir, s, owner, resp.Notifications) != nil {
		return
	}
	_ = notifications.WriteCursor(n.StateDir, s, owner, resp.NextSince)
}

func (n *Notifier) refused(err error, j notifyJob) {
	refusal, after := notifications.RefusalOf(err)
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.hostUntil == nil {
		n.hostUntil, n.signedOut = map[string]time.Time{}, map[string]signedOutPause{}
	}
	now := n.now()
	until := func(d time.Duration) {
		if at := now.Add(d); at.After(n.hostUntil[j.project.AuthURL]) {
			n.hostUntil[j.project.AuthURL] = at
		}
	}
	switch refusal {
	case notifications.Throttled:
		if after <= 0 {
			after = NotificationsEvery
		}
		until(after)
	case notifications.Unsupported:
		until(notificationsUnsupported)
	case notifications.SignedOut:
		n.signedOut[signedOutKey(j.cp.cfg.ProfileName, j.project)] = signedOutPause{
			stamp: routingStamp(j.cp.st, j.project),
			until: now.Add(notificationsSignInRetry),
		}
	}
}
