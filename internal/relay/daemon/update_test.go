package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents/builtin"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
)

func now(waits *[]time.Duration) func(time.Duration) <-chan time.Time {
	return func(d time.Duration) <-chan time.Time {
		*waits = append(*waits, d)
		c := make(chan time.Time, 1)
		c <- time.Now()
		return c
	}
}

func once() func(time.Duration) <-chan time.Time {
	asked := false
	return func(time.Duration) <-chan time.Time {
		if asked {
			return nil
		}
		asked = true
		c := make(chan time.Time, 1)
		c <- time.Now()
		return c
	}
}

func TestTheUpdaterGoesOnAskingAfterItInstallsARelease(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	var waits []time.Duration
	var logged []string
	answers := []struct {
		version string
		err     error
	}{{"", errors.New("offline")}, {"", nil}, {"1.3.0", nil}, {"", nil}, {"1.3.1", nil}}
	calls := 0
	u := Updater{
		Every: time.Hour,
		After: func(d time.Duration) <-chan time.Time {
			if calls == len(answers) {
				stop()
				return nil
			}
			return now(&waits)(d)
		},
		Jitter: func(d time.Duration) time.Duration { return d / 4 },
		Logf:   func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) },
		Update: func(context.Context) (Pass, error) {
			a := answers[calls]
			calls++
			return Pass{Installed: a.version}, a.err
		},
	}
	installed := make(chan Pass, len(answers))
	u.Run(ctx, installed)
	close(installed)
	var got []string
	for pass := range installed {
		got = append(got, pass.Installed)
	}
	if !slices.Equal(got, []string{"1.3.0", "1.3.1"}) || calls != 5 {
		t.Fatalf("installed %q after %d attempts, want 1.3.0 then 1.3.1 after 5", got, calls)
	}
	if want := []time.Duration{15 * time.Minute, 75 * time.Minute, 75 * time.Minute, 75 * time.Minute, 75 * time.Minute}; !slices.Equal(waits, want) {
		t.Fatalf("waited %v, want %v", waits, want)
	}
	if len(logged) != 3 || logged[0] != "automatic update failed: offline" {
		t.Fatalf("logged %q", logged)
	}
}

func TestTheUpdaterNeverOutlivesTheRelayToSayWhatItInstalled(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	u := Updater{Every: time.Hour, After: once(), Jitter: func(time.Duration) time.Duration { return 0 },
		Update: func(context.Context) (Pass, error) {
			stop()
			return Pass{Installed: "1.3.0"}, nil
		}}
	done := make(chan struct{})
	go func() { u.Run(ctx, make(chan Pass)); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the updater still waits to send an install nothing will take")
	}
}

func TestAPassCutShortByTheRelayStoppingIsNoFailure(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	var logged []string
	u := Updater{Every: time.Hour, After: once(), Jitter: func(time.Duration) time.Duration { return 0 },
		Logf: func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) },
		Update: func(ctx context.Context) (Pass, error) {
			stop()
			return Pass{}, ctx.Err()
		}}
	u.Run(ctx, make(chan Pass, 1))
	if len(logged) != 0 {
		t.Fatalf("logged %q for a pass the relay cut short", logged)
	}
}

func TestTheUpdaterStopsWithTheRelay(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	u := Updater{Every: time.Hour, Update: func(context.Context) (Pass, error) {
		t.Error("asked for an update after the relay stopped")
		return Pass{}, nil
	}}
	u.Run(ctx, make(chan Pass, 1))
}

func TestAnUpdaterWithoutAPeriodAsksNothing(t *testing.T) {
	t.Parallel()
	u := Updater{Update: func(context.Context) (Pass, error) {
		t.Error("asked for an update with no period")
		return Pass{}, nil
	}}
	u.Run(t.Context(), make(chan Pass, 1))
}

func installsAtOnce() *Updater {
	return &Updater{Every: time.Hour, After: once(), Jitter: func(time.Duration) time.Duration { return 0 },
		Update: func(context.Context) (Pass, error) { return Pass{Installed: "1.3.0"}, nil }}
}

