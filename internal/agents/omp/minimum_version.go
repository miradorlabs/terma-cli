package omp

import (
	"context"
	"slices"

	"github.com/miradorlabs/terma-cli/internal/harness"
)

const minimumVersion = "18.18.2"

func tooOld(ctx context.Context) (string, bool) {
	version := exporter{}.Detect(ctx).Version
	found, ok := harness.ParseVersion(version)
	if !ok {
		return "", false
	}
	minimum, _ := harness.ParseVersion(minimumVersion)
	if slices.Compare(found, minimum) >= 0 {
		return "", false
	}
	return "OMP " + minimumVersion + " or later is required (found " + version + "): an earlier OMP hands the relay's token to every tool it runs", true
}
