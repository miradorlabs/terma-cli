package coach

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	firstAccount  = "0123456789abcdef"
	secondAccount = "fedcba9876543210"
)

func guideEnvelope(account string, body []byte) Envelope {
	return Envelope{Account: account, GuideID: DefaultID, Version: 4, FormatMajor: FormatMajor, Body: string(body)}
}

func publishGuide(t *testing.T, dir string, e Envelope) {
	t.Helper()
	if err := Publish(dir, e, nil); err != nil {
		t.Fatal(err)
	}
}

func TestLoadFindsNoGuideUntilOneIsDownloaded(t *testing.T) {
	for _, dir := range []string{"", t.TempDir()} {
		if d := Load(dir, firstAccount); d.Loaded() {
			t.Fatalf("guide in %q: %s v%d", dir, d.Source, d.Version)
		}
	}
}

func TestLoadSelectsOverrideThenAccountGuide(t *testing.T) {
	dir := t.TempDir()
	publishGuide(t, dir, guideEnvelope(firstAccount, liveDoc(t, "4", "SERVER")))
	for _, account := range []string{"", secondAccount} {
		if d := Load(dir, account); d.Loaded() {
			t.Fatalf("account %q got %s", account, d.Source)
		}
	}
	if d := Load(dir, firstAccount); d.Source != SourceServer || d.Version != 4 || !strings.Contains(d.text(), "SERVER") {
		t.Fatalf("guide = %s v%d", d.Source, d.Version)
	}
	path := filepath.Join(t.TempDir(), "coach.md")
	if err := os.WriteFile(path, liveDoc(t, "5", "OVERRIDE"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := UseGuide(dir, path); err != nil {
		t.Fatal(err)
	}
	if d := Load(dir, firstAccount); d.Source != SourceOverride || d.Version != 5 {
		t.Fatalf("guide = %s v%d", d.Source, d.Version)
	}
	if err := ResetGuide(dir); err != nil {
		t.Fatal(err)
	}
	if d := Load(dir, firstAccount); d.Source != SourceServer {
		t.Fatalf("reset selected %s", d.Source)
	}
}

func TestLoadRejectsInvalidServerEnvelope(t *testing.T) {
	for name, change := range map[string]func(*Envelope){
		"account":     func(e *Envelope) { e.Account = secondAccount },
		"format":      func(e *Envelope) { e.FormatMajor++ },
		"checksum":    func(e *Envelope) { e.Body += "\n" },
		"unparseable": func(e *Envelope) { e.Body = "broken"; e.SHA256 = sumOf(e.Body) },
		"guide ID":    func(e *Envelope) { e.GuideID = "wrong" },
		"version":     func(e *Envelope) { e.Version++ },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			publishGuide(t, dir, guideEnvelope(firstAccount, liveDoc(t, "4", "SERVER")))
			e, _, ok := ReadEnvelope(dir, firstAccount)
			if !ok {
				t.Fatal("valid envelope missing")
			}
			change(&e)
			data, err := json.Marshal(e)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(ServerPath(dir, firstAccount), data, 0o600); err != nil {
				t.Fatal(err)
			}
			s := openSession(t, dir)
			s.Account = firstAccount
			if out := start(s) + take(s); out != "" {
				t.Fatalf("delivered an invalid guide: %q", out)
			}
			if d := Load(dir, firstAccount); d.Loaded() {
				t.Fatalf("used invalid guide: %s v%d", d.Source, d.Version)
			}
		})
	}
}

func TestPublishRefusesASupersededAccount(t *testing.T) {
	dir := t.TempDir()
	err := Publish(dir, guideEnvelope(firstAccount, liveDoc(t, "4", "SERVER")), func() bool { return false })
	if !errors.Is(err, ErrSuperseded) {
		t.Fatalf("publish: %v", err)
	}
	if _, err := os.Stat(ServerPath(dir, firstAccount)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected envelope: %v", err)
	}
}

