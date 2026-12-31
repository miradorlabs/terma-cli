package doctor

import (
	"runtime"
	"strings"
	"testing"
)

func TestTheResumeCommandNamesTheProfile(t *testing.T) {
	odd, curly := `'R&D it'\''s'`, "'O’Brien'"
	if runtime.GOOS == "windows" {
		odd, curly = "'R&D it''s'", "'O’’Brien'"
	}
	for profile, want := range map[string]string{"work": "--profile work`", "R&D it's": "--profile " + odd + "`", "O’Brien": "--profile " + curly + "`"} {
		if c := (History{Profile: profile, Stopped: true}).Check(); !strings.HasSuffix(c.Fix, want) {
			t.Errorf("fix = %q, want it to end with %q", c.Fix, want)
		}
	}
}
