package daemon

import (
	"context"
	"sync"
	"time"
)

type PolicyRefresher struct {
	Interval time.Duration
	Every    func(project string) time.Duration
	Discover time.Duration
	Projects func() []string
	Fetched  func(project string) time.Time
	Refresh  func(ctx context.Context, project string) error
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

func (p *PolicyRefresher) intervalFor(project string) time.Duration {
	if p.Every != nil {
		if d := p.Every(project); d > 0 {
			return d
		}
	}
	return p.Interval
}

func (p *PolicyRefresher) Nudge(project string) {
	if project == "" {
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
	if p.inFlight[project] {
		p.pending[project] = true
	} else {
		p.next[project] = time.Time{}
		delete(p.every, project)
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
		for _, project := range p.due() {
			fetches.Go(func() {
				_ = p.Refresh(ctx, project)
				every := p.intervalFor(project)
				p.mu.Lock()
				p.inFlight[project] = false
				if p.pending[project] {
					delete(p.pending, project)
					p.next[project] = time.Time{}
					delete(p.every, project)
					p.mu.Unlock()
					select {
					case wake <- struct{}{}:
					default:
					}
					return
				}
				p.every[project] = every
				p.next[project] = p.Now().Add(every)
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
	projects := p.Projects()
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.Now()
	var out []string
	for _, project := range projects {
		if p.inFlight[project] {
			continue
		}
		curEvery := p.intervalFor(project)
		next, known := p.next[project]
		if !known || (!next.IsZero() && p.every[project] != curEvery) {
			next = now
			if at := p.Fetched(project); !at.IsZero() {
				next = at.Add(curEvery)
			}
			p.every[project] = curEvery
		}
		if now.Before(next) {
			p.next[project] = next
			continue
		}
		p.inFlight[project] = true
		out = append(out, project)
	}
	return out
}
