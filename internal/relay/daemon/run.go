package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

type Config struct {
	StateDir    string
	Addr        string
	Idle        time.Duration
	Service     bool
	Follow      bool
	Launch      Launch
	Environment string
	Version     string
	Engine      relay.Options
	Workers     []func(ctx context.Context)
	Updater     *Updater
	Listening   func(addr net.Addr, hold time.Duration)
	OnRelay     func(*relay.Relay)
	Log         *Log
	Backfill    *Backfill
	Busy        func() bool
	retrying    bool
}

type Result struct {
	AlreadyRunning bool
	Service        bool
	Replaced       bool
	Updated        bool
	Installed      string
	SetupGone      bool
	exitBeat       func()
}

func (r Result) ExitBeat() {
	if r.exitBeat != nil {
		r.exitBeat()
	}
}

func (r Result) LastBeatDue() bool { return !r.Service }

func (r Result) Restart() bool {
	return r.Replaced || r.Updated || r.Service && !r.SetupGone && !r.AlreadyRunning
}

func Run(ctx context.Context, c Config) (Result, error) {
	res, err := runOnce(ctx, c)
	if c.Launch != LaunchHook {
		return res, err
	}
	for deadline := time.Now().Add(portWait); errors.Is(err, syscall.EADDRINUSE) && time.Now().Before(deadline); {
		select {
		case <-ctx.Done():
			return res, err
		case <-time.After(portPoll):
		}
		c.Follow, c.retrying = false, true
		res, err = runOnce(ctx, c)
	}
	return res, err
}

