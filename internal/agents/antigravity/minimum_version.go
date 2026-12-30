package antigravity

import (
	"context"
	"slices"

	"github.com/miradorlabs/terma-cli/internal/harness"
)

const (
	minimumVersion        = "1.2.4"
	minimumWindowsVersion = "1.5.8"
)

func requiredVersion() (version, why string) {
	if onWindows {
		return minimumWindowsVersion, "an earlier agy on Windows skips a hook command that quotes a path"
	}
	return minimumVersion, "an earlier agy does not run terma's Stop hook"
}

func tooOld(ctx context.Context) (string, bool) {
	version := detect(ctx).Version
	found, ok := harness.ParseVersion(version)
	if !ok {
		return "", false
	}
	need, why := requiredVersion()
	minimum, _ := harness.ParseVersion(need)
	if slices.Compare(found, minimum) >= 0 {
		return "", false
	}
	return "Antigravity " + need + " or later is required (found " + version + "): " + why, true
}
