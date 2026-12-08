package hookrun

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

func TestSweepKeepsTheShownListOfAnActiveSession(t *testing.T) {
	start := time.Now().UTC().Add(-49 * time.Hour)
	root, stateDir := hookruntest.InitRepo(t), t.TempDir()
	st := hookruntest.NotifyingState(t, stateDir, root, true, start)
	env := Env{StateDir: stateDir, Cwd: root, Account: hookruntest.NotifyAccount, Routing: NewRouting("default", &st), Now: start}
	if _, ok := env.TakeNotifications(context.Background(), "agent", "sess-1", notifications.Both); ok {
		t.Fatal("a fresh session showed notifications")
	}
	shown := filepath.Join(notifications.Dir(stateDir), "agent~sess-1.shown.json")
	if err := os.Chtimes(shown, start, start); err != nil {
		t.Fatal(err)
	}
	now := start.Add(49 * time.Hour)
	env.Now = now
	if _, ok := env.TakeNotifications(context.Background(), "agent", "sess-1", notifications.Both); ok {
		t.Fatal("showed notifications from an empty inbox")
	}
	Sweep(stateDir, now, StateDirs)
	if err := notifications.Deliver(stateDir, notifications.Session{Harness: "agent", ID: "sess-1"},
		notifications.Owner{Account: hookruntest.NotifyAccount, Project: hookruntest.ProjectID},
		[]notifications.Notification{{ID: "run-score", Type: notifications.TypeSessionScore, CreatedAt: now,
			SessionScore: &notifications.Score{Score: 80, DoNext: "Keep going"}}}); err != nil {
		t.Fatal(err)
	}
	if d, ok := env.TakeNotifications(context.Background(), "agent", "sess-1", notifications.Both); !ok || d.Person == "" {
		t.Errorf("a session prompting for over 48h lost its shown list to the sweep: %+v, %v", d, ok)
	}
}