func runOnce(ctx context.Context, c Config) (Result, error) {
	res := Result{Service: c.Service}
	dir := claim.Dir(c.StateDir)
	if res.Service {
		if _, err := Token(c.StateDir); err != nil {
			res.SetupGone = true
			return res, nil
		}
	}
	var unlock func()
	var busy bool
	var err error
	switch {
	case c.Follow && !res.Service:
		unlock, busy, err = followTurn(ctx, dir)
	case res.Service:
		unlock, busy, err = lock(ctx, dir, lockPoll, ServiceWaitFile)
	default:
		unlock, busy, err = lock(ctx, dir, 0, "")
	}
	if err != nil {
		return res, err
	}
	if unlock == nil {
		res.AlreadyRunning = busy
		return res, nil
	}
	defer unlock()
	_ = os.Remove(filepath.Join(dir, RunFile))
	lockCtx, lockCancel := context.WithTimeout(ctx, routingLockWait)
	routingLock := filepath.Join(dir, RoutingLockFile)
	unlockRouting, _ := flock.Lock(lockCtx, routingLock)
	lockCancel()
	defer func() {
		if unlockRouting != nil {
			unlockRouting()
		}
	}()
	holdRouting := func() {
		if unlockRouting == nil {
			unlockRouting, _ = flock.TryLock(routingLock)
		}
	}
	token, err := Token(c.StateDir)
	if err != nil {
		return res, err
	}
	addr := c.Addr
	if addr == "" {
		addr = Addr(dir)
	}
	ln, err := listen(dir, addr)
	if err != nil {
		if !c.retrying {
			c.Log.Printf("relay pid %d: %v", os.Getpid(), err)
		}
		return res, err
	}
	opts := c.Engine
	opts.Token = token
	launch := cmp.Or(c.Launch, LaunchManual)
	if res.Service {
		launch = LaunchService
	}
	opts.Launch = string(launch)
	r := relay.New(opts)
	if c.OnRelay != nil {
		c.OnRelay(r)
	}
	c.Log.Printf("relay pid %d (%s, %s) listening on %s", os.Getpid(), launch, cmp.Or(c.Environment, "prod"), ln.Addr())
	if c.Listening != nil {
		c.Listening(ln.Addr(), opts.Hold)
	}
	claim.Prune(c.StateDir, time.Now())
	runPath := filepath.Join(dir, RunFile)
	record, _ := json.Marshal(RunInfo{PID: os.Getpid(), Environment: c.Environment, Launch: launch, Service: res.Service, Version: c.Version, Routing: true})
	record = append(record, '\n')
	_ = config.WriteFileAtomicNoSync(runPath, record, 0o600)
	defer func() { _ = os.Remove(runPath) }()

	engineCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	var accepted fresh
	var open sync.WaitGroup
	track := func(c net.Conn, s http.ConnState) {
		accepted.track(c, s)
		switch s {
		case http.StateNew:
			open.Add(1)
		case http.StateClosed, http.StateHijacked:
			open.Done()
		}
	}
	srv := &http.Server{Handler: accepted.handler(r.Handler()), ConnContext: accepted.connContext(r.ConnContext), ConnState: track,
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	engine := make(chan struct{})
	go func() { r.Run(engineCtx); close(engine) }()
	var workers sync.WaitGroup
	for _, w := range c.Workers {
		workers.Go(func() { w(engineCtx) })
	}
	stopCtx, stopCancel := context.WithCancel(context.WithoutCancel(ctx))
	defer stopCancel()
	backfillDone := make(chan struct{})
	idleBusy := c.Busy
	if c.Backfill != nil {
		go func() { c.Backfill.Run(stopCtx); close(backfillDone) }()
		if idleBusy == nil {
			idleBusy = c.Backfill.Busy
		}
	} else {
		close(backfillDone)
	}
	updated := make(chan Pass, 1)
	if c.Updater != nil {
		u := *c.Updater
		if u.Logf == nil {
			u.Logf = c.Log.Printf
		}
		workers.Go(func() { u.Run(engineCtx, updated) })
	}

	why, installed, serveErr := watch(ctx, r, c.StateDir, record, holdRouting, c.Idle, idleBusy, served, updated)
	stopCancel()
	res.Replaced = why == stopReplaced
	res.Updated = why == stopUpdated || why == stopUpdatedByAnother
	if res.Updated {
		res.Installed = installed
	}
	res.SetupGone = why == stopSetupGone || !setUp(c.StateDir)
	if why != stopServeFailed {
		_ = ln.Close()
		<-served
		accepted.await(newRequestWait)
	}
	shutdown, cancelShutdown := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelShutdown()
	if srv.Shutdown(shutdown) != nil {
		_ = srv.Close()
	}
	open.Wait()
	cancel()
	<-engine
	workers.Wait()
	<-backfillDone
	snap := r.Stats().Snapshot()
	if data, err := json.MarshalIndent(snap, "", "  "); err == nil {
		statsPath := filepath.Join(dir, StatsFile)
		_ = os.Rename(statsPath, filepath.Join(dir, PrevStatsFile))
		_ = config.WriteFileAtomicNoSync(statsPath, append(data, '\n'), 0o600)
	}
	if line, err := json.Marshal(snap.Counters); err == nil {
		c.Log.Printf("relay pid %d stopped (%s): %s", os.Getpid(), why.describe(serveErr), line)
	}
	if !res.SetupGone {
		exit := why.exit(serveErr)
		res.exitBeat = func() {
			ctx, cancel := context.WithTimeout(context.Background(), exitBeatWait)
			defer cancel()
			_ = r.StopHeartbeat(ctx, exit)
		}
	}
	return res, serveErr
}

type stopReason int

const (
	stopAsked stopReason = iota
	stopIdle
	stopReplaced
	stopUpdated
	stopUpdatedByAnother
	stopSetupGone
	stopServeFailed
)

func (r stopReason) describe(err error) string {
	switch {
	case err != nil:
		return err.Error()
	case r == stopReplaced:
		return "a newer terma asked it to make way"
	case r == stopUpdated:
		return "it installed a newer terma"
	case r == stopUpdatedByAnother:
		return "another install replaced its terma"
	case r == stopSetupGone:
		return "its setup was removed"
	case r == stopIdle:
		return "idle"
	}
	return "asked to stop"
}

const exitBeatWait = 3 * time.Second

func (r stopReason) exit(err error) string {
	switch {
	case err != nil:
		return semconv.TermaRelayExitReasonServeFailed
	case r == stopReplaced:
		return semconv.TermaRelayExitReasonReplaced
	case r == stopUpdated, r == stopUpdatedByAnother:
		return semconv.TermaRelayExitReasonUpdated
	case r == stopIdle:
		return semconv.TermaRelayExitReasonIdle
	}
	return semconv.TermaRelayExitReasonAsked
}

var portWait = 5 * time.Minute

const portPoll = 500 * time.Millisecond

func setUp(stateDir string) bool {
	_, err := Token(stateDir)
	return err == nil
}

type RunInfo struct {
	PID         int    `json:"pid"`
	Environment string `json:"environment"`
	Launch      Launch `json:"launch"`
	Service     bool   `json:"service"`
	Version     string `json:"version,omitempty"`
	Routing     bool   `json:"routing,omitempty"`
}

func RunningRelay(dir string) (RunInfo, bool) {
	if !Running(dir) {
		return RunInfo{}, false
	}
	data, err := os.ReadFile(filepath.Join(dir, RunFile))
	if err != nil {
		return RunInfo{}, false
	}
	var info RunInfo
	if json.Unmarshal(data, &info) != nil || info.PID <= 0 {
		return RunInfo{}, false
	}
	if info.Launch == "" && info.Service {
		info.Launch = LaunchService
	}
	return info, true
}

func listen(dir, addr string) (net.Listener, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		err = fmt.Errorf("relay: listen on %s: %w", addr, err)
		_ = config.WriteFileAtomicNoSync(filepath.Join(dir, ErrorFile), []byte(time.Now().UTC().Format(time.RFC3339)+" "+err.Error()+"\n"), 0o600)
		return nil, err
	}
	_ = os.Remove(filepath.Join(dir, ErrorFile))
	return ln, nil
}

