package spool

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
)

func TestStreamingMultiBatchFlushWithConcurrentAppendsAndHeld(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, err := openBound(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 10 {
		if err := s.Append(Event{
			Name:  fmt.Sprintf("init-%02d", i),
			Attrs: map[string]any{"pad": strings.Repeat("a", 512+i*37), "i": i},
		}); err != nil {
			t.Fatal(err)
		}
	}

	var delivered []string
	batchNum := 0
	res := s.Flush(context.Background(), SenderFunc(func(_ context.Context, events []Event) ([]Event, error) {
		batchNum++
		if err := s.Append(Event{Name: fmt.Sprintf("late-%02d", batchNum)}); err != nil {
			return nil, err
		}
		var held []Event
		for _, e := range events {
			if e.Name == "init-01" || e.Name == "init-05" {
				held = append(held, e)
				continue
			}
			delivered = append(delivered, e.Name)
		}
		return held, nil
	}), FlushOptions{Batch: 3})

	if res.Err != nil || res.Sent != 8 || res.Held != 2 || batchNum != 4 {
		t.Fatalf("unexpected flush result=%+v batches=%d", res, batchNum)
	}
	wantDelivered := []string{"init-00", "init-02", "init-03", "init-04", "init-06", "init-07", "init-08", "init-09"}
	if !slices.Equal(delivered, wantDelivered) {
		t.Fatalf("delivered = %v, want %v", delivered, wantDelivered)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), config.TempPrefix) {
			t.Fatalf("leftover temp file in spool dir: %s", entry.Name())
		}
	}

	var drained []string
	res2 := s.Flush(context.Background(), SenderFunc(func(_ context.Context, events []Event) ([]Event, error) {
		for _, e := range events {
			drained = append(drained, e.Name)
		}
		return nil, nil
	}), FlushOptions{Batch: 20})
	if res2.Err != nil || res2.Sent != 6 {
		t.Fatalf("second flush result=%+v drained=%v", res2, drained)
	}
	wantDrained := []string{"late-01", "init-01", "late-02", "init-05", "late-03", "late-04"}
	if !slices.Equal(drained, wantDrained) {
		t.Fatalf("drained = %v, want %v", drained, wantDrained)
	}
	if n, size, err := s.Pending(); err != nil || n != 0 || size != 0 {
		t.Fatalf("spool not empty after second flush: n=%d size=%d err=%v", n, size, err)
	}
}

func TestStreamingReadBatchHandlesOversizedEmptyAndPartialLines(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		partial string
	}{
		{name: "short-partial", partial: `{"name":"partial","account":"aaaaaaaaaaaaaaaa"`},
		{name: "oversized-partial", partial: `{"name":"partial","data":"` + strings.Repeat("z", 80<<10)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			s, err := openBound(dir)
			if err != nil {
				t.Fatal(err)
			}
			blob1 := strings.Repeat("A", 140<<10)
			blob2 := strings.Repeat("B", 95<<10)

			writeRaw := func(raw string) {
				t.Helper()
				f, err := os.OpenFile(s.path(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, fileMode)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.WriteString(raw); err != nil {
					_ = f.Close()
					t.Fatal(err)
				}
				if err := f.Close(); err != nil {
					t.Fatal(err)
				}
			}

			writeRaw("\n   \t\n")
			if err := s.Append(Event{Name: "big-1", Attrs: map[string]any{"blob": blob1}}); err != nil {
				t.Fatal(err)
			}
			writeRaw("{corrupt-short\n")
			writeRaw("{" + strings.Repeat("x", 90<<10) + "\n")
			if err := s.Append(Event{Name: "big-2", Attrs: map[string]any{"blob": blob2}}); err != nil {
				t.Fatal(err)
			}
			if err := s.Append(Event{Name: "small"}); err != nil {
				t.Fatal(err)
			}
			writeRaw(tc.partial)

			rawAll, err := os.ReadFile(s.path())
			if err != nil {
				t.Fatal(err)
			}
			b, err := s.readBatch(batchLimits{events: 2}, 0, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if len(b.Events) != 2 || b.Dropped != 2 || b.Size != int64(len(rawAll)) {
				t.Fatalf("readBatch = events:%d dropped:%d size:%d want 2, 2, %d", len(b.Events), b.Dropped, b.Size, len(rawAll))
			}
			if gotSum := sha256.Sum256(rawAll[:b.Consumed]); b.Prefix != gotSum {
				t.Fatalf("readBatch prefix mismatch: got %x want %x", b.Prefix, gotSum)
			}

			var sent []Event
			res := s.Flush(context.Background(), SenderFunc(func(_ context.Context, events []Event) ([]Event, error) {
				sent = append(sent, events...)
				return nil, nil
			}), FlushOptions{Batch: 2})
			if res.Err != nil || res.Sent != 3 || res.Dropped != 2 {
				t.Fatalf("flush result = %+v", res)
			}
			if len(sent) != 3 || sent[0].Name != "big-1" || sent[0].Attrs["blob"] != blob1 {
				t.Fatalf("big-1 corrupted or missing: len=%d name=%q blobLen=%d", len(sent), sent[0].Name, len(fmt.Sprint(sent[0].Attrs["blob"])))
			}
			if sent[1].Name != "big-2" || sent[1].Attrs["blob"] != blob2 {
				t.Fatalf("big-2 corrupted (scratch leak?): name=%q blobLen=%d", sent[1].Name, len(fmt.Sprint(sent[1].Attrs["blob"])))
			}
			if sent[2].Name != "small" {
				t.Fatalf("third event = %q, want small", sent[2].Name)
			}

			rem, err := os.ReadFile(s.path())
			if err != nil {
				t.Fatal(err)
			}
			if string(rem) != tc.partial {
				t.Fatalf("remaining tail length=%d, want %d (unterminated partial line must stay intact)", len(rem), len(tc.partial))
			}
		})
	}
}

