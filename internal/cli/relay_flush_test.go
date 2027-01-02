package cli

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/spool"
)

type queueClock struct {
	t       *testing.T
	q       hookQueue
	now     time.Time
	flushes int
}

func newQueueClock(t *testing.T) *queueClock {
	s, err := spool.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.Bind("acct")
	c := &queueClock{t: t, now: time.Now()}
	c.q = hookQueue{spool: s, flush: func() { c.flushes++ }}
	return c
}

func (c *queueClock) queue() {
	c.t.Helper()
	if err := c.q.spool.Append(spool.Event{Name: "terma.commit"}); err != nil {
		c.t.Fatal(err)
	}
}

func (c *queueClock) flushesOver(d time.Duration) int {
	before := c.flushes
	for end := c.now.Add(d); c.now.Before(end); {
		c.now = c.now.Add(hookQueueEvery)
		c.q.check(c.now)
	}
	return c.flushes - before
}

func TestAnEmptyHookQueueStartsNothing(t *testing.T) {
	t.Parallel()
	c := newQueueClock(t)
	if n := c.flushesOver(24 * time.Hour); n != 0 {
		t.Fatalf("%d flushes of a queue that was never written", n)
	}
	c.queue()
	c.q.flush = func() {
		c.flushes++
		c.q.spool.Flush(t.Context(), spool.SenderFunc(func(context.Context, []spool.Event) ([]spool.Event, error) { return nil, nil }), spool.FlushOptions{})
	}
	if n := c.flushesOver(24 * time.Hour); n != 1 {
		t.Fatalf("%d flushes of one event, want 1 and none once the queue is empty", n)
	}
}

func TestAQueueLeftByAnOutageIsFlushedAtItsRetryTime(t *testing.T) {
	t.Parallel()
	for name, fail := range map[string]func(c *queueClock) time.Time{
		"one project's window": func(c *queueClock) time.Time {
			c.q.spool.DestinationFailed("enrollment/a", c.now)
			return c.q.spool.DestinationFailed("enrollment/a", c.now.Add(10*time.Minute))
		},
		"the whole queue's window": func(c *queueClock) time.Time {
			c.q.spool.Flush(t.Context(), spool.SenderFunc(func(context.Context, []spool.Event) ([]spool.Event, error) {
				return nil, errors.New("offline")
			}), spool.FlushOptions{Now: c.now.Add(10 * time.Minute)})
			return c.q.spool.NextAttempt()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newQueueClock(t)
			c.queue()
			due := fail(c)
			if n := c.flushesOver(due.Sub(c.now) - hookQueueEvery); n != 0 {
				t.Fatalf("%d flushes before the retry time", n)
			}
			if n := c.flushesOver(2 * hookQueueEvery); n != 1 {
				t.Fatalf("%d flushes once the retry time passed, want 1", n)
			}
			moved := c.q.spool.DestinationFailed("enrollment/a", c.now)
			c.q.spool.Flush(t.Context(), spool.SenderFunc(func(_ context.Context, e []spool.Event) ([]spool.Event, error) { return e, nil }), spool.FlushOptions{Now: c.now})
			if n := c.flushesOver(moved.Sub(c.now) - hookQueueEvery); n != 0 {
				t.Fatalf("%d flushes inside the next window", n)
			}
			if n := c.flushesOver(2 * hookQueueEvery); n != 1 {
				t.Fatalf("%d flushes after the next window, want 1", n)
			}
		})
	}
}

func TestAWindowThatPassedDoesNotHideTheNextOne(t *testing.T) {
	t.Parallel()
	c := newQueueClock(t)
	c.queue()
	c.q.spool.DestinationFailed("enrollment/removed", c.now.Add(-time.Hour))
	c.flushesOver(3 * time.Hour)
	due := c.q.spool.DestinationFailed("enrollment/a", c.now)
	if n := c.flushesOver(due.Sub(c.now) - hookQueueEvery); n != 0 {
		t.Fatalf("%d flushes before the retry time", n)
	}
	if n := c.flushesOver(2 * hookQueueEvery); n != 1 {
		t.Fatalf("%d flushes once the retry time passed, want 1", n)
	}
}

func TestEachOpenWindowGetsItsRetry(t *testing.T) {
	t.Parallel()
	c := newQueueClock(t)
	c.queue()
	later := c.q.spool.DestinationFailed("enrollment/later", c.now.Add(time.Hour))
	sooner := c.q.spool.DestinationFailed("enrollment/sooner", c.now.Add(10*time.Minute))
	for _, due := range []time.Time{sooner, later} {
		if n := c.flushesOver(due.Sub(c.now) - hookQueueEvery); n != 0 {
			t.Fatalf("%d flushes before the retry time", n)
		}
		if n := c.flushesOver(2 * hookQueueEvery); n != 1 {
			t.Fatalf("%d flushes once the retry time passed, want 1", n)
		}
	}
}

func TestAQueueNothingCanSendIsTriedLessAndLess(t *testing.T) {
	t.Parallel()
	c := newQueueClock(t)
	c.queue()
	if n := c.flushesOver(24 * time.Hour); n < 24 || n > 30 {
		t.Fatalf("%d flushes in a day of events held for a sign-in, want about one an hour", n)
	}
}

func TestAQueueStillBeingWrittenIsLeftToItsHooks(t *testing.T) {
	t.Parallel()
	c := newQueueClock(t)
	c.queue()
	c.q.check(time.Now())
	if c.flushes != 0 {
		t.Fatal("a flush was started for an event queued just now")
	}
}