func TestAnIdleRelayRestartsOnTheReleaseItInstalled(t *testing.T) {
	stateDir, _, _ := setUpRelay(t)
	c := runConfig(stateDir, 0, nil)
	c.Version, c.Service, c.Updater = "1.2.0", true, installsAtOnce()
	var ahead atomic.Int64
	c.Engine.Now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	r := startRun(t, c)
	r.await(t, "the relay")
	ahead.Store(int64(updateQuiet))
	select {
	case <-r.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the idle relay kept running the release it replaced")
	}
	if !r.res.Updated || !r.res.Restart() || r.res.Installed != "1.3.0" {
		t.Fatalf("Run = %+v, want Updated to 1.3.0 and a restart", r.res)
	}
}

func TestARelayReplacedByAnotherInstallSaysSoAsItStops(t *testing.T) {
	stateDir, dir, _ := setUpRelay(t)
	c := runConfig(stateDir, 0, nil)
	c.Version, c.Service, c.Log = "1.2.0", true, NewLog(dir)
	c.Updater = &Updater{Every: time.Hour, After: once(), Jitter: func(time.Duration) time.Duration { return 0 },
		Update: func(context.Context) (Pass, error) { return Pass{Installed: "1.2.0", Replaced: true}, nil }}
	var ahead atomic.Int64
	c.Engine.Now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	r := startRun(t, c)
	r.await(t, "the relay")
	ahead.Store(int64(updateQuiet))
	select {
	case <-r.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the relay kept running a binary another install replaced")
	}
	if !r.res.Updated || !r.res.Restart() || r.res.Installed != "1.2.0" {
		t.Fatalf("Run = %+v, want Updated to 1.2.0 and a restart", r.res)
	}
	c.Log.Close()
	data, _ := os.ReadFile(filepath.Join(dir, LogFile))
	if !strings.Contains(string(data), "stopped (another install replaced its terma)") {
		t.Fatalf("the log reads:\n%s", data)
	}
}

func TestAReleaseAnotherInstallPutInPlaceIsLoggedAsSuch(t *testing.T) {
	t.Parallel()
	var logged []string
	u := Updater{Every: time.Hour, After: once(), Jitter: func(time.Duration) time.Duration { return 0 },
		Logf:   func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) },
		Update: func(context.Context) (Pass, error) { return Pass{Installed: "1.3.0", Replaced: true}, nil }}
	ctx, cancel := context.WithCancel(t.Context())
	installed := make(chan Pass, 1)
	go func() { <-installed; cancel() }()
	u.Run(ctx, installed)
	if len(logged) != 1 || !strings.HasPrefix(logged[0], "replaced by terma 1.3.0") {
		t.Fatalf("logged %q", logged)
	}
}

func TestAnUpdatedRelayDropsNothingItHolds(t *testing.T) {
	was := replacedMaxWait
	replacedMaxWait = time.Second
	t.Cleanup(func() { replacedMaxWait = was })
	stateDir, dir, token := setUpRelay(t)
	c := runConfig(stateDir, 0, nil)
	c.Addr, c.Version, c.Service, c.Updater = freeAddr(t), "1.2.0", true, installsAtOnce()
	var ahead atomic.Int64
	c.Engine.Now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	r := startRun(t, c)
	r.await(t, "the relay")
	postSessionlessSpans(t, c.Addr, token, 5)
	askToMakeWay(t, dir)
	select {
	case <-r.done:
		t.Fatalf("the relay restarted while it held: %+v", r.res)
	case <-time.After(3 * time.Second):
	}
	ahead.Store(int64(relay.DefaultTraceHold + time.Minute))
	select {
	case <-r.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the relay kept running once its hold was empty and its agents quiet")
	}
	if !r.res.Updated || !r.res.Restart() {
		t.Fatalf("Run = %+v, want Updated and a restart", r.res)
	}
	if got := counters(t, filepath.Join(dir, StatsFile))["dropped.no_session_trace_at_exit.traces"]; got != 0 {
		t.Fatalf("the restart dropped %d held spans", got)
	}
}

