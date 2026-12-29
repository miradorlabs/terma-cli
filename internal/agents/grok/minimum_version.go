package grok

import (
	"context"
	"slices"

	"github.com/miradorlabs/terma-cli/internal/harness"
)

const minimumVersion = "1.0.92"

func tooOld(ctx context.Context) (string, bool) {
	return tooOldVersion(exporter{}.Detect(ctx).Version)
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
	return "Grok Build " + minimumVersion + " or later is required (found " + version + "): terma reads the hooks and the export of " + minimumVersion + " and later", true
}