func watch(ctx context.Context, r *relay.Relay, stateDir string, record []byte, holdRouting func(), idle time.Duration, busy func() bool, served <-chan error, updated <-chan Pass) (stopReason, string, error) {
	dir := claim.Dir(stateDir)
	var replacing time.Time
	var upgraded time.Time
	var installed Pass
	lastPrune := time.Now()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return stopAsked, installed.Installed, nil
		case err := <-served:
			if errors.Is(err, http.ErrServerClosed) {
				err = nil
			}
			return stopServeFailed, installed.Installed, err
		case installed = <-updated:
			if upgraded.IsZero() {
				upgraded = time.Now()
			}
		case <-tick.C:
		}
		if !setUp(stateDir) {
			return stopSetupGone, installed.Installed, nil
		}
		holdRouting()
		_ = config.WriteFileAtomic(filepath.Join(dir, RunFile), record, 0o600)
		if requested(dir, StopFile) {
			return stopAsked, installed.Installed, nil
		}
		if replacing.IsZero() && requested(dir, ReplaceFile) {
			replacing = time.Now()
		}
		if !upgraded.IsZero() {
			quiet, paused := updateQuiet, time.Since(upgraded) >= updatePauseWait
			if paused {
				quiet = 0
			}
			if r.Quiesce(quiet) || paused && r.QuiesceDroppingPolicyWaits(quiet) {
				if installed.Replaced {
					return stopUpdatedByAnother, installed.Installed, nil
				}
				return stopUpdated, installed.Installed, nil
			}
		} else if !replacing.IsZero() && (!r.Holding() || time.Since(replacing) >= replacedMaxWait) {
			return stopReplaced, installed.Installed, nil
		}
		if time.Since(lastPrune) > time.Hour {
			claim.Prune(stateDir, time.Now())
			lastPrune = time.Now()
		}
		if d, quiet := r.Idle(); quiet && idle > 0 && d >= idle && (busy == nil || !busy()) {
			return stopIdle, installed.Installed, nil
		}
	}
}

func requested(dir, name string) bool {
	path := filepath.Join(dir, name)
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	_ = os.Remove(path)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	return pid == os.Getpid()
}
