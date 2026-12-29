package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"syscall"
	"time"
)

const (
	runsTimeout = 30 * time.Second
	runsBusy    = 50 * time.Millisecond
)

var errDoesNotRun = errors.New("the downloaded terma does not run on this machine, so this one stays")

func runs(ctx context.Context, path, version string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	home, err := os.MkdirTemp("", "terma-update-check-*")
	if err != nil {
		return interrupted(err)
	}
	defer func() { _ = os.RemoveAll(home) }()
	checkCtx, cancel := context.WithTimeout(ctx, runsTimeout)
	defer cancel()
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + home, "TERMA_NO_UPDATE_CHECK=1"}
	got, err := versionOf(checkCtx, env, path)
	for errors.Is(err, syscall.ETXTBSY) && checkCtx.Err() == nil {
		time.Sleep(runsBusy)
		got, err = versionOf(checkCtx, env, path)
	}
	switch {
	case ctx.Err() != nil:
		return interrupted(ctx.Err())
	case checkCtx.Err() != nil:
		return interrupted(fmt.Errorf("%w (no answer in %s)", errDoesNotRun, runsTimeout))
	case err != nil:
		return fmt.Errorf("%w (%w)", errDoesNotRun, err)
	case got != version:
		return fmt.Errorf("%w (it says it is %s, not %s)", errDoesNotRun, got, version)
	}
	return nil
}
