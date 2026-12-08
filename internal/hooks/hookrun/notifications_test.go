package hookrun

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

func TestNotificationsFollowTheProjectFlag(t *testing.T) {
	now := time.Now().UTC()
	for _, c := range []struct {
		name      string
		notify    bool
		edit      func(*Env)
		wantTaken bool
	}{
		{"flag on", true, nil, true},
		{"flag off", false, nil, false},
		{"another account", true, func(e *Env) { e.Account = "2222222222222222" }, false},
		{"server key", true, func(e *Env) { e.ServerKey = true }, false},
		{"no routing state", true, func(e *Env) { e.Routing = NewRouting("default", nil) }, false},
		{"expired policy", true, func(e *Env) { e.Now = now.Add(8 * 24 * time.Hour) }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			root, stateDir := hookruntest.InitRepo(t), t.TempDir()
			st := hookruntest.NotifyingState(t, stateDir, root, c.notify, now)
			env := Env{StateDir: stateDir, Cwd: root, Account: hookruntest.NotifyAccount, Routing: NewRouting("default", &st), Now: now}
			if c.edit != nil {
				c.edit(&env)
			}
			hookruntest.SeedInbox(t, stateDir, "agent", "sess-1", hookruntest.NotifyAccount, now)
			d, ok := env.TakeNotifications(context.Background(), "agent", "sess-1", notifications.Both)
			if ok != c.wantTaken {
				t.Fatalf("taken = %v (%+v), want %v", ok, d, c.wantTaken)
			}
			if !c.wantTaken {
				return
			}
			if d.Model == "" || d.Person == "" {
				t.Errorf("delivery = %+v", d)
			}
			if _, again := env.TakeNotifications(context.Background(), "agent", "sess-1", notifications.Both); again {
				t.Error("taken twice")
			}
		})
	}
}

func TestNotificationsOffWritesNoSubscription(t *testing.T) {
	now := time.Now().UTC()
	root, stateDir := hookruntest.InitRepo(t), t.TempDir()
	st := hookruntest.NotifyingState(t, stateDir, root, false, now)
	env := Env{StateDir: stateDir, Cwd: root, Account: hookruntest.NotifyAccount, Routing: NewRouting("default", &st), Now: now}
	if _, ok := env.TakeNotifications(context.Background(), "agent", "sess-1", notifications.Both); ok {
		t.Fatal("taken with the flag off")
	}
	if _, err := os.Stat(notifications.Dir(stateDir)); !os.IsNotExist(err) {
		t.Fatalf("the hook wrote notification state with the flag off: %v", err)
	}
}

func TestSweepKeepsNotificationsTwoDays(t *testing.T) {
	stateDir := t.TempDir()
	dir := notifications.Dir(stateDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for name, age := range map[string]time.Duration{"old.sub.json": 49 * time.Hour, "new.sub.json": 47 * time.Hour} {
		path := dir + "/" + name
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	Sweep(stateDir, now, StateDirs)
	if _, err := os.Stat(dir + "/old.sub.json"); !os.IsNotExist(err) {
		t.Errorf("a 49h-old file survived: %v", err)
	}
	if _, err := os.Stat(dir + "/new.sub.json"); err != nil {
		t.Errorf("a 47h-old file was swept: %v", err)
	}
}
