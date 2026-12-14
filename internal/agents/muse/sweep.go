package muse

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/session"
)

const sessionFile = "session.jsonl"

type limits struct {
	deadline time.Time
	records  int
	upTo     int64
	onLine   func(name string, offset int64, at time.Time)
	seen     int
}

func (l *limits) spent() bool {
	return l != nil && (l.records > 0 && l.seen >= l.records || !l.deadline.IsZero() && time.Now().After(l.deadline))
}

type outcome int

const (
	reachedEnd outcome = iota
	stopped
	stalled
)

func openLog(path string) (*os.File, int64, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|hookrun.EvidenceOpenFlags, 0)
	if err != nil {
		return nil, 0, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, err
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, 0, errors.New("muse session log is not a regular file")
	}
	return f, info.Size(), nil
}

func (p *parser) sweepFile(ctx context.Context, name, path string, lim *limits) (outcome, error) {
	f, size, err := openLog(path)
	if err != nil {
		return stopped, err
	}
	defer func() { _ = f.Close() }()
	s := p.c.stream(name)
	if s.Offset > size {
		s.Offset = 0
	}
	if _, err := f.Seek(s.Offset, io.SeekStart); err != nil {
		return stopped, err
	}
	br := bufio.NewReaderSize(f, 64<<10)
	for {
		if ctx.Err() != nil || lim.spent() {
			return stopped, nil
		}
		if lim != nil && lim.upTo > 0 && s.Offset >= lim.upTo {
			return stopped, nil
		}
		line, n, complete, err := readLine(br)
		if err != nil {
			return stopped, err
		}
		if n > 0 && line == nil && p.onLoss != nil {
			p.onLoss()
		}
		if !complete {
			return reachedEnd, nil
		}
		p.lastAt = time.Time{}
		if line = bytes.TrimSpace(line); len(line) > 0 && !p.line(name, line) {
			return stalled, nil
		}
		s.Offset += n
		if lim != nil {
			lim.seen++
			if lim.onLine != nil {
				lim.onLine(name, s.Offset, p.lastAt)
			}
		}
	}
}

func childLog(rootPath, id string) (string, bool) {
	if !session.ValidID(id) {
		return "", false
	}
	dir := filepath.Join(filepath.Dir(rootPath), "subagent", id)
	for _, d := range []string{filepath.Dir(dir), dir} {
		info, err := os.Lstat(d)
		if err != nil || !info.IsDir() {
			return "", false
		}
	}
	path := filepath.Join(dir, sessionFile)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return path, true
}

func (p *parser) sweepAll(ctx context.Context, rootPath string, lim *limits, done map[string]int64) (outcome, error) {
	sweep := func(name, path string) (outcome, error) {
		if upTo := done[name]; upTo > p.c.stream(name).Offset && upTo <= logSize(path) {
			quiet := p.quiet
			p.quiet = true
			sub := &limits{upTo: upTo, onLine: lim.onLineOrNil(), deadline: lim.deadlineOrZero()}
			out, err := p.sweepFile(ctx, name, path, sub)
			p.quiet = quiet
			if err != nil || out == stalled || ctx.Err() != nil {
				return out, err
			}
			if out == stopped && p.c.stream(name).Offset < upTo {
				return stopped, nil
			}
		}
		if name != "" && !p.relink(name, path) {
			return stalled, nil
		}
		return p.sweepFile(ctx, name, path, lim)
	}
	out, err := sweep("", rootPath)
	if err != nil || out != reachedEnd {
		return out, err
	}
	for _, id := range p.c.linkedChildren() {
		path, ok := childLog(rootPath, id)
		if !ok {
			if p.onLoss != nil {
				p.onLoss()
			}
			continue
		}
		out, err := sweep(id, path)
		switch {
		case errors.Is(err, os.ErrNotExist):
			if p.onLoss != nil {
				p.onLoss()
			}
		case err != nil:
			return stopped, err
		case err == nil && out != reachedEnd:
			return out, nil
		}
	}
	return reachedEnd, nil
}

func (l *limits) onLineOrNil() func(string, int64, time.Time) {
	if l == nil {
		return nil
	}
	return l.onLine
}

func (l *limits) deadlineOrZero() time.Time {
	if l == nil {
		return time.Time{}
	}
	return l.deadline
}

func logSize(path string) int64 {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return -1
	}
	return info.Size()
}