func TestAnUpdatedRelayRestartsWhileARouteKeepsFailing(t *testing.T) {
	var refused atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		refused.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(upstream.Close)
	stateDir, _, token := setUpRelay(t)
	c := runConfig(stateDir, 0, nil)
	c.Addr, c.Version, c.Service = freeAddr(t), "1.2.0", true
	var ahead atomic.Int64
	c.Engine.Now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	c.Engine.CatchAll = func() (claim.Claim, bool) { return claim.Claim{ProjectID: "project"}, true }
	c.Engine.Resolve = func(claim.Claim) (relay.Policy, error) {
		return relay.Policy{Endpoint: upstream.URL, Key: "revoked"}, nil
	}
	install := make(chan struct{})
	c.Updater = &Updater{Every: time.Hour, After: once(), Jitter: func(time.Duration) time.Duration { return 0 },
		Update: func(ctx context.Context) (Pass, error) {
			select {
			case <-install:
				return Pass{Installed: "1.3.0"}, nil
			case <-ctx.Done():
				return Pass{}, ctx.Err()
			}
		}}
	r := startRun(t, c)
	r.await(t, "the relay")
	postSessionlessSpans(t, c.Addr, token, 5)
	ahead.Store(int64(relay.DefaultTraceHold + time.Minute))
	for deadline := time.Now().Add(10 * time.Second); refused.Load() == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the catch-all route never tried to deliver")
		}
	}
	close(install)
	select {
	case <-r.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the relay kept running the release it replaced while a route kept failing")
	}
	if !r.res.Updated || !r.res.Restart() || r.res.Installed != "1.3.0" {
		t.Fatalf("Run = %+v, want Updated to 1.3.0 and a restart", r.res)
	}
}

func TestAnUpdatedRelayRestartsWhenASendFailsAsItStops(t *testing.T) {
	var refused atomic.Int64
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		refused.Add(1)
		<-release
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(upstream.Close)
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	stateDir, _, token := setUpRelay(t)
	c := runConfig(stateDir, 0, nil)
	c.Addr, c.Version, c.Service = freeAddr(t), "1.2.0", true
	var ahead atomic.Int64
	c.Engine.Now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	c.Engine.CatchAll = func() (claim.Claim, bool) { return claim.Claim{ProjectID: "project"}, true }
	c.Engine.Resolve = func(claim.Claim) (relay.Policy, error) {
		return relay.Policy{Endpoint: upstream.URL, Key: "revoked"}, nil
	}
	install := make(chan struct{})
	c.Updater = &Updater{Every: time.Hour, After: once(), Jitter: func(time.Duration) time.Duration { return 0 },
		Update: func(ctx context.Context) (Pass, error) {
			select {
			case <-install:
				return Pass{Installed: "1.3.0"}, nil
			case <-ctx.Done():
				return Pass{}, ctx.Err()
			}
		}}
	r := startRun(t, c)
	r.await(t, "the relay")
	postSessionlessSpans(t, c.Addr, token, 5)
	ahead.Store(int64(relay.DefaultTraceHold + time.Minute))
	for deadline := time.Now().Add(10 * time.Second); refused.Load() == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the catch-all route never tried to deliver")
		}
	}
	close(install)
	time.Sleep(2500 * time.Millisecond)
	close(release)
	select {
	case <-r.done:
	case <-time.After(2 * time.Second):
		t.Fatal("a send refused as the relay stopped kept it running until its grace ran out")
	}
	if !r.res.Updated || !r.res.Restart() || r.res.Installed != "1.3.0" {
		t.Fatalf("Run = %+v, want Updated to 1.3.0 and a restart", r.res)
	}
}

