package daemon

import (
	"context"
	"sync"
	"time"
)

type PolicyRefresher struct {
	Interval time.Duration
	Every    func(team string) time.Duration
	Discover time.Duration
	Teams    func() []string
	Fetched  func(team string) time.Time
	Refresh  func(ctx context.Context, team string) error
	Now      func() time.Time
	After    func(time.Duration) <-chan time.Time

	mu       sync.Mutex
	next     map[string]time.Time
	every    map[string]time.Duration
	inFlight map[string]bool
	pending  map[string]bool
	wake     chan struct{}
}

func (p *PolicyRefresher) wakeChan() chan struct{} {
	if p.wake == nil {
		p.wake = make(chan struct{}, 1)
	}
	return p.wake
}

func (p *PolicyRefresher) intervalFor(team string) time.Duration {
	if p.Every != nil {
		if d := p.Every(team); d > 0 {
			return d
		}
	}
	return p.Interval
}

func (p *PolicyRefresher) Nudge(team string) {
	if team == "" {
		return
	}
	p.mu.Lock()
	if p.next == nil {
		p.next = map[string]time.Time{}
	}
	if p.every == nil {
		p.every = map[string]time.Duration{}
	}
	if p.pending == nil {
		p.pending = map[string]bool{}
	}
	if p.inFlight[team] {
		p.pending[team] = true
	} else {
		p.next[team] = time.Time{}
		delete(p.every, team)
	}
	ch := p.wakeChan()
	p.mu.Unlock()
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (p *PolicyRefresher) Run(ctx context.Context) {
	if p.Now == nil {
		p.Now = time.Now
	}
	if p.After == nil {
		p.After = time.After
	}
	p.mu.Lock()
	if p.next == nil {
		p.next = map[string]time.Time{}
	}
	if p.every == nil {
		p.every = map[string]time.Duration{}
	}
	if p.inFlight == nil {
		p.inFlight = map[string]bool{}
	}
	if p.pending == nil {
		p.pending = map[string]bool{}
	}
	wake := p.wakeChan()
	p.mu.Unlock()
	var fetches sync.WaitGroup
	defer fetches.Wait()
	for {
		for _, team := range p.due() {
			fetches.Go(func() {
				_ = p.Refresh(ctx, team)
				every := p.intervalFor(team)
				p.mu.Lock()
				p.inFlight[team] = false
				if p.pending[team] {
					delete(p.pending, team)
					p.next[team] = time.Time{}
					delete(p.every, team)
					p.mu.Unlock()
					select {
					case wake <- struct{}{}:
					default:
					}
					return
				}
				p.every[team] = every
				p.next[team] = p.Now().Add(every)
				p.mu.Unlock()
			})
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-p.After(p.Discover):
		}
	}
}

func (p *PolicyRefresher) due() []string {
	teams := p.Teams()
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.Now()
	var out []string
	for _, team := range teams {
		if p.inFlight[team] {
			continue
		}
		curEvery := p.intervalFor(team)
		next, known := p.next[team]
		if !known || (!next.IsZero() && p.every[team] != curEvery) {
			next = now
			if at := p.Fetched(team); !at.IsZero() {
				next = at.Add(curEvery)
			}
			p.every[team] = curEvery
		}
		if now.Before(next) {
			p.next[team] = next
			continue
		}
		p.inFlight[team] = true
		out = append(out, team)
	}
	return out
}
