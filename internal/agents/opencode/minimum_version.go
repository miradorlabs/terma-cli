package opencode

import (
	"context"
	"slices"
	"strconv"

	"github.com/miradorlabs/terma-cli/internal/harness"
)

var minimumVersions = map[int]string{
	1: "1.16.0",
	2: "2.0.0",
}

func tooOld(ctx context.Context) (string, bool) {
	return tooOldVersion(exporter{}.Detect(ctx).Version)
}

func tooOldVersion(version string) (string, bool) {
	found, ok := harness.ParseVersion(version)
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
	minimum, _ := harness.ParseVersion(minimumVersion)
	if slices.Compare(found, minimum) >= 0 {
		return "", false
	}
	return displayName + " " + minimumVersion + " or later is required (found " + version + "): terma's plugin exports nothing from an earlier " + strconv.Itoa(found[0]) + ".x", true
}
