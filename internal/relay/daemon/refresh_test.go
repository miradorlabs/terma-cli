package daemon

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
)

type clock struct {
	mu      sync.Mutex
	now     time.Time
	ticks   chan time.Time
	waiting chan struct{}
}

func newClock() *clock {
	return &clock{now: time.Unix(1_800_000_000, 0), ticks: make(chan time.Time), waiting: make(chan struct{}, 16)}
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) After(time.Duration) <-chan time.Time {
	c.waiting <- struct{}{}
	return c.ticks
}

func (c *clock) step(t *testing.T, d time.Duration) {
	t.Helper()
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
	c.ticks <- c.now
	select {
	case <-c.waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("the refresher did not come back to wait")
	}
}

type refresher struct {
	*PolicyRefresher
	clock  *clock
	calls  chan string
	cancel context.CancelFunc
	done   chan struct{}
}

func startRefresher(t *testing.T, projects func() []string, fetched func(string) time.Time, refresh func(context.Context, string) error) *refresher {
	t.Helper()
	c := newClock()
	r := &refresher{clock: c, calls: make(chan string, 16), done: make(chan struct{})}
	r.PolicyRefresher = &PolicyRefresher{Interval: time.Minute, Discover: 5 * time.Second, Projects: projects, Fetched: fetched,
		Refresh: func(ctx context.Context, project string) error {
			r.calls <- project
			return refresh(ctx, project)
		},
		Now: c.Now, After: c.After}
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	go func() { r.Run(ctx); close(r.done) }()
	<-c.waiting
	t.Cleanup(func() {
		cancel()
		<-r.done
	})
	return r
}

func (r *refresher) fetched(t *testing.T, want ...string) {
	t.Helper()
	for range want {
		select {
		case project := <-r.calls:
			if !contains(want, project) {
				t.Fatalf("fetched %s, want %v", project, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no fetch of %v", want)
		}
	}
	select {
	case project := <-r.calls:
		t.Fatalf("fetched %s as well", project)
	case <-time.After(20 * time.Millisecond):
	}
}

func contains(s []string, v string) bool {
	return slices.Contains(s, v)
}

func none(string) time.Time { return time.Time{} }

func TestRefresherFetchesEachProjectOncePerInterval(t *testing.T) {
	t.Parallel()
	r := startRefresher(t, func() []string { return []string{"a"} }, none, func(context.Context, string) error { return nil })
	r.fetched(t, "a")
	for range 11 {
		r.clock.step(t, 5*time.Second)
	}
	r.fetched(t)
	r.clock.step(t, 5*time.Second)
	r.fetched(t, "a")
}

func TestRefresherWaitsForACachedPolicyToAge(t *testing.T) {
	t.Parallel()
	fetchedAt := newClock().Now().Add(-30 * time.Second)
	r := startRefresher(t, func() []string { return []string{"a"} }, func(string) time.Time { return fetchedAt },
		func(context.Context, string) error { return nil })
	r.fetched(t)
	r.clock.step(t, 25*time.Second)
	r.fetched(t)
	r.clock.step(t, 5*time.Second)
	r.fetched(t, "a")
}

func TestRefresherThrottlesARefusedFetch(t *testing.T) {
	t.Parallel()
	r := startRefresher(t, func() []string { return []string{"a"} }, none, func(context.Context, string) error { return errors.New("refused") })
	r.fetched(t, "a")
	for range 6 {
		r.clock.step(t, 5*time.Second)
	}
	r.fetched(t)
	r.clock.step(t, time.Minute)
	r.fetched(t, "a")
}

func TestRefresherDiscoversAProjectWhileAFetchHangs(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	projects := []string{"a"}
	release := make(chan struct{})
	r := startRefresher(t, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), projects...)
	}, none, func(ctx context.Context, project string) error {
		if project == "a" {
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return nil
	})
	r.fetched(t, "a")
	mu.Lock()
	projects = append(projects, "b")
	mu.Unlock()
	r.clock.step(t, time.Minute)
	r.fetched(t, "b")
	close(release)
}
