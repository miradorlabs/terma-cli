package pi

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/harness"
)

const minimumVersion = "1.5.0"

func detect(ctx context.Context) harness.Detection {
	return harness.DetectBinary(ctx, "pi", harness.SemverRE)
}

func tooOld(ctx context.Context) (string, bool) {
	return tooOldVersion(detect(ctx).Version)
}

func tooOldVersion(version string) (string, bool) {
	found, ok := parseVersion(version)
	if !ok {
		return "", false
	}
	minimum, _ := parseVersion(minimumVersion)
	if slices.Compare(found, minimum) >= 0 {
		return "", false
	}
	return "Pi " + minimumVersion + " or later is required (found " + version + "): terma's extension records nothing on an earlier Pi. Upgrade Pi (pi update, or npm install -g @earendil-works/pi-coding-agent)", true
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
