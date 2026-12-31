package spool

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

type Event struct {
	Time       time.Time         `json:"time"`
	Name       string            `json:"name"`
	SessionID  string            `json:"session_id,omitempty"`
	TraceID    string            `json:"trace_id,omitempty"`
	Global     bool              `json:"global,omitempty"`
	Repository config.Repository `json:"repository,omitzero"`
	Account    string            `json:"account,omitempty"`
	NoPerson   bool              `json:"no_person,omitempty"`
	Profile    string            `json:"profile,omitempty"`
	Enrollment string            `json:"enrollment,omitempty"`
	Attrs      map[string]any    `json:"attrs,omitempty"`
	EnqueuedAt time.Time         `json:"enqueued_at,omitzero"`
}

func ValidTraceID(id string) bool {
	if len(id) != 32 || id == strings.Repeat("0", 32) {
		return false
	}
	return strings.Trim(id, "0123456789abcdef") == ""
}

type Sender interface {
	Send(ctx context.Context, events []Event) (held []Event, err error)
}

type PartialDelivery struct {
	Undelivered []Event
	Err         error
}

func (p *PartialDelivery) Error() string {
	if p.Err == nil {
		return fmt.Sprintf("%d event(s) deferred after an earlier failure", len(p.Undelivered))
	}
	return p.Err.Error()
}

func (p *PartialDelivery) Unwrap() error { return p.Err }

type SenderFunc func(ctx context.Context, events []Event) ([]Event, error)

func (f SenderFunc) Send(ctx context.Context, events []Event) ([]Event, error) {
	return f(ctx, events)
}

const Dir = "spool"

const EventsFile = "events.jsonl"

const (
	backoffFile         = "next-attempt"
	lastFlushFile       = "last-flush"
	lockFile            = "flush.lock"
	deliveryLockFile    = "delivery.lock"
	probeEventName      = "terma-write-probe"
	MaxBytes            = 16 << 20
	MaxAge              = 14 * 24 * time.Hour
	DefaultBatch        = 200
	DefaultFlushTimeout = 30 * time.Second
	localLockTimeout    = 250 * time.Millisecond
	minBackoff          = 30 * time.Second
	maxBackoff          = time.Hour
	dirMode             = 0o700
	fileMode            = 0o600
)

type Spool struct {
	dir  string
	lane Lane
	turn bool
}

func (s *Spool) Bind(account string) { s.lane = LaneOf(account, false) }

func (s *Spool) BindNoPerson() { s.lane = LaneOf("", true) }

func (s *Spool) Lane() Lane { return s.lane }

func Open(dir string) (*Spool, error) {
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return nil, fmt.Errorf("create spool dir: %w", err)
	}
	return &Spool{dir: dir, lane: Lane{Lost: sendas.LostUnreadable}}, nil
}

func (s *Spool) path() string { return filepath.Join(s.dir, EventsFile) }

func (s *Spool) Appendable() bool {
	f, err := os.OpenFile(s.path(), os.O_CREATE|os.O_RDWR|os.O_APPEND, fileMode)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

func (s *Spool) Append(events ...Event) error {
	return s.AppendContext(context.Background(), events...)
}

func (s *Spool) AppendContext(ctx context.Context, events ...Event) error {
	return s.appendEvents(ctx, true, events)
}

func (s *Spool) AppendAsCollected(events ...Event) error {
	return s.appendEvents(context.Background(), false, events)
}

func (s *Spool) appendEvents(ctx context.Context, bind bool, events []Event) error {
	var lines []byte
	lost := map[string]int{}
	for _, e := range events {
		if e.Time.IsZero() {
			e.Time = time.Now()
		}
		if bind && e.Account == "" && !e.NoPerson {
			e.Account, e.NoPerson = s.lane.Account, s.lane.NoPerson
		}
		if !tagged(e) {
			if bind {
				lost[cmp.Or(s.lane.Lost, sendas.LostUnreadable)]++
			}
			continue
		}
		line, err := encodeLine(e)
		if err != nil {
			return err
		}
		lines = append(lines, line...)
	}
	countLost := func() {
		for why, n := range lost {
			_ = s.CountLost(why, n)
		}
	}
	if len(lines) == 0 {
		countLost()
		return nil
	}
	lockCtx, cancel := context.WithTimeout(ctx, localLockTimeout)
	defer cancel()
	unlock, err := flock.Lock(lockCtx, filepath.Join(s.dir, lockFile))
	if err != nil {
		return err
	}
	defer unlock()
	f, err := os.OpenFile(s.path(), os.O_CREATE|os.O_RDWR|os.O_APPEND, fileMode)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if lines, err = onNewLine(f, info.Size(), lines); err != nil {
		return err
	}
	if _, err = f.Write(lines); err != nil {
		return errors.Join(err, os.Truncate(s.path(), info.Size()))
	}
	countLost()
	return nil
}

func encodeLine(e Event) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	err := enc.Encode(e)
	return b.Bytes(), err
}

func onNewLine(f *os.File, size int64, lines []byte) ([]byte, error) {
	if size == 0 || len(lines) == 0 {
		return lines, nil
	}
	var last [1]byte
	if _, err := f.ReadAt(last[:], size-1); err != nil {
		return nil, err
	}
	if last[0] == '\n' {
		return lines, nil
	}
	return slices.Insert(lines, 0, '\n'), nil
}

func (s *Spool) Queued() (changed time.Time, ok bool) {
	info, err := os.Stat(s.path())
	if err != nil || info.Size() == 0 {
		return time.Time{}, false
	}
	return info.ModTime(), true
}

func (s *Spool) Pending() (count int, size int64, err error) {
	data, err := os.ReadFile(s.path())
	if errors.Is(err, fs.ErrNotExist) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	return bytes.Count(data, []byte{'\n'}), int64(len(data)), nil
}

func (s *Spool) Writable() error {
	ctx, cancel := context.WithTimeout(context.Background(), localLockTimeout)
	defer cancel()
	unlock, err := flock.Lock(ctx, filepath.Join(s.dir, lockFile))
	if err != nil {
		return err
	}
	defer unlock()

	f, err := os.OpenFile(s.path(), os.O_CREATE|os.O_RDWR, fileMode)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	probe, err := json.Marshal(Event{Name: probeEventName})
	if err != nil {
		return err
	}
	if _, err := f.WriteAt(append(probe, '\n'), info.Size()); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Truncate(info.Size())
		return err
	}
	if err := f.Truncate(info.Size()); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Chtimes(s.path(), time.Time{}, info.ModTime())
}

func (s *Spool) Peek(n int) ([]Event, error) {
	data, err := os.ReadFile(s.path())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	b, err := readLines(bytes.NewReader(data), int64(len(data)), batchLimits{events: n}, 0, time.Time{})
	return b.Events, err
}
