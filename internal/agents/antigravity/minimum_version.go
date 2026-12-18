package antigravity

import (
	"context"
	"slices"
	"strconv"
	"strings"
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
	found, ok := parseVersion(version)
	if !ok {
		return "", false
	}
	need, why := requiredVersion()
	minimum, _ := parseVersion(need)
	if slices.Compare(found, minimum) >= 0 {
		return "", false
	}
	return "Antigravity " + need + " or later is required (found " + version + "): " + why, true
}

func parseVersion(v string) ([]int, bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if i := strings.IndexAny(v, "-+ "); i >= 0 {
		v = v[:i]
	}
	parts := make([]int, 3)
	for i, s := range strings.SplitN(v, ".", 3) {
		n, err := strconv.Atoi(s)
		if err != nil {
			if i == 0 {
				return nil, false
			}
			break
		}
		parts[i] = n
	}
	return parts, true
}
