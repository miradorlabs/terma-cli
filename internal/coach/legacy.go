package coach

import (
	"os"
	"path/filepath"
)

var legacyCoachState = []string{"metrics.jsonl", liveFile, "following"}

func RemoveLegacyCoachState(stateDir string) {
	if stateDir == "" {
		return
	}
	for _, name := range legacyCoachState {
		_ = os.RemoveAll(filepath.Join(stateDir, DirName, name))
	}
}
