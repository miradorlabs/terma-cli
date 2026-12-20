package hookrun

import (
	"context"
	"os"
	"strings"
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
		{"server notes disabled", func(*Env) {}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			root, stateDir := hookruntest.InitRepo(t), t.TempDir()
			st := hookruntest.NotifyingState(t, stateDir, root, now)
			env := Env{StateDir: stateDir, Cwd: root, Account: hookruntest.NotifyAccount, Routing: NewRouting("default", &st), Now: now}
			if c.edit != nil {
				c.edit(&env)
			}
			hookruntest.SeedInbox(t, stateDir, "agent", "sess-1", hookruntest.NotifyAccount, now)
			if c.name == "server notes disabled" {
				notifications.ServerNotes = false
			}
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
	if subs := notifications.Subscriptions(stateDir, now, time.Hour); len(subs) != 0 {
		t.Fatalf("the hook wrote a subscription for a server key: %+v", subs)
	}
}

func TestSweepKeepsNotificationsTwoDays(t *testing.T) {
	stateDir := t.TempDir()
	dir := notifications.Dir(stateDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for name, age := range map[string]time.Duration{"old.sub.json": 49 * time.Hour, "new.sub.json": 47 * time.Hour, "mute": 30 * 24 * time.Hour, "welcomed": 90 * 24 * time.Hour, "enabled": 90 * 24 * time.Hour} {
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
	for _, kept := range []string{"mute", "welcomed", "enabled"} {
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
	msg, ok := env.NotificationCommand("terma coach on")
	if !ok || !strings.HasPrefix(msg, "Terma coach is on (experimental)") || !notifications.Enabled(stateDir) {
		t.Fatalf("on = %q, %v; enabled %v", msg, ok, notifications.Enabled(stateDir))
	}
	msg, ok = env.NotificationCommand("terma coach off")
	if !ok || msg != "Terma coach is off. Type `terma coach on` to turn it back on." || notifications.Enabled(stateDir) {
		t.Fatalf("off = %q, %v; enabled %v", msg, ok, notifications.Enabled(stateDir))
	}
	for _, p := range []string{"terma coach off now", "terminal on", "terminal off"} {
		if _, ok := env.NotificationCommand(p); ok {
			t.Errorf("handled %q, which is not a command", p)
		}
	}
	if notifications.Enabled(stateDir) {
		t.Error("terminal on opted the machine in")
	}
}
