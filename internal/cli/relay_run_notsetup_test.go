package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
)

func TestRelayServiceNotSetUpExitsNonZeroAfterItsHold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		app := &App{stateDir: t.TempDir(), version: "0.4.0"}
		var log bytes.Buffer
		began := time.Now()
		err := app.serviceNotSetUp(context.Background(), &log)
		if code, _ := exitCodeOf(err); code != ExitNotSetUp {
			t.Fatalf("serviceNotSetUp = %v; want exit %d", err, ExitNotSetUp)
		}
		if waited := time.Since(began); waited < notSetUpHold {
			t.Fatalf("exited after %v; want it to hold %v so the service manager does not restart it in a loop", waited, notSetUpHold)
		}
		if got := log.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "state not migrated") || !strings.Contains(got, "run `terma setup`") {
			t.Fatalf("log = %q; want one line saying the state is not migrated and to run `terma setup`", got)
		}
	})
}

func TestRelayServiceNotSetUpRestartsOnceSetUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		app := &App{stateDir: t.TempDir(), version: "0.4.0"}
		go func() {
			time.Sleep(time.Minute)
			_ = config.MarkStateReady(app.stateDir)
		}()
		began := time.Now()
		err := app.serviceNotSetUp(context.Background(), &bytes.Buffer{})
		if code, _ := exitCodeOf(err); code != ExitRestart {
			t.Fatalf("serviceNotSetUp = %v; want exit %d once `terma setup` wrote the format marker", err, ExitRestart)
		}
		if waited := time.Since(began); waited > time.Minute+2*notSetUpPoll {
			t.Fatalf("exited %v after setup; want within a poll", waited-time.Minute)
		}
	})
}
