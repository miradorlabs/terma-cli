package claude

import (
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

func TestCoachOffSkipsTheHeadlessProbe(t *testing.T) {
	probed := hookruntest.HeadlessProbe(t)
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	setting := "off"
	env := hookrun.Env{StateDir: dir, Now: time.Now(), Getenv: func(k string) string {
		if k == coach.OffEnv {
			return setting
		}
		return ""
	}}
	in := &claudeHookInput{SessionID: "s1"}
	if _, ok := openCoach(env, in); ok || probed() {
		t.Fatalf("coach off: opened %v, probed for a headless parent %v", ok, probed())
	}
	setting = ""
	if _, ok := openCoach(env, in); !ok || !probed() {
		t.Fatalf("coach on: opened %v, probed for a headless parent %v", ok, probed())
	}
}
