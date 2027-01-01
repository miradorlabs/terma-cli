package daemon

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"

	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func TestRelayCheckIn(t *testing.T) {
	stateDir, dir, _ := setUpRelay(t)
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	_ = free.Close()
	if err := os.WriteFile(filepath.Join(dir, AddrFile), []byte(addr), 0o600); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if ok, what := CheckIn(t.Context(), stateDir); ok || !strings.Contains(what, "did not answer") || time.Since(start) > 3*time.Second {
		t.Fatalf("no relay: %v %q after %v", ok, what, time.Since(start))
	}
	writeRunInfo(t, dir, RunInfo{PID: os.Getpid()})
	for _, tc := range []struct {
		status int
		body   string
		ok     bool
		says   string
	}{
		{200, `{}`, true, "reported to your organization"},
		{502, `{"error":"no key for this project on this machine"}`, true, "once a repository is connected"},
		{502, `{"error":"invalid token"}`, false, "invalid token"},
	} {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/heartbeat" || r.URL.Query().Get("reason") != "setup" {
				http.NotFound(w, r)
				return
			}
			w.WriteHeader(tc.status)
			fmt.Fprint(w, tc.body)
		})}
		go func() { _ = srv.Serve(ln) }()
		unlock, _ := flock.TryLock(filepath.Join(dir, LockFile))
		ok, what := CheckIn(t.Context(), stateDir)
		if unlock != nil {
			unlock()
		}
		_ = srv.Close()
		if ok != tc.ok || !strings.Contains(what, tc.says) {
			t.Errorf("%d %s: %v %q", tc.status, tc.body, ok, what)
		}
	}
}

func TestCheckInKeepsTheTokenFromAnotherProcess(t *testing.T) {
	stateDir, dir, _ := setUpRelay(t)
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked.Add(1) }))
	defer srv.Close()
	addr := srv.Listener.Addr().String()
	if err := os.WriteFile(filepath.Join(dir, AddrFile), []byte(addr), 0o600); err != nil {
		t.Fatal(err)
	}
	check := func(ctx context.Context, when string) {
		t.Helper()
		ok, what := CheckIn(ctx, stateDir)
		if ok || !strings.Contains(what, "another process is listening on "+addr) {
			t.Errorf("%s: CheckIn = %v %q, want it to name the other process", when, ok, what)
		}
		if n := asked.Swap(0); n != 0 {
			t.Errorf("%s: the other process got %d requests, want none", when, n)
		}
	}
	check(t.Context(), "no relay")
	unlock, err := flock.TryLock(filepath.Join(dir, LockFile))
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 600*time.Millisecond)
	defer cancel()
	check(ctx, "a relay that has not bound its port")
}

func TestCheckInWaitsForAStartingRelay(t *testing.T) {
	for _, tc := range []struct {
		name    string
		service bool
	}{{"holding its lock", false}, {"as a service", true}} {
		t.Run(tc.name, func(t *testing.T) {
			stateDir, dir := sandboxService(t)
			if err := os.WriteFile(claim.TokenPath(stateDir), []byte("tok\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			free, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			addr := free.Addr().String()
			_ = free.Close()
			if err := os.WriteFile(filepath.Join(dir, AddrFile), []byte(addr), 0o600); err != nil {
				t.Fatal(err)
			}
			hold := func() func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				unlock, err := flock.Lock(ctx, filepath.Join(dir, LockFile))
				if err != nil {
					t.Error(err)
					return func() {}
				}
				return unlock
			}
			unlock := func() {}
			if tc.service {
				m, err := Service(stateDir)
				if err != nil {
					t.Fatal(err)
				}
				path, err := m.Path()
				if err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				unlock = hold()
			}
			var auth atomic.Value
			srv := &http.Server{Handler: http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { auth.Store(r.Header.Get("Authorization")) })}
			started := make(chan struct{})
			go func() {
				defer close(started)
				time.Sleep(400 * time.Millisecond)
				if tc.service {
					unlock = hold()
				}
				ln, err := net.Listen("tcp", addr)
				if err != nil {
					t.Error(err)
					return
				}
				go func() { _ = srv.Serve(ln) }()
				if err := os.WriteFile(filepath.Join(dir, RunFile), fmt.Appendf(nil, `{"pid":%d}`, os.Getpid()), 0o600); err != nil {
					t.Error(err)
				}
			}()
			ok, what := CheckIn(t.Context(), stateDir)
			<-started
			_ = srv.Close()
			unlock()
			if !ok || auth.Load() != "Bearer tok" {
				t.Errorf("CheckIn = %v %q with %v, want it to reach the relay once it serves", ok, what, auth.Load())
			}
		})
	}
}

