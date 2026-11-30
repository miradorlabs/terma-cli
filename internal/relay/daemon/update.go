package daemon

import (
	"context"
	"math/rand/v2"
	"time"
)

const UpdateEvery = 5 * time.Minute

const updateQuiet = 30 * time.Second

var updatePauseWait = 12 * time.Hour

type Pass struct {
	Installed string
	Replaced  bool
}

type Updater struct {
	Update func(ctx context.Context) (Pass, error)
	Every  time.Duration
	Logf   func(format string, args ...any)
	After  func(time.Duration) <-chan time.Time
	Jitter func(time.Duration) time.Duration
}

func (u Updater) Run(ctx context.Context, installed chan<- Pass) {
	if u.Every <= 0 {
		return
	}
	after, jitter, logf := u.After, u.Jitter, u.Logf
	if after == nil {
		after = time.After
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	if jitter == nil {
		jitter = func(d time.Duration) time.Duration { return rand.N(d) }
	}
	wait := jitter(u.Every)
	for {
		select {
		case <-ctx.Done():
			return
		case <-after(wait):
		}
		pass, err := u.Update(ctx)
		switch {
		case err != nil && ctx.Err() != nil:
			return
		case err != nil:
			logf("automatic update failed: %v", err)
		case pass.Installed != "":
			if pass.Replaced {
				logf("replaced by terma %s, which another install put in place; restarting on it once no agent is exporting", pass.Installed)
			} else {
				logf("installed terma %s; restarting on it once no agent is exporting", pass.Installed)
			}
			select {
			case installed <- pass:
			case <-ctx.Done():
				return
			}
		}
		wait = u.Every + jitter(u.Every)
	}
}
