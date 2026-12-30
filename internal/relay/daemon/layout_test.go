package daemon

import (
	"os"
	"testing"
)

// Teardown asks this of a folder that may not be terma's.
func TestRunningCreatesNothing(t *testing.T) {
	dir := t.TempDir()
	if Running(dir) {
		t.Error("a relay runs in an empty folder")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("looking left %v, %v", entries, err)
	}
}
