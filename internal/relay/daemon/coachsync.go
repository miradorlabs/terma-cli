package daemon

import (
	"context"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/notifications"
	"github.com/miradorlabs/terma-cli/internal/relay"
)

const coachEvery = 15 * time.Minute

type CoachSync struct {
	Deps     Deps
	StateDir string
	Getenv   func(string) string
	Now      func() time.Time

	mu    sync.Mutex
	until map[string]time.Time
}

func BindCoachSync(d Deps, stateDir string) func(context.Context) {
	return (&CoachSync{Deps: d, StateDir: stateDir}).Run
}

func (s *CoachSync) Run(ctx context.Context) {
	_ = notifications.DefaultOn(s.StateDir, s.now())
	if s.Deps.SyncCoachGuide == nil || s.Deps.LoadConfig == nil {
		return
	}
	for ctx.Err() == nil {
		s.Pass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(coachEvery + rand.N(3*time.Minute)):
		}
	}
}

func (s *CoachSync) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *CoachSync) Pass(ctx context.Context) {
	if s.Deps.SyncCoachGuide == nil || s.Deps.LoadConfig == nil || coach.EnvOff(s.Getenv) {
		return
	}
	now := s.now()
	if _, active := notifications.Active(s.StateDir, now); !active {
		return
	}
	cfg, err := s.Deps.LoadConfig()
	if err != nil || cfg == nil || cfg.ServerKeySignIn || cfg.APIKey != "" {
		return
	}
	key := cfg.APIURL
	s.mu.Lock()
	until := s.until[key]
	s.mu.Unlock()
	if now.Before(until) {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := s.Deps.SyncCoachGuide(ctx, cfg); err != nil {
		s.refused(key, err)
	}
}

func (s *CoachSync) refused(key string, err error) {
	refusal, after := notifications.RefusalOf(err)
	switch refusal {
	case notifications.Unsupported:
		after = 6 * time.Hour
	case notifications.SignedOut:
		after = 30 * time.Minute
	case notifications.Throttled:
		if after <= 0 {
			after = coachEvery
		}
	default:
		return
	}
	until := s.now().Add(after)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.until == nil {
		s.until = make(map[string]time.Time)
	}
	if until.After(s.until[key]) {
		s.until[key] = until
	}
}

func sessionGuides(stateDir, account, sessionID string) []relay.Guide {
	var out []relay.Guide
	for _, g := range coach.SessionGuides(stateDir, account, sessionID) {
		out = append(out, relay.Guide(g))
	}
	return out
}
