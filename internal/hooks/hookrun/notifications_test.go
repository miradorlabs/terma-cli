package hookrun

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

func TestNotificationsNeedASignedInRoutedProject(t *testing.T) {
	now := time.Now().UTC()
	for _, c := range []struct {
		name      string
		edit      func(*Env)
		wantTaken bool
	}{
		{"routed", nil, true},
		{"another account", func(e *Env) { e.Account = "2222222222222222" }, false},
		{"server key", func(e *Env) { e.ServerKey = true }, false},
		{"no routing state", func(e *Env) { e.Routing = NewRouting("default", nil) }, false},
		{"expired policy", func(e *Env) { e.Now = now.Add(8 * 24 * time.Hour) }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			root, stateDir := hookruntest.InitRepo(t), t.TempDir()
			st := hookruntest.NotifyingState(t, stateDir, root, now)
			env := Env{StateDir: stateDir, Cwd: root, Account: hookruntest.NotifyAccount, Routing: NewRouting("default", &st), Now: now}
			if c.edit != nil {
				c.edit(&env)
			}
			hookruntest.SeedInbox(t, stateDir, "agent", "sess-1", hookruntest.NotifyAccount, now)
			d, ok := env.TakeNotifications(context.Background(), "agent", "sess-1")
			if ok != c.wantTaken {
				t.Fatalf("taken = %v (%+v), want %v", ok, d, c.wantTaken)
			}
			if !c.wantTaken {
				return
			}
			if d.Context == "" || len(d.IDs) != 2 {
				t.Errorf("delivery = %+v", d)
			}
			if _, again := env.TakeNotifications(context.Background(), "agent", "sess-1"); again {
				t.Error("taken twice")
			}
		})
	}
}

func TestAServerKeyWritesNoSubscription(t *testing.T) {
	now := time.Now().UTC()
	root, stateDir := hookruntest.InitRepo(t), t.TempDir()
	st := hookruntest.NotifyingState(t, stateDir, root, now)
	env := Env{StateDir: stateDir, Cwd: root, Account: hookruntest.NotifyAccount, ServerKey: true, Routing: NewRouting("default", &st), Now: now}
	if _, ok := env.TakeNotifications(context.Background(), "agent", "sess-1"); ok {
		t.Fatal("taken with a server key")
	}
	if _, err := os.Stat(notifications.Dir(stateDir)); !os.IsNotExist(err) {
		t.Fatalf("the hook wrote notification state for a server key: %v", err)
	}
}

func TestSweepKeepsNotificationsTwoDays(t *testing.T) {
	stateDir := t.TempDir()
	dir := notifications.Dir(stateDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for name, age := range map[string]time.Duration{"old.sub.json": 49 * time.Hour, "new.sub.json": 47 * time.Hour, "mute": 30 * 24 * time.Hour, "welcomed": 90 * 24 * time.Hour} {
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
	for _, kept := range []string{"mute", "welcomed"} {
		if _, err := os.Stat(dir + "/" + kept); err != nil {
			t.Errorf("%s was swept: %v", kept, err)
		}
	}
}

func TestTheEnvOverrideDropsWhatArrives(t *testing.T) {
	now := time.Now().UTC()
	root, stateDir := hookruntest.InitRepo(t), t.TempDir()
	st := hookruntest.NotifyingState(t, stateDir, root, now)
	env := Env{StateDir: stateDir, Cwd: root, Account: hookruntest.NotifyAccount, Routing: NewRouting("default", &st), Now: now, Getenv: os.Getenv}
	hookruntest.SeedInbox(t, stateDir, "agent", "sess-1", hookruntest.NotifyAccount, now)
	t.Setenv(notifications.MuteEnv, "off")
	if d, ok := env.TakeNotifications(context.Background(), "agent", "sess-1"); ok {
		t.Fatalf("shown with %s=off: %+v", notifications.MuteEnv, d)
	}
	t.Setenv(notifications.MuteEnv, "")
	if d, ok := env.TakeNotifications(context.Background(), "agent", "sess-1"); ok {
		t.Errorf("a run that arrived under the override came back: %+v", d)
	}
}

func TestThePhraseWorksWithoutARoutedProject(t *testing.T) {
	stateDir := t.TempDir()
	env := Env{StateDir: stateDir, Cwd: t.TempDir(), Routing: NewRouting("", nil), Now: time.Now()}
	msg, ok := env.NotificationCommand("terma off")
	if !ok || msg != "Terma notifications are off. If you ever want them back, type `terma on`." {
		t.Fatalf("NotificationCommand = %q, %v", msg, ok)
	}
	if !notifications.ReadMute(stateDir).Active(time.Now().AddDate(1, 0, 0)) {
		t.Error("the mute was not written")
	}
	if _, ok := env.NotificationCommand("terma off now"); ok {
		t.Error("handled a prompt that is not a command")
	}
}
