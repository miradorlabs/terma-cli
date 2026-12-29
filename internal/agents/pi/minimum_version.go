package pi

import (
	"context"
	"slices"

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
	found, ok := harness.ParseVersion(version)
	if !ok {
		return "", false
	}
	minimum, _ := harness.ParseVersion(minimumVersion)
	if slices.Compare(found, minimum) >= 0 {
		return "", false
	}
	return "Pi " + minimumVersion + " or later is required (found " + version + "): terma's extension records nothing on an earlier Pi. Upgrade Pi (pi update, or npm install -g @earendil-works/pi-coding-agent)", true
}
