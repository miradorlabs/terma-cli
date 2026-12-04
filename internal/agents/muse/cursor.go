package muse

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
	branch    string
	resumedAt int64
	complete  bool
}

func prescan(path string, wholeFile bool, deadline time.Time) prescanned {
	var out prescanned
	f, _, err := openLog(path)
	if err != nil {
		return out
	}
	defer func() { _ = f.Close() }()
	br := bufio.NewReaderSize(f, 64<<10)
	for lines := 0; wholeFile || lines < metaScanLines && (!out.found || out.branch == ""); lines++ {
		if !deadline.IsZero() && lines%256 == 0 && time.Now().After(deadline) {
			return out
		}
		line, _, complete, err := readLine(br)
		if err != nil {
			return out
		}
		if !complete {
			out.complete = true
			return out
		}
		if !bytes.Contains(line, []byte(typeMetadata)) && !bytes.Contains(line, []byte(typeBranch)) && (!wholeFile || !bytes.Contains(line, []byte(typeResumed))) {
			continue
		}
		var e envelope
		if json.Unmarshal(line, &e) != nil || !handled(e) {
			continue
		}
		switch e.PayloadType {
		case typeMetadata:
			if m, ok := decodeRecord[metadata](e.Payload); ok && !out.found && filepath.IsAbs(m.WorkspaceRoot) {
				out.meta, out.found = m, true
			}
		case typeBranch:
			if b, ok := decodeRecord[branch](e.Payload); ok && out.branch == "" && b.Reference.Kind == "branch" {
				out.branch = short(b.Reference.Name)
			}
		case typeResumed:
			out.resumedAt = max(out.resumedAt, e.RecordedAt)
		}
	}
	out.complete = true
	return out
}

type liveSink struct {
	env  hookrun.Env
	r    *hookrun.Repo
	sent *int
}

func (s liveSink) emit(ev spool.Event) bool {
	return s.count(s.env.EmitSpooled(s.r, ev))
}

func (s liveSink) count(ok bool) bool {
	if ok {
		*s.sent++
	}
	return ok
}

func (s liveSink) touch(sid string, at time.Time, tool string, paths []string, extra map[string]any, telemetryOnly bool) bool {
	sess := session.Session{ID: sid, Tool: museTool}
	if telemetryOnly {
		return s.count(s.env.TouchTelemetryAt(s.r, sess, at, tool, paths, extra))
	}
	return s.count(s.env.TouchAt(s.r, sess, at, tool, paths, extra))
}

type liveRun struct {
	*held
	r    *hookrun.Repo
	p    *parser
	done map[string]int64
	sent int
}

func owner(env hookrun.Env, r *hookrun.Repo) string {
	profile := ""
	if env.Routing != nil {
		profile = env.Routing.Profile
	}
	return strings.Join([]string{env.Account, strconv.FormatBool(env.ServerKey), profile, r.RouteKey()}, "\x00")
}

func (c *cursor) bindOwner(o string) {
	if c.Owner != "" && c.Owner != o {
		for _, s := range c.Streams {
			s.Calls = map[string]*call{}
		}
	}
	c.Owner = o
}

func (run *liveRun) flush() {
	if run.sent > 0 && run.env.Flush != nil {
		run.env.Flush()
	}
}

func beginRun(ctx context.Context, env hookrun.Env, id string, mode lockMode, deadline time.Time) (*liveRun, bool) {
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
		pre := prescan(path, false, deadline)
		if !pre.found {
			h.release()
			return nil, !pre.complete
		}
		h.c.Workspace = filepath.Clean(pre.meta.WorkspaceRoot)
	}
	env.Cwd = h.c.Workspace
	r, err := env.Repo(ctx)
	if err != nil {
		env.Logf("muse workspace not collected: %v", err)
		h.release()
		return nil, false
	}
	h.c.bindOwner(owner(env, r))
	if !h.c.Primed {
		pre := prescan(path, true, deadline)
		if !pre.complete {
			h.release()
			return nil, true
		}
		h.c.Boundary, h.c.Primed = pre.resumedAt, true
	}
	run := &liveRun{held: h, r: r}
	if env.HistoryDone != nil {
		run.done, _ = env.HistoryDone(r.RouteKey(), museTool, id)
	}
	run.p = &parser{c: h.c, root: id, rule: liveRule(env, r), out: liveSink{env: env, r: r, sent: &run.sent}}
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