func TestAnUpdatedRelayNeverDropsWhatItHoldsAfterThePauseWait(t *testing.T) {
	was := updatePauseWait
	updatePauseWait = time.Second
	t.Cleanup(func() { updatePauseWait = was })
	stateDir, dir, token := setUpRelay(t)
	c := runConfig(stateDir, 0, nil)
	c.Addr, c.Version, c.Service, c.Updater = freeAddr(t), "1.2.0", true, installsAtOnce()
	var ahead atomic.Int64
	c.Engine.Now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	r := startRun(t, c)
	r.await(t, "the relay")
	postSessionlessSpans(t, c.Addr, token, 5)
	select {
	case <-r.done:
		t.Fatalf("the relay restarted while it held, past the pause wait: %+v", r.res)
	case <-time.After(updatePauseWait + 2*time.Second):
	}
	ahead.Store(int64(relay.DefaultTraceHold + time.Minute))
	select {
	case <-r.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the relay kept running once its hold was empty")
	}
	if !r.res.Updated {
		t.Fatalf("Run = %+v, want Updated", r.res)
	}
	if got := counters(t, filepath.Join(dir, StatsFile))["dropped.no_session_trace_at_exit.traces"]; got != 0 {
		t.Fatalf("the restart dropped %d held spans", got)
	}
}

func TestSteadyPolicyWaitsDoNotKeepAnUpdateFromRestarting(t *testing.T) {
	was := updatePauseWait
	updatePauseWait = time.Second
	t.Cleanup(func() { updatePauseWait = was })
	stateDir, _, token := setUpRelay(t)
	c := runConfig(stateDir, 0, nil)
	c.Addr, c.Version, c.Service, c.Updater = freeAddr(t), "1.2.0", true, installsAtOnce()
	c.Engine.Lookup = func(string, time.Time) (claim.Claim, bool) { return claim.Claim{ProjectID: "p3"}, true }
	c.Engine.Resolve = func(claim.Claim) (relay.Policy, error) { return relay.Policy{}, relay.ErrNoKey }
	c.Engine.Correlators = builtin.Agents("").With[shape.Correlator]()
	r := startRun(t, c)
	r.await(t, "the relay")
	stop := make(chan struct{})
	sent := make(chan struct{})
	go func() {
		defer close(sent)
		for {
			select {
			case <-stop:
				return
			case <-time.After(100 * time.Millisecond):
				_, _ = exportSpans(c.Addr, token, "D", 1)
			}
		}
	}()
	defer func() { close(stop); <-sent }()
	select {
	case <-r.done:
	case <-time.After(updatePauseWait + 5*time.Second):
		t.Fatal("steady exports waiting for their policy kept the update from restarting")
	}
	if !r.res.Updated {
		t.Fatalf("Run = %+v, want Updated", r.res)
	}
	if l, err := relay.ReadOutboxLosses(c.Engine.Dir); err != nil || l.Counts["policy_timeout"] == 0 {
		t.Fatalf("losses = %+v, %v; want the dropped parts counted", l, err)
	}
}

func TestALaterInstallDoesNotStartTheWaitForAPauseAgain(t *testing.T) {
	was := updatePauseWait
	updatePauseWait = 2 * time.Second
	t.Cleanup(func() { updatePauseWait = was })
	stateDir, _, _ := setUpRelay(t)
	c := runConfig(stateDir, 0, nil)
	c.Version, c.Service = "1.2.0", true
	var installs atomic.Int64
	c.Updater = &Updater{Every: 200 * time.Millisecond, Jitter: func(time.Duration) time.Duration { return 0 },
		Update: func(context.Context) (Pass, error) {
			return Pass{Installed: fmt.Sprintf("1.3.%d", installs.Add(1))}, nil
		}}
	r := startRun(t, c)
	r.await(t, "the relay")
	select {
	case <-r.done:
	case <-time.After(15 * time.Second):
		t.Fatalf("after %d installs the relay still waits for a pause", installs.Load())
	}
	if !r.res.Updated || installs.Load() < 2 {
		t.Fatalf("Run = %+v after %d installs, want Updated after several", r.res, installs.Load())
	}
}
