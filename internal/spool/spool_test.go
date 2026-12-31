package spool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/flock"
)

func TestAppendAndFlush(t *testing.T) {
	t.Parallel()
	s, err := openBound(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		if err := s.Append(Event{Name: "session.start", SessionID: "s1", Attrs: map[string]any{"i": i}}); err != nil {
			t.Fatal(err)
		}
	}
	if n, _, _ := s.Pending(); n != 5 {
		t.Fatalf("pending %d, want 5", n)
	}

	var batches [][]Event
	sender := SenderFunc(func(_ context.Context, events []Event) ([]Event, error) {
		batches = append(batches, events)
		return nil, nil
	})
	res := s.Flush(context.Background(), sender, FlushOptions{Batch: 2})
	if res.Err != nil || res.Sent != 5 || res.Dropped != 0 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(batches) != 3 || len(batches[0]) != 2 || len(batches[2]) != 1 {
		t.Fatalf("unexpected batching: %d batches", len(batches))
	}
	if batches[0][0].Attrs["i"].(float64) != 0 || batches[2][0].Attrs["i"].(float64) != 4 {
		t.Fatal("events delivered out of order")
	}
	if n, size, _ := s.Pending(); n != 0 || size != 0 {
		t.Fatalf("spool not drained: %d events, %d bytes", n, size)
	}
}

func TestFlushKeepsEventsOnFailureAndBacksOff(t *testing.T) {
	t.Parallel()
	s, _ := openBound(t.TempDir())
	_ = s.Append(Event{Name: "a"})
	_ = s.Append(Event{Name: "b"})
	now := time.Date(2026, 9, 7, 12, 0, 0, 0, time.UTC)
	boom := errors.New("collector down")
	fail := SenderFunc(func(context.Context, []Event) ([]Event, error) { return nil, boom })

	res := s.Flush(context.Background(), fail, FlushOptions{Now: now})
	if !errors.Is(res.Err, boom) || res.Sent != 0 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if n, _, _ := s.Pending(); n != 2 {
		t.Fatalf("events must survive a failed send, have %d", n)
	}
	next := s.NextAttempt()
	if next.Sub(now) != 30*time.Second {
		t.Fatalf("first backoff should be 30s, got %s", next.Sub(now))
	}

	called := false
	res = s.Flush(context.Background(), SenderFunc(func(context.Context, []Event) ([]Event, error) { called = true; return nil, nil }),
		FlushOptions{Now: now.Add(10 * time.Second)})
	if !res.Skipped || called {
		t.Fatalf("expected a skipped flush inside the backoff window: %+v called=%v", res, called)
	}
	res = s.Flush(context.Background(), SenderFunc(func(context.Context, []Event) ([]Event, error) { return nil, nil }),
		FlushOptions{Now: now.Add(10 * time.Second), Force: true})
	if res.Err != nil || res.Sent != 2 {
		t.Fatalf("forced flush failed: %+v", res)
	}
	if !s.NextAttempt().IsZero() {
		t.Fatal("backoff should clear after success")
	}
}

func TestBackoffDoubles(t *testing.T) {
	t.Parallel()
	s, _ := openBound(t.TempDir())
	_ = s.Append(Event{Name: "a"})
	now := time.Date(2026, 9, 7, 12, 0, 0, 0, time.UTC)
	fail := SenderFunc(func(context.Context, []Event) ([]Event, error) { return nil, errors.New("no") })
	s.Flush(context.Background(), fail, FlushOptions{Now: now})
	s.Flush(context.Background(), fail, FlushOptions{Now: now.Add(31 * time.Second), Force: true})
	if got := s.NextAttempt().Sub(now.Add(31 * time.Second)); got != 60*time.Second {
		t.Fatalf("second backoff %s, want 60s", got)
	}
}

