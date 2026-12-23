package coach

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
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

func TestLoadFallsBackToTheEmbeddedGuide(t *testing.T) {
	if d := Load("", firstAccount); d.Loaded() {
		t.Fatalf("guide with no state dir: %s v%d", d.Source, d.Version)
	}
	if d := Load(t.TempDir(), firstAccount); d.Source != SourceEmbedded || d.Version != 10 {
		t.Fatalf("guide = %s v%d", d.Source, d.Version)
	}
}

func TestLoadSelectsOverrideThenAccountGuide(t *testing.T) {
	dir := t.TempDir()
	publishGuide(t, dir, guideEnvelope(firstAccount, liveDoc(t, "4", "SERVER")))
	for _, account := range []string{"", secondAccount} {
		if d := Load(dir, account); d.Source != SourceEmbedded {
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
		"unparseable": func(e *Envelope) { e.Body = "broken"; e.SHA256 = bodySum(e.Body) },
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
			if d := Load(dir, firstAccount); d.Source != SourceEmbedded {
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

func TestSessionUsesTheEmbeddedGuideUntilAServerGuideArrives(t *testing.T) {
	s := serverSession(t)
	if out := s.Start(prof); !strings.Contains(out, coreOpening) {
		t.Fatalf("start without a server guide: %q", out)
	}
	if g, _ := SessionGuide(s.StateDir, s.Lane, s.ID); g.Source != SourceEmbedded || g.Version != 10 {
		t.Fatalf("guide = %+v", g)
	}
	publishGuide(t, s.StateDir, guideEnvelope(firstAccount, liveDoc(t, "4", "SERVER")))
	if out := s.Take(prof); out != "" {
		t.Fatalf("a server guide arriving resent the core: %q", out)
	}
	s.Compacted()
	if out := s.Take(prof); !strings.Contains(out, "SERVER") {
		t.Fatalf("after compaction: %q", out)
	}
	if g, _ := SessionGuide(s.StateDir, s.Lane, s.ID); g != (Guide{ID: DefaultID, Version: 4, Source: SourceServer}) {
		t.Fatalf("guide = %+v", g)
	}
}

func TestWipingTheServerGuideFallsBackToTheEmbeddedGuide(t *testing.T) {
	s := serverSession(t)
	publishGuide(t, s.StateDir, guideEnvelope(firstAccount, liveDoc(t, "4", "SERVER")))
	s.Start(prof)
	if err := WipeServer(s.StateDir, ""); err != nil {
		t.Fatal(err)
	}
	if out := s.Start(prof); !strings.Contains(out, coreOpening) {
		t.Fatalf("after wipe: %q", out)
	}
	if g, _ := SessionGuide(s.StateDir, s.Lane, s.ID); g.Source != SourceEmbedded {
		t.Fatalf("guide after wipe = %+v", g)
	}
}

func TestIdenticalServerCopyDoesNotReinject(t *testing.T) {
	s := serverSession(t)
	installGuide(t, s.StateDir)
	s.Start(prof)
	e := guideEnvelope(firstAccount, guideData(t))
	e.Version = testGuide(t).Version
	publishGuide(t, s.StateDir, e)
	if err := ResetGuide(s.StateDir); err != nil {
		t.Fatal(err)
	}
	if d := Load(s.StateDir, firstAccount); d.Source != SourceServer {
		t.Fatal("server copy missing")
	}
	if out := s.Take(prof); out != "" {
		t.Fatalf("identical copy: %q", out)
	}
}
