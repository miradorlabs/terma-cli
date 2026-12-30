package doctor

import (
	"runtime"
	"strings"
	"testing"
)

func TestTheResumeCommandNamesTheProfile(t *testing.T) {
	odd := `'R&D it'\''s'`
	if runtime.GOOS == "windows" {
		odd = "'R&D it''s'"
	}
	for profile, want := range map[string]string{"work": "--profile work`", "R&D it's": "--profile " + odd + "`"} {
		if c := (History{Profile: profile, Stopped: true}).Check(); !strings.HasSuffix(c.Fix, want) {
			t.Errorf("fix = %q, want it to end with %q", c.Fix, want)
		}
	}
}