func TestFlushSkipsTornLinesAndKeepsConcurrentAppends(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, _ := openBound(dir)
	_ = s.Append(Event{Name: "ok"})
	f, _ := os.OpenFile(filepath.Join(dir, EventsFile), os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = f.WriteString("{not json\n")
	f.Close()
	_ = s.Append(Event{Name: "ok2"})

	sender := SenderFunc(func(_ context.Context, events []Event) ([]Event, error) {
		return nil, s.Append(Event{Name: "late"})
	})
	res := s.Flush(context.Background(), sender, FlushOptions{Batch: 10})
	if res.Err != nil || res.Sent != 2 || res.Expired != 0 || res.Pruned != 0 || res.Dropped != 1 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if n, _, _ := s.Pending(); n != 1 {
		t.Fatalf("the late append must survive, pending=%d", n)
	}
}

func TestATornTailCostsOnlyItself(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, _ := openBound(dir)
	tear := func() {
		t.Helper()
		f, err := os.OpenFile(filepath.Join(dir, EventsFile), os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(`{"name":"torn","acc`); err != nil {
			t.Fatal(err)
		}
	}
	add := func(name string) {
		t.Helper()
		if err := s.Append(Event{Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	flush := func(hold string) ([]string, Result) {
		t.Helper()
		var sent []string
		res := s.Flush(context.Background(), SenderFunc(func(_ context.Context, events []Event) (held []Event, err error) {
			for _, e := range events {
				if e.Name == hold {
					held = append(held, e)
					continue
				}
				sent = append(sent, e.Name)
			}
			return held, nil
		}), FlushOptions{})
		if res.Err != nil {
			t.Fatal(res.Err)
		}
		return sent, res
	}

	add("before")
	tear()
	add("after")
	add("last")
	tear()
	if sent, res := flush("last"); !slices.Equal(sent, []string{"before", "after"}) || res.Dropped != 1 || res.Held != 1 {
		t.Fatalf("appending after a torn line: sent %v, %+v", sent, res)
	}
	if sent, res := flush(""); !slices.Equal(sent, []string{"last"}) || res.Dropped != 1 {
		t.Fatalf("requeueing after a torn line: sent %v, %+v", sent, res)
	}
}

func TestHeldEventsRequeueWithoutLooping(t *testing.T) {
	t.Parallel()
	s, err := openBound(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		name := "deliverable"
		if i%2 == 1 {
			name = "held"
		}
		if err := s.Append(Event{Name: name, Attrs: map[string]any{"i": i}}); err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	holder := SenderFunc(func(_ context.Context, events []Event) ([]Event, error) {
		calls++
		var held []Event
		for _, e := range events {
			if e.Name == "held" {
				held = append(held, e)
			}
		}
		return held, nil
	})
	res := s.Flush(context.Background(), holder, FlushOptions{Batch: 2})
	if res.Err != nil || res.Sent != 3 || res.Held != 2 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if calls != 3 {
		t.Fatalf("sender called %d times, want 3 (the re-queued events must not be chased)", calls)
	}
	left, err := s.Peek(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 2 || left[0].Name != "held" || left[1].Name != "held" {
		t.Fatalf("queue after flush = %+v", left)
	}
	if s.NextAttempt() != (time.Time{}) {
		t.Fatal("holding must not start a backoff")
	}
	res = s.Flush(context.Background(), SenderFunc(func(_ context.Context, events []Event) ([]Event, error) { return nil, nil }), FlushOptions{})
	if res.Sent != 2 || res.Held != 0 {
		t.Fatalf("second flush: %+v", res)
	}
	if n, _, _ := s.Pending(); n != 0 {
		t.Fatalf("pending after delivery = %d", n)
	}
}

func TestPartialDeliveryAcknowledgesWhatWentOutAndCarriesOn(t *testing.T) {
	t.Parallel()
	s, err := openBound(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"ok", "refused", "held", "ok", "refused", "held"}
	for i, name := range names {
		if err := s.Append(Event{Name: name, Attrs: map[string]any{"i": i}}); err != nil {
			t.Fatal(err)
		}
	}
	boom := errors.New("403 invalid key")
	calls, reported := 0, false
	sender := SenderFunc(func(_ context.Context, events []Event) ([]Event, error) {
		calls++
		var held, undelivered []Event
		for _, e := range events {
			switch e.Name {
			case "held":
				held = append(held, e)
			case "refused":
				undelivered = append(undelivered, e)
			}
		}
		if len(undelivered) == 0 {
			return held, nil
		}
		partial := &PartialDelivery{Undelivered: undelivered}
		if !reported {
			partial.Err, reported = boom, true
		}
		return held, partial
	})
	now := time.Date(2026, 9, 27, 13, 0, 0, 0, time.UTC)
	res := s.Flush(context.Background(), sender, FlushOptions{Batch: 2, Now: now})
	if !errors.Is(res.Err, boom) {
		t.Fatalf("a partial delivery must end the pass as a failure: %+v", res)
	}
	if res.Sent != 2 || res.Held != 2 || res.Failed != 2 {
		t.Fatalf("counts = sent %d held %d failed %d, want 2 2 2", res.Sent, res.Held, res.Failed)
	}
	if calls != 3 {
		t.Fatalf("sender called %d times, want 3 (every batch of the snapshot, and none of the re-queued)", calls)
	}
	left, err := s.Peek(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 4 {
		t.Fatalf("queue after flush = %+v, want the two refused and the two held", left)
	}
	for _, e := range left {
		if e.Name == "ok" {
			t.Fatalf("a delivered event stayed queued and would be sent again: %+v", left)
		}
	}
	if next := s.NextAttempt(); !next.IsZero() {
		t.Fatalf("a partial failure opened the spool-wide window (until %s): every destination would wait out the failed one's", next)
	}
	if !s.LastFlush().IsZero() {
		t.Fatal("a failed pass must not be recorded as a completed flush")
	}

	res = s.Flush(context.Background(), SenderFunc(func(context.Context, []Event) ([]Event, error) { return nil, nil }), FlushOptions{Force: true})
	if res.Err != nil || res.Sent != 4 || !s.NextAttempt().IsZero() {
		t.Fatalf("retry after the refusal cleared: %+v next=%s", res, s.NextAttempt())
	}
}

func TestPartialDeliveryThatOnlyDefersIsNotAFailure(t *testing.T) {
	t.Parallel()
	s, err := openBound(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Append(Event{Name: "a"})
	_ = s.Append(Event{Name: "b"})
	res := s.Flush(context.Background(), SenderFunc(func(_ context.Context, events []Event) ([]Event, error) {
		return nil, &PartialDelivery{Undelivered: events[1:]}
	}), FlushOptions{})
	if res.Err != nil || res.Sent != 1 || res.Failed != 1 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if !s.NextAttempt().IsZero() {
		t.Fatal("a deferral opened the spool-wide window")
	}
	if left, _ := s.Peek(10); len(left) != 1 || left[0].Name != "b" {
		t.Fatalf("queue = %+v, want the deferred event", left)
	}
}

func TestPartialDeliveryClearsAStaleSpoolWideWindow(t *testing.T) {
	t.Parallel()
	s, err := openBound(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.recordFailure(time.Now())
	_ = s.Append(Event{Name: "a"})
	res := s.Flush(context.Background(), SenderFunc(func(_ context.Context, events []Event) ([]Event, error) {
		return nil, &PartialDelivery{Undelivered: events, Err: errors.New("403")}
	}), FlushOptions{Force: true})
	if res.Err == nil {
		t.Fatal("the failure must be reported")
	}
	if !s.NextAttempt().IsZero() {
		t.Fatal("the stale spool-wide window survived a pass that reached every destination")
	}
}

func TestDestinationRetryWindows(t *testing.T) {
	t.Parallel()
	s, err := openBound(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 9, 27, 13, 0, 0, 0, time.UTC)
	if !s.RetryAt("a").IsZero() {
		t.Fatal("a destination with no failure has no window")
	}
	var waits []time.Duration
	for range 9 {
		waits = append(waits, s.DestinationFailed("a", now).Sub(now))
	}
	want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 32 * time.Minute, time.Hour, time.Hour}
	if !slices.Equal(waits, want) {
		t.Fatalf("waits = %v, want %v", waits, want)
	}
	s.DestinationFailed("b", now)
	if got := s.RetryWindows(now); len(got) != 2 || !got["a"].Equal(now.Add(time.Hour)) || !got["b"].Equal(now.Add(30*time.Second)) {
		t.Fatalf("open windows = %v", got)
	}
	if got := s.RetryWindows(now.Add(time.Minute)); len(got) != 1 {
		t.Fatalf("b's window closed after 30s; open = %v", got)
	}

	s.DestinationDelivered("a", now)
	if !s.RetryAt("a").IsZero() {
		t.Fatal("a delivery must close the window")
	}
	if got := s.DestinationFailed("a", now).Sub(now); got != 30*time.Second {
		t.Fatalf("after a delivery the next failure starts over, got %s", got)
	}
	if !s.NextAttempt().IsZero() {
		t.Fatal("a destination's window is not the spool's")
	}

	s.DestinationFailed("c", now.Add(MaxAge+2*time.Hour))
	if got := s.loadRetryWindows(); len(got) != 1 {
		t.Fatalf("windows closed past MaxAge were kept: %v", got)
	}
}

func TestFlushDropsEventsOlderThanMaxAge(t *testing.T) {
	t.Parallel()
	s, err := openBound(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.Bind("account-a")
	now := time.Now()
	if err := s.Append(Event{Time: now.Add(-MaxAge - time.Hour), Name: "stale", SessionID: "old"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(Event{Time: now.Add(-time.Hour), Name: "fresh", SessionID: "new"}); err != nil {
		t.Fatal(err)
	}
	var sent []Event
	res := s.Flush(context.Background(), SenderFunc(func(_ context.Context, evs []Event) ([]Event, error) {
		sent = append(sent, evs...)
		return nil, nil
	}), FlushOptions{Now: now, Force: true})
	if res.Err != nil || res.Expired != 1 || res.Sent != 1 || len(sent) != 1 || sent[0].Name != "fresh" {
		t.Fatalf("res %+v sent %+v", res, sent)
	}
	if rest, _ := s.Peek(10); len(rest) != 0 {
		t.Fatalf("stale event must leave the file with the batch: %+v", rest)
	}
}

func TestFlushMinIntervalSkipsARecentFlush(t *testing.T) {
	t.Parallel()
	s, err := openBound(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ok := SenderFunc(func(_ context.Context, evs []Event) ([]Event, error) { return nil, nil })
	if err := s.Append(Event{Time: now, Name: "a", SessionID: "s"}); err != nil {
		t.Fatal(err)
	}
	if res := s.Flush(context.Background(), ok, FlushOptions{Now: now, MinInterval: 2 * time.Minute}); res.Skipped || res.Sent != 1 {
		t.Fatalf("first flush must run: %+v", res)
	}
	if err := s.Append(Event{Time: now, Name: "b", SessionID: "s"}); err != nil {
		t.Fatal(err)
	}
	if res := s.Flush(context.Background(), ok, FlushOptions{Now: now.Add(30 * time.Second), MinInterval: 2 * time.Minute}); !res.Skipped {
		t.Fatalf("a flush 30s after the last must be skipped: %+v", res)
	}
	if res := s.Flush(context.Background(), ok, FlushOptions{Now: now.Add(3 * time.Minute), MinInterval: 2 * time.Minute}); res.Skipped || res.Sent != 1 {
		t.Fatalf("a flush past the interval must run: %+v", res)
	}
	if res := s.Flush(context.Background(), ok, FlushOptions{Now: now.Add(3*time.Minute + time.Second)}); res.Skipped {
		t.Fatalf("no interval means always flush: %+v", res)
	}
}

func TestWritableLeavesTheQueueExactlyAsItWas(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, _ := openBound(dir)
	for _, name := range []string{"a", "b", "c"} {
		if err := s.Append(Event{Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	before, err := os.ReadFile(filepath.Join(dir, EventsFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Writable(); err != nil {
		t.Fatalf("a writable spool must report writable: %v", err)
	}
	after, err := os.ReadFile(filepath.Join(dir, EventsFile))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("the queue changed:\n%q\n%q", before, after)
	}
	if n, _, err := s.Pending(); err != nil || n != 3 {
		t.Fatalf("pending=%d err=%v, want 3", n, err)
	}
	got, err := s.Peek(10)
	if err != nil || len(got) != 3 {
		t.Fatalf("peek=%v err=%v", got, err)
	}
	for i, want := range []string{"a", "b", "c"} {
		if got[i].Name != want {
			t.Fatalf("order changed: %v", got)
		}
	}
	var sent []Event
	res := s.Flush(context.Background(), SenderFunc(func(_ context.Context, evs []Event) ([]Event, error) {
		sent = append(sent, evs...)
		return nil, nil
	}), FlushOptions{})
	if res.Err != nil || res.Sent != 3 || len(sent) != 3 {
		t.Fatalf("res=%+v sent=%v", res, sent)
	}
	for _, e := range sent {
		if e.Name == probeEventName {
			t.Fatal("a probe line reached a sender")
		}
	}
}

func TestPeekLeavesTheQueueToTheHooks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, _ := openBound(dir)
	if err := s.Append(Event{Name: "a"}, Event{Name: "b"}); err != nil {
		t.Fatal(err)
	}
	unlock, err := flock.Lock(t.Context(), filepath.Join(dir, lockFile))
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if got, err := s.Peek(10); err != nil || len(got) != 2 {
		t.Fatalf("peek while a hook holds the queue = %v, %v; want both events without waiting for it", got, err)
	}
}

func TestWritableKeepsTheTimeOfTheLastEvent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, _ := openBound(dir)
	if err := s.Append(Event{Name: "a"}); err != nil {
		t.Fatal(err)
	}
	queued := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(filepath.Join(dir, EventsFile), queued, queued); err != nil {
		t.Fatal(err)
	}
	if err := s.Writable(); err != nil {
		t.Fatal(err)
	}
	if changed, ok := s.Queued(); !ok || !changed.Equal(queued) {
		t.Fatalf("the check moved the queue's last change from %v to %v", queued, changed)
	}
}

func TestWritableReportsAnUnwritableSpool(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, _ := openBound(dir)
	if err := os.Mkdir(filepath.Join(dir, EventsFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.Writable(); err == nil {
		t.Fatal("a spool whose queue cannot be written must report an error")
	}
}

func TestBindStampsTheAccount(t *testing.T) {
	t.Parallel()
	s, err := openBound(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.Bind("aaaaaaaaaaaaaaaa")
	if err := s.Append(Event{Name: "bound"}, Event{Name: "own", Account: "bbbbbbbbbbbbbbbb"}); err != nil {
		t.Fatal(err)
	}
	var got []Event
	s.Flush(t.Context(), SenderFunc(func(_ context.Context, events []Event) ([]Event, error) {
		got = append(got, events...)
		return nil, nil
	}), FlushOptions{Force: true})
	if len(got) != 2 || got[0].Account != "aaaaaaaaaaaaaaaa" || got[1].Account != "bbbbbbbbbbbbbbbb" {
		t.Fatalf("events = %+v", got)
	}
}

func TestASpoolBoundToNoPersonMarksItsEvents(t *testing.T) {
	t.Parallel()
	s, err := openBound(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.BindNoPerson()
	if err := s.Append(Event{Name: "server-key"}, Event{Name: "a-persons", Account: "account-a"}); err != nil {
		t.Fatal(err)
	}
	s.Bind("account-b")
	evs, err := s.Peek(10)
	if err != nil || len(evs) != 2 {
		t.Fatalf("peek = %v, %v", evs, err)
	}
	if evs[0].Account != "" || !evs[0].NoPerson || evs[1].Account != "account-a" || evs[1].NoPerson {
		t.Fatalf("events = %+v", evs)
	}
	if err := s.Append(evs[0]); err != nil {
		t.Fatal(err)
	}
	if again, _ := s.Peek(10); again[2].Account != "" {
		t.Fatalf("a no-person event was bound later: %+v", again[2])
	}
}

func openBound(dir string) (*Spool, error) {
	s, err := Open(dir)
	if err == nil {
		s.Bind("aaaaaaaaaaaaaaaa")
	}
	return s, err
}

func TestFlushDeliversAnOldRecordEnqueuedJustNow(t *testing.T) {
	t.Parallel()
	s, err := openBound(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.Bind("account-a")
	now := time.Now()
	old := now.Add(-MaxAge - 24*time.Hour)
	for _, e := range []Event{
		{Time: old, EnqueuedAt: now.Add(-time.Minute), Name: "replayed", SessionID: "old"},
		{Time: old, Name: "stale", SessionID: "old"},
		{Time: old, EnqueuedAt: old, Name: "queued too long", SessionID: "old"},
	} {
		if err := s.Append(e); err != nil {
			t.Fatal(err)
		}
	}
	var sent []Event
	res := s.Flush(context.Background(), SenderFunc(func(_ context.Context, evs []Event) ([]Event, error) {
		sent = append(sent, evs...)
		return nil, nil
	}), FlushOptions{Now: now, Force: true})
	if res.Err != nil || res.Expired != 2 || len(sent) != 1 || sent[0].Name != "replayed" || !sent[0].Time.Equal(old) {
		t.Fatalf("res %+v sent %+v", res, sent)
	}
	line, _ := json.Marshal(Event{Time: now, Name: "ordinary"})
	if strings.Contains(string(line), "enqueued_at") {
		t.Fatalf("an ordinary event carries enqueued_at: %s", line)
	}
}
