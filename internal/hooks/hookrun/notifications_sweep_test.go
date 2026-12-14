package hookrun

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

func TestSweepKeepsTheShownListOfAnActiveSession(t *testing.T) {
	start := time.Now().UTC().Add(-49 * time.Hour)
	root, stateDir := hookruntest.InitRepo(t), t.TempDir()
	st := hookruntest.NotifyingState(t, stateDir, root, start)
	env := Env{StateDir: stateDir, Cwd: root, Account: hookruntest.NotifyAccount, Routing: NewRouting("default", &st), Now: start}
	if _, ok := env.TakeNotifications(context.Background(), "agent", "sess-1"); ok {
		t.Fatal("a fresh session showed notifications")
	}
	shown, err := filepath.Glob(filepath.Join(notifications.Dir(stateDir), "agent~sess-1~*.shown.json"))
	if err != nil || len(shown) != 1 {
		t.Fatalf("shown files = %v, %v", shown, err)
	}
	if err := os.Chtimes(shown[0], start, start); err != nil {
		t.Fatal(err)
	}
	now := start.Add(49 * time.Hour)
	env.Now = now
	if _, ok := env.TakeNotifications(context.Background(), "agent", "sess-1"); ok {
		t.Fatal("showed notifications from an empty inbox")
	}
	Sweep(stateDir, now, StateDirs)
	if err := notifications.Deliver(stateDir, notifications.Session{Harness: "agent", ID: "sess-1"},
		notifications.Owner{Account: hookruntest.NotifyAccount, Project: hookruntest.ProjectID},
		[]notifications.Notification{{ID: "run-score", Type: notifications.TypeSessionScore, CreatedAt: now,
			SessionScore: &notifications.Score{Score: 80, DoNext: "Keep going"}}}); err != nil {
		t.Fatal(err)
	}
	if d, ok := env.TakeNotifications(context.Background(), "agent", "sess-1"); !ok || !strings.Contains(d.Context, "Session score 80") {
		t.Errorf("a session prompting for over 48h lost its shown list to the sweep: %+v, %v", d, ok)
	}
	Sweep(stateDir, now.Add(49*time.Hour), StateDirs)
	if _, err := os.Stat(shown[0]); !os.IsNotExist(err) {
		t.Errorf("an idle session retained its shown list: %v", err)
	}
}
