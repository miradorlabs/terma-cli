package globalmode

import (
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/coach"
)

func TestSetupWritesTheCoachGuideOnce(t *testing.T) {
	m := Machine{StateDir: t.TempDir()}
	var said []string
	m.syncCoach(func(s string) { said = append(said, s) }, func(s string) { t.Errorf("then(%q)", s) })
	if len(said) != 1 || !strings.Contains(said[0], "coach guide written") {
		t.Fatalf("said = %q", said)
	}
	if coach.Load(m.StateDir).Version != coach.Embedded().Version {
		t.Fatal("guide not readable")
	}
	said = nil
	m.syncCoach(func(s string) { said = append(said, s) }, func(s string) { t.Errorf("then(%q)", s) })
	if len(said) != 0 {
		t.Fatalf("rewrote an up-to-date guide: %q", said)
	}
}
