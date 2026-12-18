package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

func TestNotificationsCommandOptsTheMachineInAndOut(t *testing.T) {
	useConfigDir(t, t.TempDir())
	if _, err := runTerma(t, "notifications", "off"); err == nil || err.Error() != errTornDown.Error() {
		t.Fatalf("before setup = %v; want %q", err, errTornDown)
	}
	if err := config.MarkStateReady(testApp.stateDir); err != nil {
		t.Fatal(err)
	}
	t.Setenv(notifications.MuteEnv, "")
	const off = "Terma coach is off (experimental). Type `terma notifications on` to turn it on."
	if out, err := runTerma(t, "notifications", "status"); err != nil || strings.TrimSpace(out) != off {
		t.Fatalf("status before opting in = %q, %v", out, err)
	}
	if out, err := runTerma(t, "notifications", "snooze"); err != nil || strings.TrimSpace(out) != off || notifications.Enabled(testApp.stateDir) {
		t.Fatalf("snooze before opting in = %q, %v", out, err)
	}
	if out, err := runTerma(t, "notifications", "on"); err != nil || !strings.HasPrefix(out, "Terma coach is on (experimental)") || !strings.Contains(out, "`terma notifications snooze`") || !notifications.Enabled(testApp.stateDir) {
		t.Fatalf("on = %q, %v", out, err)
	}
	if out, err := runTerma(t, "notifications", "off"); err != nil || strings.TrimSpace(out) != "Terma coach is off. If you ever want it back, type `terma notifications on`." || notifications.Enabled(testApp.stateDir) {
		t.Fatalf("off = %q, %v", out, err)
	}
	for _, alias := range []string{"mute", "stop"} {
		if _, err := runTerma(t, "notifications", "on"); err != nil {
			t.Fatal(err)
		}
		if out, err := runTerma(t, "notifications", alias); err != nil || !strings.Contains(out, "coach is off") || notifications.Enabled(testApp.stateDir) {
			t.Errorf("%s = %q, %v", alias, out, err)
		}
	}
	if _, err := runTerma(t, "notifications", "on"); err != nil {
		t.Fatal(err)
	}
	if out, err := runTerma(t, "notifications", "snooze", "1h"); err != nil || !strings.Contains(out, "paused until") || !strings.Contains(out, "`terma notifications on`") {
		t.Errorf("snooze 1h = %q, %v", out, err)
	}
	if m := notifications.ReadMute(testApp.stateDir); !m.Active(time.Now().Add(50*time.Minute)) || m.Active(time.Now().Add(70*time.Minute)) {
		t.Errorf("snooze 1h = %+v", m)
	}
	if out, err := runTerma(t, "notifications", "on"); err != nil || !strings.HasPrefix(out, "Terma coach is on (experimental)") {
		t.Errorf("on = %q, %v", out, err)
	}
	if out, err := runTerma(t, "notifications", "status"); err != nil || !strings.Contains(out, "type `terma notifications snooze` (until tomorrow), or `terma notifications off` to turn it off.") {
		t.Errorf("status = %q, %v", out, err)
	}
	for _, bad := range [][]string{{"notifications", "snooze", "2h"}, {"notifications", "pause"}} {
		if _, err := runTerma(t, bad...); err == nil || !strings.Contains(err.Error(), "unknown notifications setting") {
			t.Errorf("%v = %v", bad, err)
		}
	}
	t.Setenv(notifications.MuteEnv, "off")
	if out, err := runTerma(t, "notifications", "status"); err != nil || !strings.Contains(out, notifications.MuteEnv+"=off is set") {
		t.Errorf("status with notifications muted = %q, %v", out, err)
	}
	t.Setenv(notifications.MuteEnv, "")
	t.Setenv(notifications.CoachEnv, "off")
	if out, err := runTerma(t, "notifications", "status"); err != nil || !strings.Contains(out, notifications.CoachEnv+"=off is set") {
		t.Errorf("status with the env override = %q, %v", out, err)
	}
}
