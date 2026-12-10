package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

func TestNotificationsCommandMutesTheMachine(t *testing.T) {
	useConfigDir(t, t.TempDir())
	if _, err := runTerma(t, "notifications", "off"); err == nil || err.Error() != errTornDown.Error() {
		t.Fatalf("before setup = %v; want %q", err, errTornDown)
	}
	if err := config.MarkStateReady(testApp.stateDir); err != nil {
		t.Fatal(err)
	}
	t.Setenv(notifications.MuteEnv, "")
	if out, err := runTerma(t, "notifications", "off"); err != nil || strings.TrimSpace(out) != "Terma notifications are off. If you ever want them back, type `terma notifications on`." {
		t.Fatalf("off = %q, %v", out, err)
	}
	if !notifications.ReadMute(testApp.stateDir).Active(time.Now().AddDate(1, 0, 0)) {
		t.Error("off did not mute")
	}
	if out, err := runTerma(t, "notifications", "on"); err != nil || strings.TrimSpace(out) != "Terma notifications are on." {
		t.Fatalf("on = %q, %v", out, err)
	}
	if out, err := runTerma(t, "notifications", "mute"); err != nil || !strings.Contains(out, "are off") {
		t.Errorf("mute = %q, %v", out, err)
	}
	if out, err := runTerma(t, "notifications", "stop"); err != nil || !strings.Contains(out, "are off") || !notifications.ReadMute(testApp.stateDir).Active(time.Now()) {
		t.Errorf("stop = %q, %v", out, err)
	}
	if out, err := runTerma(t, "notifications", "snooze", "1h"); err != nil || !strings.Contains(out, "muted until") || !strings.Contains(out, "`terma notifications on`") {
		t.Errorf("snooze 1h = %q, %v", out, err)
	}
	if m := notifications.ReadMute(testApp.stateDir); !m.Active(time.Now().Add(50*time.Minute)) || m.Active(time.Now().Add(70*time.Minute)) {
		t.Errorf("snooze 1h = %+v", m)
	}
	if out, err := runTerma(t, "notifications", "on"); err != nil || strings.TrimSpace(out) != "Terma notifications are on." {
		t.Errorf("on = %q, %v", out, err)
	}
	if out, err := runTerma(t, "notifications", "status"); err != nil || !strings.Contains(out, "type `terma notifications snooze` (until tomorrow) or `terma notifications off`.") {
		t.Errorf("status = %q, %v", out, err)
	}
	for _, bad := range [][]string{{"notifications", "snooze", "2h"}, {"notifications", "pause"}} {
		if _, err := runTerma(t, bad...); err == nil || !strings.Contains(err.Error(), "unknown notifications setting") {
			t.Errorf("%v = %v", bad, err)
		}
	}
	t.Setenv(notifications.MuteEnv, "off")
	if out, err := runTerma(t, "notifications", "status"); err != nil || !strings.Contains(out, notifications.MuteEnv+"=off is set") {
		t.Errorf("status with the env override = %q, %v", out, err)
	}
}