func TestAckBatchRejectsSameLengthSHA256Mismatch(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, err := openBound(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Append(
		Event{Name: "alpha", Attrs: map[string]any{"tag": "first-event"}},
		Event{Name: "bravo", Attrs: map[string]any{"tag": "second-event"}},
	); err != nil {
		t.Fatal(err)
	}

	var mutated []byte
	calls := 0
	res := s.Flush(context.Background(), SenderFunc(func(_ context.Context, events []Event) ([]Event, error) {
		calls++
		if calls > 1 {
			return nil, nil
		}
		raw, err := os.ReadFile(s.path())
		if err != nil {
			t.Fatal(err)
		}
		mutated = bytes.Replace(raw, []byte("first-event"), []byte("FIRST-event"), 1)
		if len(mutated) != len(raw) || bytes.Equal(mutated, raw) {
			t.Fatal("failed to construct same-length mutation")
		}
		if err := os.WriteFile(s.path(), mutated, fileMode); err != nil {
			t.Fatal(err)
		}
		return nil, nil
	}), FlushOptions{Batch: 1})

	if res.Err == nil || !strings.Contains(res.Err.Error(), "spool changed during delivery") || calls != 1 {
		t.Fatalf("expected prefix mismatch error on first batch, got res=%+v calls=%d", res, calls)
	}
	after, err := os.ReadFile(s.path())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, mutated) {
		t.Fatal("ackBatch modified spool after SHA-256 mismatch")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), config.TempPrefix) {
			t.Fatalf("leftover temp file after rejected ack: %s", entry.Name())
		}
	}
}

func TestReadBatchRespectsByteLimitAndEmptyFile(t *testing.T) {
	t.Parallel()
	s, err := openBound(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path(), nil, fileMode); err != nil {
		t.Fatal(err)
	}
	empty, err := s.readBatch(batchLimits{events: 10}, 0, time.Now())
	if err != nil || len(empty.Events) != 0 || empty.Consumed != 0 || empty.Size != 0 || empty.Prefix != sha256.Sum256(nil) {
		t.Fatalf("empty readBatch = %+v err=%v", empty, err)
	}

	if err := s.Append(Event{Name: "one"}); err != nil {
		t.Fatal(err)
	}
	firstSize := s.size(t)
	if err := s.Append(Event{Name: "two", Attrs: map[string]any{"big": strings.Repeat("q", 70<<10)}}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(s.path())
	if err != nil {
		t.Fatal(err)
	}

	limited, err := s.readBatch(batchLimits{events: 10}, firstSize+10, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(limited.Events) != 1 || limited.Events[0].Name != "one" || limited.Consumed != firstSize {
		t.Fatalf("limited readBatch = events:%d consumed:%d want 1, %d", len(limited.Events), limited.Consumed, firstSize)
	}
	if want := sha256.Sum256(raw[:firstSize]); limited.Prefix != want {
		t.Fatalf("limited prefix mismatch: got %x want %x", limited.Prefix, want)
	}
}

func TestMarkupIsQueuedAtItsOwnSizeAndOldLinesStillRead(t *testing.T) {
	t.Parallel()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.Bind("acct")
	want := `<a href="x">&</a>`
	old, err := json.Marshal(Event{Name: "old", Account: "acct", Time: time.Now(), Attrs: map[string]any{"text": want}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path(), append(old, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(Event{Name: "new", Attrs: map[string]any{"text": want}}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(s.path())
	if err != nil || bytes.Count(data, []byte(`\u003c`)) != 2 || !bytes.Contains(data, []byte(`<a href=\"x\">&</a>`)) {
		t.Fatalf("queue (%v): %s", err, data)
	}
	events, err := s.Peek(10)
	if err != nil || len(events) != 2 || events[0].Attrs["text"] != want || events[1].Attrs["text"] != want {
		t.Fatalf("read back %+v (%v)", events, err)
	}
}
