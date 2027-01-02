package spool

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
)

type FlushOptions struct {
	Timeout     time.Duration
	Batch       int
	MaxBytes    int
	Size        func(Event) int
	Force       bool
	MinInterval time.Duration
	Now         time.Time
}

type SkipReason string

const (
	SkipBackoff     SkipReason = "backing off after a failed delivery"
	SkipMinInterval SkipReason = "a flush completed within the throttle interval"
)

type Result struct {
	Sent    int
	Held    int
	Failed  int
	Expired int
	Pruned  int
	Dropped int
	Skipped bool
	Reason  SkipReason
	Err     error
}

func (r *Result) add(b batch) {
	r.Expired += b.Expired
	r.Pruned += b.Pruned
	r.Dropped += b.Dropped
}

func (s *Spool) Flush(ctx context.Context, sender Sender, opts FlushOptions) Result {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultFlushTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if !s.turn {
		unlock, err := flock.Lock(ctx, filepath.Join(s.dir, deliveryLockFile))
		if err != nil {
			return Result{Err: err}
		}
		defer unlock()
	}

	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	if !opts.Force {
		if next := s.NextAttempt(); !next.IsZero() && now.Before(next) {
			return Result{Skipped: true, Reason: SkipBackoff}
		}
	}
	if opts.MinInterval > 0 {
		if last := s.LastFlush(); !last.IsZero() && now.Sub(last) < opts.MinInterval {
			return Result{Skipped: true, Reason: SkipMinInterval}
		}
	}
	batch := opts.Batch
	if batch <= 0 {
		batch = DefaultBatch
	}
	limits := batchLimits{events: batch, bytes: opts.MaxBytes, size: opts.Size}

	var res Result
	var failures []error
	stop := func(err error) Result {
		res.Err = errors.Join(append(failures, err)...)
		return res
	}
	budget := int64(-1)
	for {
		if err := ctx.Err(); err != nil {
			return stop(err)
		}
		batchResult, err := s.readFlushBatch(ctx, limits, budget, now)
		res.add(batchResult)
		if err != nil {
			return stop(err)
		}
		if budget < 0 {
			budget = batchResult.Size
		}
		var held, undelivered []Event
		if len(batchResult.Events) > 0 {
			held, err = sender.Send(ctx, batchResult.Events)
			if partial, ok := errors.AsType[*PartialDelivery](err); ok {
				undelivered = partial.Undelivered
				if partial.Err != nil {
					failures = append(failures, partial)
				}
			} else if err != nil {
				failureTime := opts.Now
				if failureTime.IsZero() {
					failureTime = time.Now()
				}
				s.recordFailure(failureTime)
				res.Err = errors.Join(append(failures, err)...)
				return res
			}
		}
		requeue := slices.Concat(held, undelivered)
		if batchResult.Consumed > 0 {
			if err := s.ackBatch(ctx, batchResult.Consumed, batchResult.Prefix, requeue); err != nil {
				return stop(err)
			}
		}
		res.Sent += len(batchResult.Events) - len(requeue)
		res.Held += len(held)
		res.Failed += len(undelivered)
		budget -= batchResult.Consumed
		if len(batchResult.Events) < batch && !batchResult.Full || budget <= 0 {
			s.clearBackoff()
			if len(failures) > 0 {
				res.Err = errors.Join(failures...)
				return res
			}
			s.recordFlush(now)
			return res
		}
	}
}

type batch struct {
	Events   []Event
	Consumed int64
	Size     int64
	Prefix   [32]byte
	Expired  int
	Pruned   int
	Dropped  int
	Full     bool
}

type batchLimits struct {
	events, bytes int
	size          func(Event) int
}

func (s *Spool) readFlushBatch(ctx context.Context, limits batchLimits, budget int64, now time.Time) (batch, error) {
	unlock, err := flock.Lock(ctx, filepath.Join(s.dir, lockFile))
	if err != nil {
		return batch{}, err
	}
	defer unlock()
	pruned := 0
	if budget < 0 {
		if pruned, err = s.prune(); err != nil {
			return batch{}, err
		}
	}
	b, err := s.readBatch(limits, max(budget, 0), now)
	b.Pruned = pruned
	return b, err
}

func (s *Spool) readBatch(limits batchLimits, limit int64, now time.Time) (batch, error) {
	var b batch
	f, err := os.Open(s.path())
	if errors.Is(err, fs.ErrNotExist) {
		return b, nil
	}
	if err != nil {
		return batch{}, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return batch{}, err
	}
	return readLines(f, info.Size(), limits, limit, now)
}

