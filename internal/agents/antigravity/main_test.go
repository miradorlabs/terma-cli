package antigravity

import (
	"fmt"
	"os"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/coach"
)

func TestMain(m *testing.M) {
	os.Exit(runIsolated(m))
}

func runIsolated(m *testing.M) int {
	home, err := os.MkdirTemp("", "terma-antigravity-home")
	if err != nil {
		fmt.Fprintln(os.Stderr, "private home:", err)
		return 1
	}
	defer func() { _ = os.RemoveAll(home) }()
	for _, k := range []string{"HOME", "USERPROFILE"} {
		_ = os.Setenv(k, home)
	}
	_ = os.Unsetenv("T3CODE_HOME")
	_ = os.Setenv(coach.OffEnv, "off")
	versionAncestors = func() []int { return nil }
	onWindows = false
	return m.Run()
}