func TestARunSendsItsExitHeartbeat(t *testing.T) {
	t.Parallel()
	stateDir, dir, _ := setUpRelay(t)
	var mu sync.Mutex
	var beats []*logspb.LogsData
	lockFree := false
	c := runConfig(stateDir, time.Millisecond, nil)
	c.Launch, c.Version = LaunchHook, "1.2.0"
	c.Engine.HeartbeatEvery = time.Hour
	c.Engine.HeartbeatSend = func(_ context.Context, b *logspb.LogsData) error {
		unlock, err := flock.TryLock(filepath.Join(dir, LockFile))
		if err == nil {
			unlock()
		}
		mu.Lock()
		beats = append(beats, b)
		lockFree = err == nil
		mu.Unlock()
		return nil
	}
	res, err := Run(t.Context(), c)
	if err != nil || res.Restart() || res.SetupGone || res.AlreadyRunning {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	mu.Lock()
	sent := len(beats)
	mu.Unlock()
	if sent != 0 {
		t.Fatalf("Run sent %d beats itself, want its caller to send the exit beat", sent)
	}
	res.ExitBeat()
	mu.Lock()
	defer mu.Unlock()
	if len(beats) != 1 {
		t.Fatalf("%d beats, want the one exit beat", len(beats))
	}
	beat := beats[0]
	rec := beat.ResourceLogs[0].ScopeLogs[0].LogRecords[0]
	if reason := attrOf(rec.Attributes, semconv.TermaRelayHeartbeatReasonKey); reason != semconv.TermaRelayHeartbeatReasonExit {
		t.Fatalf("exit beat reason = %q", reason)
	}
	if exit := attrOf(rec.Attributes, semconv.TermaRelayExitReasonKey); exit != semconv.TermaRelayExitReasonIdle {
		t.Fatalf("exit reason = %q", exit)
	}
	if launch := attrOf(beat.ResourceLogs[0].Resource.Attributes, semconv.TermaRelayLaunchKey); launch != semconv.TermaRelayLaunchHook {
		t.Fatalf("launch = %q", launch)
	}
	if !lockFree {
		t.Fatal("the exit beat was sent while the relay held its lock")
	}
}

func attrOf(kvs []*commonpb.KeyValue, key string) string {
	for _, kv := range kvs {
		if kv.Key == key {
			return kv.Value.GetStringValue()
		}
	}
	return ""
}

func TestARelayWhoseSetupWentSendsNoExitHeartbeat(t *testing.T) {
	t.Parallel()
	stateDir, _, token := setUpRelay(t)
	var beats atomic.Int32
	c := runConfig(stateDir, 0, nil)
	c.Engine.HeartbeatEvery = time.Hour
	c.Engine.HeartbeatSend = func(context.Context, *logspb.LogsData) error { beats.Add(1); return nil }
	r := startRun(t, c)
	r.await(t, "the relay")
	if err := os.Remove(token); err != nil {
		t.Fatal(err)
	}
	select {
	case <-r.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the relay kept running once its setup went")
	}
	if !r.res.SetupGone {
		t.Fatalf("Run = %+v, want SetupGone", r.res)
	}
	r.res.ExitBeat()
	if n := beats.Load(); n != 0 {
		t.Fatalf("%d beats after teardown, want none", n)
	}
}

func TestLastBeatDue(t *testing.T) {
	for _, tc := range []struct {
		res  Result
		want bool
	}{
		{Result{}, true}, {Result{Replaced: true}, true}, {Result{Updated: true}, true},
		{Result{Service: true}, false}, {Result{Service: true, Replaced: true}, false}, {Result{Service: true, Updated: true}, false},
	} {
		if got := tc.res.LastBeatDue(); got != tc.want {
			t.Errorf("%+v.LastBeatDue() = %v, want %v", tc.res, got, tc.want)
		}
	}
}
