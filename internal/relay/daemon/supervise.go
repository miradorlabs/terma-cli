package daemon

import (
	"context"
	"os/exec"
	"time"

	"github.com/miradorlabs/terma-cli/internal/relay/service"
)

type Supervisor struct {
	Start                             func() *exec.Cmd
	Installed                         func() bool
	Stop                              func()
	Logf                              func(string, ...any)
	MinPause, MaxPause, Healthy, Poll time.Duration
}

func Supervise(ctx context.Context, sv Supervisor) {
	pause := sv.MinPause
	for ctx.Err() == nil && sv.Installed() {
		cmd := sv.Start()
		began := time.Now()
		if err := cmd.Start(); err != nil {
			sv.Logf("start the relay: %v", err)
		} else {
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			exited, err := sv.watch(ctx, cmd, done)
			if !exited || err == nil {
				return
			}
		}
		if time.Since(began) >= sv.Healthy {
			pause = sv.MinPause
		}
		t := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		pause = min(pause*2, sv.MaxPause)
	}
}

func (sv Supervisor) watch(ctx context.Context, cmd *exec.Cmd, done <-chan error) (bool, error) {
	tick := time.NewTicker(sv.Poll)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			sv.Logf("relay exited (%v)", err)
			return true, err
		case <-ctx.Done():
		case <-tick.C:
			if sv.Installed() {
				continue
			}
		}
		sv.Stop()
		select {
		case <-done:
		case <-time.After(service.StopWindow):
			_ = cmd.Process.Kill()
			<-done
		}
		return false, nil
	}
}