func readLines(f io.Reader, length int64, limits batchLimits, limit int64, now time.Time) (batch, error) {
	b := batch{Size: length}
	if b.Size == 0 {
		b.Prefix = sha256.Sum256(nil)
		return b, nil
	}
	r := f
	readSize := b.Size
	if limit > 0 {
		r = io.LimitReader(f, limit)
		readSize = min(readSize, limit)
	}
	br := bufio.NewReaderSize(r, int(min(max(readSize, int64(4096)), int64(64<<10))))
	h := sha256.New()
	var scratch []byte
	size := 0
	for len(b.Events) < limits.events {
		if limit > 0 && b.Consumed >= limit {
			break
		}
		raw, hasNL, rerr := readRawLine(br, &scratch)
		if !hasNL {
			if rerr != nil && !errors.Is(rerr, io.EOF) {
				return batch{}, rerr
			}
			break
		}
		line := raw[:len(raw)-1]
		var e Event
		parseErr := json.Unmarshal(line, &e)
		if parseErr == nil && limits.size != nil {
			if n := limits.size(e); n <= limits.bytes {
				if size += n; size > limits.bytes {
					b.Full = true
					break
				}
			}
		}
		b.Consumed += int64(len(raw))
		_, _ = h.Write(raw)
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		if parseErr != nil || e.Account == "" && !e.NoPerson {
			b.Dropped++
			continue
		}
		if ageAt := cmp.Or(e.EnqueuedAt, e.Time); !now.IsZero() && !ageAt.IsZero() && now.Sub(ageAt) > MaxAge {
			b.Expired++
			continue
		}
		b.Events = append(b.Events, e)
	}
	h.Sum(b.Prefix[:0])
	return b, nil
}

func readRawLine(br *bufio.Reader, scratch *[]byte) ([]byte, bool, error) {
	frag, err := br.ReadSlice('\n')
	if err == nil {
		return frag, true, nil
	}
	if !errors.Is(err, bufio.ErrBufferFull) {
		return frag, len(frag) > 0 && frag[len(frag)-1] == '\n', err
	}
	buf := append((*scratch)[:0], frag...)
	for errors.Is(err, bufio.ErrBufferFull) {
		frag, err = br.ReadSlice('\n')
		buf = append(buf, frag...)
	}
	*scratch = buf
	return buf, len(buf) > 0 && buf[len(buf)-1] == '\n', err
}

func (s *Spool) ackBatch(ctx context.Context, consumed int64, prefix [32]byte, held []Event) error {
	unlock, err := flock.Lock(ctx, filepath.Join(s.dir, lockFile))
	if err != nil {
		return err
	}
	defer unlock()
	f, err := os.Open(s.path())
	if err != nil {
		return err
	}
	closed := false
	closeSrc := func() {
		if !closed {
			closed = true
			_ = f.Close()
		}
	}
	defer closeSrc()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if consumed > info.Size() {
		return errors.New("spool changed during delivery")
	}
	h := sha256.New()
	if n, err := io.CopyN(h, f, consumed); err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New("spool changed during delivery")
		}
		return err
	} else if n != consumed {
		return errors.New("spool changed during delivery")
	}
	var got [32]byte
	h.Sum(got[:0])
	if got != prefix {
		return errors.New("spool changed during delivery")
	}
	var heldBytes []byte
	for _, e := range held {
		line, err := encodeLine(e)
		if err != nil {
			return err
		}
		heldBytes = append(heldBytes, line...)
	}
	if heldBytes, err = onNewLine(f, info.Size(), heldBytes); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, config.TempPrefix+"*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(fileMode); err != nil {
		_ = tmp.Close()
		return err
	}
	if consumed < info.Size() {
		if _, err := io.Copy(tmp, f); err != nil {
			_ = tmp.Close()
			return err
		}
	}
	closeSrc()
	if len(heldBytes) > 0 {
		if _, err := tmp.Write(heldBytes); err != nil {
			_ = tmp.Close()
			return err
		}
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := config.Rename(tmpName, s.path()); err != nil {
		return fmt.Errorf("replace %s: %w", s.path(), err)
	}
	return nil
}

func (s *Spool) prune() (int, error) {
	info, err := os.Stat(s.path())
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if info.Size() <= MaxBytes {
		return 0, nil
	}
	data, err := os.ReadFile(s.path())
	if err != nil {
		return 0, err
	}
	cut := len(data) - MaxBytes/2
	if idx := bytes.IndexByte(data[cut:], '\n'); idx >= 0 {
		cut += idx + 1
	} else {
		cut = len(data)
	}
	if err := config.WriteFileAtomicNoSync(s.path(), data[cut:], fileMode); err != nil {
		return 0, err
	}
	return bytes.Count(data[:cut], []byte{'\n'}), nil
}
