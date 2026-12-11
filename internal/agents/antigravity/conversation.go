package antigravity

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type antigravityConversation struct {
	e  hookrun.Env
	r  *hookrun.Repo
	in *antigravityHookInput

	acp     bool
	held    bool
	unlock  func()
	path    string
	state   antigravityCallState
	began   bool
	before  []byte
	created bool

	version      func() string
	turn         string
	turnBytes    []byte
	sawPrompt    bool
	failedSteps  map[int64]bool
	failedLoaded bool
	models       antigravityTrajectoryModels
	modelsSynced bool
	latestSynced bool

	content *antigravityContent
	paths   *antigravityPaths
	call    antigravityOwnCall
}

type antigravityOwnCall struct {
	step int64
	at   time.Time
}

func (o *antigravityOwnCall) meet(step int64, stamp func() time.Time) {
	if step == o.step && o.at.IsZero() {
		o.at = stamp()
	}
}

func (o *antigravityOwnCall) time(next func() time.Time) time.Time {
	if !o.at.IsZero() {
		return o.at
	}
	return next()
}

func openAntigravityConversation(ctx context.Context, e hookrun.Env, r *hookrun.Repo, in *antigravityHookInput) *antigravityConversation {
	_, acp := antigravityTrajectoryAppData(in)
	c := &antigravityConversation{e: e, r: r, in: in, acp: acp, call: antigravityOwnCall{step: -1}, paths: newAntigravityPaths(e, r)}
	transcript := antigravityTranscript(in)
	id := in.id()
	if transcript == "" || e.Spool == nil || !session.ValidID(id) {
		return c
	}
	dir := filepath.Join(e.StateDir, antigravityCallDir)
	if os.MkdirAll(dir, 0o700) != nil {
		return c
	}
	c.path = filepath.Join(dir, hookrun.EvidenceID(id)+".json")
	lockCtx, cancel := context.WithTimeout(ctx, antigravityCallLockWait)
	defer cancel()
	unlock, err := flock.Lock(lockCtx, c.path+".lock")
	if err != nil {
		e.Logf("antigravity calls: %v", err)
		return c
	}
	c.held, c.unlock = true, unlock
	c.state = antigravityCallState{Step: -1}
	b, readErr := os.ReadFile(c.path)
	c.created = os.IsNotExist(readErr)
	c.began = readErr != nil || json.Unmarshal(b, &c.state) != nil
	if c.began {
		c.state = antigravityCallState{Step: -1}
		if info, err := os.Stat(transcript); err == nil {
			c.state.Before = info.Size()
		}
	}
	c.before, _ = json.Marshal(c.state)
	return c
}

func (c *antigravityConversation) stamp(t time.Time) time.Time {
	if !c.held {
		return t
	}
	ms := t.UnixMilli()
	if ms <= c.state.Clock {
		ms = c.state.Clock + 1
	}
	c.state.Clock = ms
	return time.UnixMilli(ms).UTC()
}

func (c *antigravityConversation) now() time.Time { return c.stamp(c.e.Time()) }

func (c *antigravityConversation) at(env hookrun.Env) hookrun.Env {
	env.Now = c.now()
	return env
}

func (c *antigravityConversation) callTime() time.Time { return c.call.time(c.now) }

func (c *antigravityConversation) contentFor() antigravityContent {
	if c.content == nil {
		content := antigravityContentFor(c.e, c.r, c.in, c.paths)
		c.content = &content
	}
	return *c.content
}

func (c *antigravityConversation) refuses(name string, args json.RawMessage) bool {
	return c.paths.refuses(c.e.Cwd, name, args)
}

func (c *antigravityConversation) stepOutcomes() map[int64]bool {
	if !c.failedLoaded {
		c.failedLoaded = true
		c.failedSteps = updateAntigravityStepOutcomes(antigravityTranscript(c.in), &c.state)
	}
	return c.failedSteps
}

func (c *antigravityConversation) syncTrajectoryModels(ctx context.Context, step int64) {
	dbPath := antigravityTrajectoryDBPath(antigravityAppData(c.in), c.in.id())
	if dbPath == "" {
		c.modelsSynced = true
		c.latestSynced = true
		return
	}
	if c.held {
		if c.modelsSynced {
			return
		}
		c.modelsSynced = true
		readCtx, cancel := context.WithTimeout(ctx, antigravityTrajectoryTimeout)
		defer cancel()
		if err := updateAntigravityTrajectoryModels(readCtx, dbPath, &c.state); err != nil {
			c.e.Logf("antigravity trajectory db: %v", err)
		}
		return
	}
	if step < 0 {
		if c.latestSynced || c.modelsSynced {
			return
		}
		c.latestSynced = true
		readCtx, cancel := context.WithTimeout(ctx, antigravityTrajectoryTimeout)
		defer cancel()
		latest, err := readAntigravityLatestModel(readCtx, dbPath)
		if err != nil {
			c.e.Logf("antigravity trajectory db: %v", err)
		} else if latest != "" {
			c.models.latest = latest
		}
		return
	}
	if c.modelsSynced {
		return
	}
	c.modelsSynced = true
	c.latestSynced = true
	readCtx, cancel := context.WithTimeout(ctx, antigravityTrajectoryTimeout)
	defer cancel()
	models, err := readAntigravityTrajectoryModels(readCtx, dbPath)
	if err != nil {
		c.e.Logf("antigravity trajectory db: %v", err)
	} else {
		c.models = models
	}
}

func (c *antigravityConversation) modelFor(ctx context.Context, step int64, explicit string) string {
	model := cmp.Or(explicit, c.in.ModelName)
	if model != "" {
		c.state.Model = model
		return model
	}
	c.syncTrajectoryModels(ctx, step)
	if c.held {
		if step >= 0 {
			if stepModel := c.state.StepModels[step]; stepModel != "" {
				return stepModel
			}
		}
		return c.state.Model
	}
	model = cmp.Or(c.models.forStep(step), c.state.Model)
	if model != "" {
		c.state.Model = model
	}
	return model
}

func (c *antigravityConversation) markToolStep(step int64) {
	if slices.Contains(c.state.EmittedToolSteps, step) {
		return
	}
	c.state.EmittedToolSteps = append(c.state.EmittedToolSteps, step)
	if len(c.state.EmittedToolSteps) > 256 {
		c.state.EmittedToolSteps = c.state.EmittedToolSteps[len(c.state.EmittedToolSteps)-256:]
	}
}

func (c *antigravityConversation) close() {
	if !c.held {
		return
	}
	defer c.unlock()
	if b, err := json.Marshal(c.state); err == nil && (c.began || !bytes.Equal(b, c.before)) {
		if err := hookrun.WriteState(c.path, b); err != nil {
			c.e.Logf("antigravity calls state: %v", err)
		}
	}
	if c.created {
		hookrun.PruneState(filepath.Dir(c.path), c.e.Time().Add(-spool.MaxAge))
	}
}
