package coach

import (
	"os"
	"path/filepath"
)

const legacyMetricsFile = "metrics.jsonl"

func RemoveLegacyMetrics(stateDir string) {
	if stateDir != "" {
		_ = os.Remove(filepath.Join(stateDir, DirName, legacyMetricsFile))
	}
}
