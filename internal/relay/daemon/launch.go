package daemon

import (
	"fmt"

	"github.com/miradorlabs/terma-cli/internal/semconv"
)

type Launch string

const (
	LaunchService Launch = semconv.TermaRelayLaunchService
	LaunchHook    Launch = semconv.TermaRelayLaunchHook
	LaunchManual  Launch = semconv.TermaRelayLaunchManual
)

func (l Launch) String() string { return string(l) }

func (l *Launch) Set(v string) error {
	switch Launch(v) {
	case LaunchHook, LaunchManual:
		*l = Launch(v)
		return nil
	}
	return fmt.Errorf("want hook or manual, not %q", v)
}

func (l Launch) Type() string { return "launch" }
