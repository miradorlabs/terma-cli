package muse

import (
	"context"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/session"
)

const (
	eventSessionStart  = "muse-session-start"
	eventPostToolUse   = "muse-post-tool-use"
	eventPostToolBatch = "muse-post-tool-batch"
	eventStop          = "muse-stop"
	eventSessionEnd    = "muse-session-end"
	eventInterrupt     = "muse-interrupt"
	eventDrain         = "muse-drain"

	triggerStop       = "stop"
	triggerSessionEnd = "session-end"

	stopBudget      = 250 * time.Millisecond
	stopRecords     = 512
	drainTimeout    = 30 * time.Second
	drainMargin     = 2 * time.Second
	maxDrainDepth   = 4
	endPollTick     = 50 * time.Millisecond
	endPollTicks    = 10
	maxStallBackoff = time.Second
)

func sessionID(env hookrun.Env) string {
	if env.Getenv == nil {
		return ""
	}
	if id := env.Getenv(sessionEnv); session.ValidID(id) {
		return id
	}
	return ""
}

func discardInput(env hookrun.Env) {
	if env.Stdin != nil {
		_, _ = io.Copy(io.Discard, env.Stdin)
	}
}

func sweepHook(ctx context.Context, env hookrun.Env) error {
	return sweepAndMaybeFlush(ctx, env, false)
}

func interrupt(ctx context.Context, env hookrun.Env) error { return sweepAndMaybeFlush(ctx, env, true) }

func sweepAndMaybeFlush(ctx context.Context, env hookrun.Env, flush bool) error {
	discardInput(env)
	id := sessionID(env)
	if id == "" {
		return nil
	}
	run, _ := beginRun(ctx, env, id, lockWait, time.Time{})
	if run == nil {
		return nil
	}
	defer run.release()
	run.sweep(ctx, nil)
	if flush {
		run.flush()
	}
	return nil
}

var stopWithin = stopBudget

func stop(ctx context.Context, env hookrun.Env) error {
	discardInput(env)
	id := sessionID(env)
	if id == "" {
		return nil
	}
	deadline := time.Now().Add(stopWithin)
	run, busy := beginRun(ctx, env, id, lockTry, deadline)
	if run == nil {
		if busy {
			detachDrain(env, triggerStop, 0)
		}
		return nil
	}
	defer run.release()
	if run.sweep(ctx, &limits{deadline: deadline, records: stopRecords}) != reachedEnd {
		detachDrain(env, triggerStop, 0)
	}
	run.flush()
	return nil
}

func sessionEnd(context.Context, hookrun.Env) error { return nil }

func detachDrain(env hookrun.Env, trigger string, depth int) {
	home, err := os.UserHomeDir()
	if err != nil || env.Detach == nil {
		return
	}
	env.Detach(home, drainArgs(trigger, depth)...)
}

func drainArgs(trigger string, depth int) []string {
	return []string{"hook", "--user", eventDrain, trigger, strconv.Itoa(depth)}
}

func parseDrainArgs(args []string) (string, int) {
	trigger, depth := triggerStop, maxDrainDepth
	if len(args) > 0 && (args[0] == triggerStop || args[0] == triggerSessionEnd) {
		trigger = args[0]
	}
	if len(args) > 1 {
		if n, err := strconv.Atoi(args[1]); err == nil && n >= 0 && n <= maxDrainDepth {
			depth = n
		}
	}
	return trigger, depth
}

func drain(ctx context.Context, env hookrun.Env) error {
	trigger, depth := parseDrainArgs(env.Args)
	id := sessionID(env)
	if id == "" {
		return nil
	}
	run, _ := beginRun(ctx, env, id, lockDrain, time.Time{})
	if run == nil {
		return nil
	}
	defer run.release()
	deadline := time.Now().Add(drainTimeout - drainMargin)
	if d, ok := ctx.Deadline(); ok && d.Add(-drainMargin).Before(deadline) {
		deadline = d.Add(-drainMargin)
	}
	before := run.c.stream("").Seq
	lim := func() *limits { return &limits{deadline: deadline} }
	out := run.drainOnce(ctx, lim(), deadline)
	for i := 0; trigger == triggerSessionEnd && i < endPollTicks && !run.ended(before) && time.Now().Before(deadline); i++ {
		if !sleep(ctx, endPollTick) {
			break
		}
		out = run.drainOnce(ctx, lim(), deadline)
	}
	env.Unpark(run.r)
	run.flush()
	if out != reachedEnd && depth < maxDrainDepth {
		run.save()
		detachDrain(env, trigger, depth+1)
	}
	return nil
}

func (run *liveRun) ended(before int64) bool {
	return run.c.Ended > before && run.c.Ended > run.c.Resumed
}

func (run *liveRun) drainOnce(ctx context.Context, lim *limits, deadline time.Time) outcome {
	saved := 0
	lim.onLine = func(string, int64, time.Time) {
		if saved++; saved%stopRecords == 0 {
			run.save()
		}
	}
	for wait := 50 * time.Millisecond; ; wait = min(2*wait, maxStallBackoff) {
		out := run.sweep(ctx, lim)
		if out != stalled || !time.Now().Add(wait).Before(deadline) || !sleep(ctx, wait) {
			return out
		}
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
