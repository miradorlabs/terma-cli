package opencode

import (
	"context"
	"slices"
	"strconv"
	"strings"
)

var minimumVersions = map[int]string{
	1: "1.16.0",
	2: "2.0.0",
}

func tooOld(ctx context.Context) (string, bool) {
	return tooOldVersion(exporter{}.Detect(ctx).Version)
}

func tooOldVersion(version string) (string, bool) {
	found, ok := parseVersion(version)
	if !ok {
		return "", false
	}
	minimumVersion, listed := minimumVersions[found[0]]
	if !listed {
		if found[0] >= 1 {
			return "", false
		}
		minimumVersion = minimumVersions[1]
	}
	minimum, _ := parseVersion(minimumVersion)
	if slices.Compare(found, minimum) >= 0 {
		return "", false
	}
	return displayName + " " + minimumVersion + " or later is required (found " + version + "): terma's plugin exports nothing from an earlier " + strconv.Itoa(found[0]) + ".x", true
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
