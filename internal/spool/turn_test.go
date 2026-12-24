package spool

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

func TestTheFlushesWaitingCoverTheOnesThatLeft(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	open := func() *Spool {
		s, err := openBound(dir)
		if err != nil {
			t.Error(err)
		}
		return s
	}
	add := func(name string) {
		if err := open().Append(Event{Name: name}); err != nil {
			t.Error(err)
		}
	}
	var sent []string
	record := SenderFunc(func(_ context.Context, events []Event) ([]Event, error) {
		for _, e := range events {
			sent = append(sent, e.Name)
		}
		return nil, nil
	})

	add("read by the running flush")
	want := []string{"read by the running flush"}
	waiting := make(chan []string, 1)
	running := open().Flush(t.Context(), SenderFunc(func(ctx context.Context, events []Event) ([]Event, error) {
		type turn struct {
			s    *Spool
			done func()
			err  error
		}
		const hooks = 20
		turns := make(chan turn, hooks)
		for i := range hooks {
			name := fmt.Sprintf("late-%02d", i)
			want = append(want, name)
			add(name)
			go func() {
				s := open()
				done, err := s.TakeTurn(t.Context(), "one sign-in")
				turns <- turn{s, done, err}
			}()
		}
		for range hooks - turnPlaces {
			select {
			case got := <-turns:
				if got.err != nil || got.done != nil {
					t.Errorf("a flush behind the ones waiting got a turn, or failed: %v", got.err)
				}
			case <-time.After(5 * time.Second):
				t.Errorf("more than %d flushes are waiting", turnPlaces)
				return nil, nil
			}
		}
		go func() {
			defer func() { waiting <- sent }()
			for i := range turnPlaces {
				got := <-turns
				if got.err != nil || got.done == nil {
					t.Errorf("a flush waiting never got its turn: %v", got.err)
					return
				}
				if dies := i == 0; !dies {
					got.s.Flush(t.Context(), record, FlushOptions{})
				}
				got.done()
			}
		}()
		return nil, nil
	}), FlushOptions{})
	if running.Err != nil || running.Sent != 1 || t.Failed() {
		t.Fatalf("the running flush = %+v", running)
	}
	if got := append(want[:1:1], <-waiting...); !slices.Equal(got, want) {
		t.Fatalf("delivered %q\nwant %q", got, want)
	}
}

func TestATurnBelongsToOneSender(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		take := func(ctx context.Context, sender string) (func(), error) {
			s, err := openBound(dir)
			if err != nil {
				t.Fatal(err)
			}
			return s.TakeTurn(ctx, sender)
		}
		stop, err := take(t.Context(), "running")
		if err != nil || stop == nil {
			t.Fatalf("a free spool gave no turn: %v", err)
		}

		served := make(chan string, 3)
		wait := func(ctx context.Context, sender string) {
			done, err := take(ctx, sender)
			switch {
			case errors.Is(err, context.Canceled):
				served <- "killed"
			case err != nil || done == nil:
				served <- fmt.Sprintf("no turn for %s: %v", sender, err)
			default:
				served <- sender
				done()
			}
		}
		doomed, kill := context.WithCancel(t.Context())
		go wait(doomed, "work")
		go wait(t.Context(), "personal")
		go wait(t.Context(), "work")
		time.Sleep(time.Second)
		soon, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if done, err := take(soon, "work"); done != nil || err != nil {
			t.Fatalf("a third flush for one sender stayed: %v", err)
		}
		kill()
		if got := <-served; got != "killed" {
			t.Fatalf("%q ran while another flush held the turn", got)
		}
		go wait(t.Context(), "work")

		time.Sleep(20 * DefaultFlushTimeout)
		stop()
		got := []string{<-served, <-served, <-served}
		slices.Sort(got)
		if !slices.Equal(got, []string{"personal", "work", "work"}) {
			t.Fatalf("served %q after a flush that hung for ten minutes, want everyone waiting", got)
		}
	})
}
