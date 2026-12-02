package antigravity

import (
	"context"
	"slices"
	"strconv"
	"strings"
)

const minimumVersion = "1.2.4"

func tooOld(ctx context.Context) (string, bool) {
	version := detect(ctx).Version
	found, ok := parseVersion(version)
	if !ok {
		return "", false
	}
	minimum, _ := parseVersion(minimumVersion)
	if slices.Compare(found, minimum) >= 0 {
		return "", false
	}
	return "Antigravity " + minimumVersion + " or later is required (found " + version + "): an earlier agy does not run terma's Stop hook", true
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
