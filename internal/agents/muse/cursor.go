package muse

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

var cursorDir = hookrun.AgentStateDir(museTool, "cursors")

type lockMode int

const (
	lockWait lockMode = iota
	lockTry
	lockDrain
)

const (
	asyncLockWait = 3 * time.Second
	drainLockWait = 10 * time.Second
	metaScanLines = 512
)

type held struct {
	env    hookrun.Env
	path   string
	unlock func()
	c      *cursor
	cold   bool
}

func openCursor(ctx context.Context, env hookrun.Env, id string, mode lockMode) (*held, bool) {
	dir := filepath.Join(env.StateDir, cursorDir)
	if env.StateDir == "" || os.MkdirAll(dir, 0o700) != nil {
		return nil, false
	}
	path := filepath.Join(dir, hookrun.EvidenceID(id)+".json")
	var unlock func()
	var err error
	if mode == lockTry {
		unlock, err = flock.TryLock(path + ".lock")
	} else {
		wait := asyncLockWait
		if mode == lockDrain {
			wait = drainLockWait
		}
		lockCtx, cancel := context.WithTimeout(ctx, wait)
		unlock, err = flock.Lock(lockCtx, path+".lock")
		cancel()
	}
	if err != nil {
		env.Logf("muse cursor: %v", err)
		return nil, true
	}
	h := &held{env: env, path: path, unlock: unlock, c: newCursor()}
	b, readErr := os.ReadFile(path)
	if readErr != nil || json.Unmarshal(b, h.c) != nil {
		h.c, h.cold = newCursor(), true
	}
	h.c.normalize()
	return h, false
}

func (h *held) save() {
	b, err := json.Marshal(h.c)
	if err == nil {
		err = hookrun.WriteState(h.path, b)
	}
	if err != nil {
		h.env.Logf("muse cursor state: %v", err)
	}
}

func (h *held) release() {
	h.save()
	h.unlock()
	if h.cold {
		hookrun.PruneState(filepath.Dir(h.path), h.env.Time().Add(-spool.MaxAge))
	}
}

type prescanned struct {
	meta      metadata
	found     bool
	resumedAt int64
}

func prescan(path string, wholeFile bool) prescanned {
	var out prescanned
	f, _, err := openLog(path)
	if err != nil {
		return out
	}
	defer func() { _ = f.Close() }()
	br := bufio.NewReaderSize(f, 64<<10)
	for lines := 0; wholeFile || lines < metaScanLines; lines++ {
		line, _, complete, err := readLine(br)
		if err != nil || !complete {
			return out
		}
		isMeta := !out.found && bytes.Contains(line, []byte(typeMetadata))
		isResume := wholeFile && bytes.Contains(line, []byte(typeResumed))
		if !isMeta && !isResume {
			continue
		}
		var e envelope
		if json.Unmarshal(line, &e) != nil || !handled(e) {
			continue
		}
		switch e.PayloadType {
		case typeMetadata:
			if m, ok := decodeRecord[metadata](e.Payload); ok && filepath.IsAbs(m.WorkspaceRoot) {
				out.meta, out.found = m, true
				if !wholeFile {
					return out
				}
			}
		case typeResumed:
			out.resumedAt = max(out.resumedAt, e.RecordedAt)
		}
	}
	return out
}

type liveSink struct {
	env hookrun.Env
	r   *hookrun.Repo
}

func (s liveSink) emit(ev spool.Event) bool { return s.env.EmitSpooled(s.r, ev) }

func (s liveSink) touch(sid string, at time.Time, tool string, paths []string, extra map[string]any, telemetryOnly bool) bool {
	sess := session.Session{ID: sid, Tool: museTool}
	if telemetryOnly {
		return s.env.TouchTelemetryAt(s.r, sess, at, tool, paths, extra)
	}
	return s.env.TouchAt(s.r, sess, at, tool, paths, extra)
}

type liveRun struct {
	*held
	r    *hookrun.Repo
	p    *parser
	done map[string]int64
}

func beginRun(ctx context.Context, env hookrun.Env, id string, mode lockMode) (*liveRun, bool) {
	h, busy := openCursor(ctx, env, id, mode)
	if h == nil {
		return nil, busy
	}
	path, ok := locateSession(id, h.c.Path, env.Getenv)
	if !ok {
		h.release()
		return nil, false
	}
	h.c.Path = path
	if h.c.Workspace == "" {
		if pre := prescan(path, false); pre.found {
			h.c.Workspace = filepath.Clean(pre.meta.WorkspaceRoot)
		}
	}
	if h.c.Workspace == "" {
		h.release()
		return nil, false
	}
	env.Cwd = h.c.Workspace
	r, err := env.Repo(ctx)
	if err != nil {
		env.Logf("muse workspace not collected: %v", err)
		h.release()
		return nil, false
	}
	if !h.c.Primed {
		h.c.Boundary, h.c.Primed = prescan(path, true).resumedAt, true
	}
	run := &liveRun{held: h, r: r}
	if env.HistoryDone != nil {
		run.done, _ = env.HistoryDone(r.RouteKey(), museTool, id)
	}
	run.p = &parser{c: h.c, root: id, rule: liveRule(env, r), out: liveSink{env: env, r: r}}
	now := env.Time()
	sess := session.Session{ID: id, Tool: museTool, Model: h.c.stream("").Model, Cwd: r.Root, StartedAt: now, UpdatedAt: now}
	if active, _ := r.Store.Active(now, 0); active != nil && active.ID == id && !active.StartedAt.IsZero() {
		sess.StartedAt = active.StartedAt
	}
	env.SetActive(r, sess)
	if h.cold {
		env.PruneManifests(r, now)
	}
	return run, false
}

func (run *liveRun) sweep(ctx context.Context, lim *limits) outcome {
	out, err := run.p.sweepAll(ctx, run.c.Path, lim, run.done)
	if err != nil {
		run.env.Logf("muse session log: %v", err)
	}
	return out
}