func TestWipeServerKeepsOnlyTheSpecifiedAccount(t *testing.T) {
	dir := t.TempDir()
	for _, account := range []string{firstAccount, secondAccount} {
		publishGuide(t, dir, guideEnvelope(account, liveDoc(t, "4", "SERVER")))
	}
	server := filepath.Dir(ServerPath(dir, firstAccount))
	other := filepath.Join(server, "other.txt")
	subdir := filepath.Join(server, "directory.json")
	if err := os.WriteFile(other, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(subdir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := WipeServer(dir, firstAccount); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := ReadEnvelope(dir, firstAccount); !ok {
		t.Fatal("removed the current account's guide")
	}
	if _, err := os.Stat(ServerPath(dir, secondAccount)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("other account: %v", err)
	}
	if err := WipeServer(dir, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ServerPath(dir, firstAccount)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("current account: %v", err)
	}
	for _, path := range []string{other, subdir} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("expected to keep %s: %v", path, err)
		}
	}
	t.Run("symlinks", func(t *testing.T) {
		link := filepath.Join(server, "link.json")
		if err := os.Symlink(other, link); err != nil {
			t.Skip("symlinks unavailable")
		}
		if err := WipeServer(dir, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(link); err != nil {
			t.Errorf("removed symlink: %v", err)
		}
		publishGuide(t, dir, guideEnvelope(firstAccount, liveDoc(t, "4", "SERVER")))
		linkedDir := t.TempDir()
		if err := os.Mkdir(filepath.Join(linkedDir, DirName), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(server, filepath.Join(linkedDir, DirName, serverDir)); err != nil {
			t.Fatal(err)
		}
		if err := WipeServer(linkedDir, ""); err == nil {
			t.Error("accepted symlinked server directory")
		}
		if _, _, ok := ReadEnvelope(dir, firstAccount); !ok {
			t.Fatal("removed a guide through a symlinked directory")
		}
	})
}

func serverSession(t *testing.T) Session {
	t.Helper()
	s := openSession(t, t.TempDir())
	s.Account = firstAccount
	return s
}

func TestAGuideArrivingMidSessionIsDeliveredOnTheNextTake(t *testing.T) {
	s := serverSession(t)
	if out := start(s) + take(s); out != "" {
		t.Fatalf("delivered %q with no guide downloaded", out)
	}
	if g, ok := SessionGuide(s.StateDir, s.Lane, s.ID, s.Now); ok {
		t.Fatalf("stamped %+v with no guide downloaded", g)
	}
	publishGuide(t, s.StateDir, guideEnvelope(firstAccount, liveDoc(t, "4", "SERVER")))
	if out := take(s); !strings.HasPrefix(out, "SERVER") {
		t.Fatalf("take after the download = %q", out)
	}
	if g, _ := SessionGuide(s.StateDir, s.Lane, s.ID, s.Now); g != (Guide{ID: DefaultID, Version: 4, Source: SourceServer, Since: s.Now.UTC()}) {
		t.Fatalf("guide = %+v", g)
	}
	if out := take(s); out != "" {
		t.Fatalf("second take = %q", out)
	}
}

func TestAnAccountWithoutAGuideGetsNothingAfterASwitch(t *testing.T) {
	s := serverSession(t)
	publishGuide(t, s.StateDir, guideEnvelope(firstAccount, liveDoc(t, "4", "SERVER")))
	start(s)
	next := s
	next.Account, next.Lane, next.Now = secondAccount, secondAccount, s.Now.Add(time.Minute)
	if out := start(next) + take(next); out != "" {
		t.Fatalf("the next account was given %q", out)
	}
	if g, ok := SessionGuide(s.StateDir, next.Lane, s.ID, next.Now); ok {
		t.Fatalf("the next account is stamped %+v", g)
	}
	publishGuide(t, s.StateDir, guideEnvelope(secondAccount, liveDoc(t, "4", "SECOND")))
	if out := take(next); !strings.HasPrefix(out, replacesLine+"\n\nSECOND") {
		t.Fatalf("the next account's own guide = %q", out)
	}
	if g, ok := SessionGuide(s.StateDir, s.Lane, s.ID, s.Now); !ok || g.Version != 4 {
		t.Fatalf("a record made before the switch = %+v, %v", g, ok)
	}
}

func TestWipingTheServerGuideLeavesNothingToDeliver(t *testing.T) {
	s := serverSession(t)
	publishGuide(t, s.StateDir, guideEnvelope(firstAccount, liveDoc(t, "4", "SERVER")))
	if err := WipeServer(s.StateDir, ""); err != nil {
		t.Fatal(err)
	}
	if out := start(s); out != "" {
		t.Fatalf("after wipe: %q", out)
	}
	if g, ok := SessionGuide(s.StateDir, s.Lane, s.ID, s.Now); ok {
		t.Fatalf("guide after wipe = %+v", g)
	}
}

func TestIdenticalServerCopyDoesNotReinject(t *testing.T) {
	s := serverSession(t)
	installGuide(t, s.StateDir)
	start(s)
	e := guideEnvelope(firstAccount, guideData(t))
	e.Version = testGuide(t).Version
	publishGuide(t, s.StateDir, e)
	if err := ResetGuide(s.StateDir); err != nil {
		t.Fatal(err)
	}
	if d := Load(s.StateDir, firstAccount); d.Source != SourceServer {
		t.Fatal("server copy missing")
	}
	if out := take(s); out != "" {
		t.Fatalf("identical copy: %q", out)
	}
}
