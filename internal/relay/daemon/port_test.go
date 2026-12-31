package daemon

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestAHookStartedRelayWaitsForItsPort(t *testing.T) {
	t.Parallel()
	stateDir, dir, _ := setUpRelay(t)
	holder, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c := runConfig(stateDir, 0, nil)
	c.Addr, c.Launch, c.Follow = holder.Addr().String(), LaunchHook, true
	r := startRun(t, c)
	for deadline := time.Now().Add(5 * time.Second); !failedJustNow(dir); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the taken port was not recorded for doctor")
		}
	}
	free := 0
	for range 20 {
		if !Running(dir) {
			free++
		}
		time.Sleep(20 * time.Millisecond)
	}
	if free == 0 {
		t.Error("the relay keeps its lock while it waits, so nothing can stop or replace it")
	}
	_ = holder.Close()
	r.await(t, "the relay whose port was taken")
	if _, err := os.Stat(filepath.Join(dir, ErrorFile)); !os.IsNotExist(err) {
		t.Errorf("the failure is still recorded once the relay listens: %v", err)
	}
}

func TestARelayGivesUpOnATakenPort(t *testing.T) {
	was := portWait
	portWait = 700 * time.Millisecond
	t.Cleanup(func() { portWait = was })
	holder, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Close() }()
	for _, tc := range []struct {
		launch      Launch
		least, most time.Duration
	}{{LaunchHook, portWait, 5 * time.Second}, {LaunchManual, 0, portPoll}} {
		stateDir, _, _ := setUpRelay(t)
		c := runConfig(stateDir, 0, nil)
		c.Addr, c.Launch = holder.Addr().String(), tc.launch
		began := time.Now()
		_, err := Run(t.Context(), c)
		if took := time.Since(began); !errors.Is(err, syscall.EADDRINUSE) || took < tc.least || took > tc.most {
			t.Errorf("launched by %s: gave up after %v with %v", tc.launch, took, err)
		}
	}
}

func TestAHookWaitsForTheRelaysRecordAndNeverForItsPort(t *testing.T) {
	stateDir, dir, _ := setUpRelay(t)
	port, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = port.Close() }()
	var dialled atomic.Bool
	go func() {
		if _, err := port.Accept(); err == nil {
			dialled.Store(true)
		}
	}()
	record := []byte(`{"pid":4242}`)
	for name, data := range map[string][]byte{AddrFile: []byte(port.Addr().String()), RunFile: record} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	was := start
	t.Cleanup(func() { start = was })
	const startup = 200 * time.Millisecond
	start = func(dir, _ string, _ ...string) error {
		time.AfterFunc(startup, func() { _ = os.WriteFile(filepath.Join(dir, RunFile), record, 0o600) })
		return nil
	}
	began := time.Now()
	Spawn(stateDir, "")
	if took := time.Since(began); took < startup || took >= StartWait {
		t.Errorf("the hook waited %v for a relay that listened after %v", took, startup)
	}
	if dialled.Load() {
		t.Error("the hook connected to the port, which can take it from the relay")
	}
}
