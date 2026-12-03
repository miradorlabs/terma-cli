package spool

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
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

	unlock, err := flock.Lock(ctx, filepath.Join(s.dir, deliveryLockFile))
	if err != nil {
		return Result{Err: err}
	}
	defer unlock()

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
		batchResult, err := s.readFlushBatch(ctx, batch, budget, now)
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
		if len(batchResult.Events) < batch || budget <= 0 {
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
}

func (s *Spool) readFlushBatch(ctx context.Context, n int, budget int64, now time.Time) (batch, error) {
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
	b, err := s.readBatch(n, max(budget, 0), now)
	b.Pruned = pruned
	return b, err
}

func (s *Spool) readBatch(n int, limit int64, now time.Time) (batch, error) {
	var b batch
	f, err := os.Open(s.path())
	if errors.Is(err, fs.ErrNotExist) {
		return b, nil
	}
	if err != nil {
		return batch{}, err
	}
	defer f.Close()

	data, err := io.ReadAll(f)
	if err != nil {
		return batch{}, err
	}
	b.Size = int64(len(data))
	for len(b.Events) < n {
		if limit > 0 && b.Consumed >= limit {
			break
		}
		idx := bytes.IndexByte(data[b.Consumed:], '\n')
		if idx < 0 || (limit > 0 && b.Consumed+int64(idx)+1 > limit) {
			break
		}
		line := data[b.Consumed : b.Consumed+int64(idx)]
		b.Consumed += int64(idx) + 1
		var e Event
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		if err := json.Unmarshal(line, &e); err != nil || e.Account == "" && !e.NoPerson {
			b.Dropped++
			continue
		}
		if ageAt := cmp.Or(e.EnqueuedAt, e.Time); !now.IsZero() && !ageAt.IsZero() && now.Sub(ageAt) > MaxAge {
			b.Expired++
			continue
		}
		b.Events = append(b.Events, e)
	}
	b.Prefix = sha256.Sum256(data[:b.Consumed])
	return b, nil
}

func (s *Spool) ackBatch(ctx context.Context, consumed int64, prefix [32]byte, held []Event) error {
	unlock, err := flock.Lock(ctx, filepath.Join(s.dir, lockFile))
	if err != nil {
		return err
	}
	defer unlock()
	data, err := os.ReadFile(s.path())
	if err != nil {
		return err
	}
	if consumed > int64(len(data)) || sha256.Sum256(data[:consumed]) != prefix {
		return errors.New("spool changed during delivery")
	}
	tail := bytes.Clone(data[consumed:])
	for _, e := range held {
		line, err := json.Marshal(e)
		if err != nil {
			return err
		}
		tail = append(tail, line...)
		tail = append(tail, '\n')
	}
	return config.WriteFileAtomicNoSync(s.path(), tail, fileMode)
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
