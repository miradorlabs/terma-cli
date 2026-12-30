package doctor

import (
	"strings"
	"testing"
)

func TestTheResumeCommandNamesTheProfile(t *testing.T) {
	for profile, want := range map[string]string{"work": "--profile work`", "R&D it's": `--profile 'R&D it'\''s'` + "`"} {
		if c := (History{Profile: profile, Stopped: true}).Check(); !strings.HasSuffix(c.Fix, want) {
			t.Errorf("fix = %q, want it to end with %q", c.Fix, want)
		}
	}
}
