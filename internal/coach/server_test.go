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

func TestLoadSelectsOverrideThenAccountGuideThenEmbedded(t *testing.T) {
	noFollows(t)
	dir := t.TempDir()
	publishGuide(t, dir, guideEnvelope(firstAccount, liveDoc("4", "SERVER")))
	for _, account := range []string{"", secondAccount} {
		if d := Load(dir, account); d.Source != SourceEmbedded || d.key() != Embedded().key() {
			t.Fatalf("account %q got %s", account, d.Source)
		}
	}
	if d := Load(dir, firstAccount); d.Source != SourceServer || d.Version != 4 || !strings.Contains(d.Section(SectionCore), "SERVER") {
		t.Fatalf("guide = %s v%d", d.Source, d.Version)
	}
	path := filepath.Join(t.TempDir(), "coach.md")
	if err := os.WriteFile(path, liveDoc("5", "OVERRIDE"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := UsePack(dir, path); err != nil {
		t.Fatal(err)
	}
	if d := Load(dir, firstAccount); d.Source != SourceOverride || d.Version != 5 {
		t.Fatalf("guide = %s v%d", d.Source, d.Version)
	}
	if err := ResetPack(dir); err != nil {
		t.Fatal(err)
	}
	if d := Load(dir, firstAccount); d.Source != SourceServer {
		t.Fatalf("reset selected %s", d.Source)
	}
}

func TestLoadFallsBackWhenTheServerEnvelopeIsInvalid(t *testing.T) {
	for name, change := range map[string]func(*Envelope){
		"account":     func(e *Envelope) { e.Account = secondAccount },
		"format":      func(e *Envelope) { e.FormatMajor++ },
		"checksum":    func(e *Envelope) { e.Body += "\n" },
		"unparseable": func(e *Envelope) { e.Body = "broken"; e.SHA256 = bodySum(e.Body) },
		"guide ID":    func(e *Envelope) { e.GuideID = "wrong" },
		"version":     func(e *Envelope) { e.Version++ },
	} {
		t.Run(name, func(t *testing.T) {
			noFollows(t)
			dir := t.TempDir()
			publishGuide(t, dir, guideEnvelope(firstAccount, liveDoc("4", "SERVER")))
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
			if d := Load(dir, firstAccount); d.Source != SourceEmbedded || d.key() != Embedded().key() {
				t.Fatalf("used invalid guide: %s v%d", d.Source, d.Version)
			}
		})
	}
}

func TestPublishRefusesASupersededAccount(t *testing.T) {
	dir := t.TempDir()
	err := Publish(dir, guideEnvelope(firstAccount, liveDoc("4", "SERVER")), func() bool { return false })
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
		publishGuide(t, dir, guideEnvelope(account, liveDoc("4", "SERVER")))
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
		publishGuide(t, dir, guideEnvelope(firstAccount, liveDoc("4", "SERVER")))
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
	s := open(t, t.TempDir())
	s.Account = firstAccount
	return s
}

func TestLegacySessionResendsCoreAndCheckIns(t *testing.T) {
	noFollows(t)
	s := serverSession(t)
	publishGuide(t, s.StateDir, guideEnvelope(firstAccount, liveDoc("4", "SERVER")))
	if err := os.MkdirAll(filepath.Dir(s.path()), 0o700); err != nil {
		t.Fatal(err)
	}
	legacy := `{"version":3,"pack":"default","sections":{"check-ins":true}}`
	if err := os.WriteFile(s.path(), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	d := s.load()
	if out := s.Take(prof); out != render(d, prof, SectionCore, "") {
		t.Fatalf("first core resend: %q", out)
	}
	for _, f := range []string{"/a.go", "/b.go", "/c.go"} {
		s.Observe(Call{Tool: "Edit", Shape: f, Input: f, Edit: true})
	}
	if out := s.Take(prof); !strings.Contains(out, render(d, prof, SectionCheckIns, "")) {
		t.Fatal("check-ins missing after legacy core resend")
	}
}

func TestServerRevisionResendsCoreAndSectionsOnce(t *testing.T) {
	s := serverSession(t)
	publishGuide(t, s.StateDir, guideEnvelope(firstAccount, liveDoc("4", "FIRST")))
	if out := s.Start(prof); !strings.Contains(out, "FIRST") || strings.Contains(out, "updated to") {
		t.Fatalf("start: %q", out)
	}
	repeat := func(prompt string) string {
		s.Prompt(prof, prompt)
		return s.Prompt(prof, prompt)
	}
	section := render(Embedded(), prof, SectionLoops, "")
	if out := repeat("first repeated prompt"); !strings.Contains(out, section) {
		t.Fatalf("first section missing: %q", out)
	}
	publishGuide(t, s.StateDir, guideEnvelope(firstAccount, liveDoc("4", "SECOND")))
	if out := s.Take(prof); !strings.HasPrefix(out, "Terma coach updated to v4.\n") || !strings.Contains(out, "SECOND") {
		t.Fatalf("revision: %q", out)
	}
	if out := s.Take(prof); out != "" {
		t.Fatalf("repeated update: %q", out)
	}
	if out := repeat("second repeated prompt"); !strings.Contains(out, section) {
		t.Fatalf("section not reset: %q", out)
	}
	next := guideEnvelope(firstAccount, liveDoc("5", "THIRD"))
	next.Version = 5
	publishGuide(t, s.StateDir, next)
	if out := s.Prompt(prof, "next"); !strings.HasPrefix(out, "Terma coach updated to v5.\n") || !strings.Contains(out, "THIRD") {
		t.Fatalf("new version: %q", out)
	}
	if out := s.Prompt(prof, "more"); out != "" {
		t.Fatalf("repeated update: %q", out)
	}
}

func TestServerFallbackResendsCoreSilently(t *testing.T) {
	noFollows(t)
	s := serverSession(t)
	publishGuide(t, s.StateDir, guideEnvelope(firstAccount, liveDoc("4", "SERVER")))
	s.Start(prof)
	if err := WipeServer(s.StateDir, ""); err != nil {
		t.Fatal(err)
	}
	if out := s.Take(prof); out != render(Embedded(), prof, SectionCore, "") {
		t.Fatalf("fallback: %q", out)
	}
	if out := s.Take(prof); out != "" {
		t.Fatalf("repeated fallback: %q", out)
	}
}

func TestIdenticalServerCopyDoesNotReinject(t *testing.T) {
	s := serverSession(t)
	s.Start(prof)
	e := guideEnvelope(firstAccount, embedded)
	e.Version = Embedded().Version
	publishGuide(t, s.StateDir, e)
	if d := Load(s.StateDir, firstAccount); d.Source != SourceServer {
		t.Fatal("server copy missing")
	}
	if out := s.Take(prof); out != "" {
		t.Fatalf("identical copy: %q", out)
	}
}

func TestInjectAndNudgeRecordTheirGuideSource(t *testing.T) {
	s := serverSession(t)
	publishGuide(t, s.StateDir, guideEnvelope(firstAccount, liveDoc("4", "SERVER")))
	s.Start(prof)
	s.Interrupted()
	s.Take(prof)
	var injected, nudged bool
	for _, r := range ReadRecords(s.StateDir) {
		switch r.Event {
		case EventInject:
			injected = true
		case EventNudge:
			nudged = true
		default:
			continue
		}
		if r.Source != SourceServer {
			t.Errorf("%s source = %q", r.Event, r.Source)
		}
	}
	if !injected || !nudged {
		t.Fatalf("injected=%v nudged=%v", injected, nudged)
	}
}

func TestStartAfterARevisionResetsSections(t *testing.T) {
	s := serverSession(t)
	publishGuide(t, s.StateDir, guideEnvelope(firstAccount, liveDoc("4", "FIRST")))
	s.Start(prof)
	section := render(Embedded(), prof, SectionLoops, "")
	s.Prompt(prof, "first repeated prompt")
	if out := s.Prompt(prof, "first repeated prompt"); !strings.Contains(out, section) {
		t.Fatalf("first section missing: %q", out)
	}
	publishGuide(t, s.StateDir, guideEnvelope(firstAccount, liveDoc("4", "SECOND")))
	if out := s.Start(prof); !strings.Contains(out, "SECOND") {
		t.Fatalf("start: %q", out)
	}
	s.Prompt(prof, "second repeated prompt")
	if out := s.Prompt(prof, "second repeated prompt"); !strings.Contains(out, section) {
		t.Fatalf("section not reset by start: %q", out)
	}
}

func TestFollowChangeResendsCoreWithoutAnnouncingAServerUpdate(t *testing.T) {
	usePacks(t, FollowConfig{Defaults: []string{"ada"}, MaxHabits: 8, MaxChars: 600}, adaLin)
	s := serverSession(t)
	publishGuide(t, s.StateDir, guideEnvelope(firstAccount, liveDoc("4", "SERVER")))
	if out := s.Start(prof); !strings.Contains(out, "@ada normally") {
		t.Fatalf("start: %q", out)
	}
	if err := Follow(s.StateDir, "lin"); err != nil {
		t.Fatal(err)
	}
	if out := s.Take(prof); strings.Contains(out, "updated to") || !strings.Contains(out, "@lin normally") {
		t.Fatalf("follow change: %q", out)
	}
	if out := s.Take(prof); out != "" {
		t.Fatalf("repeated resend: %q", out)
	}
}
