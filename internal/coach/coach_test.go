package coach

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/notifications"
)

var prof = Profile{Harness: "testharness", RulesFile: "RULES.md"}

func optIn(t *testing.T, dir string, at time.Time) {
	t.Helper()
	if _, err := (notifications.Command{Verb: "on"}).Run(dir, at, nil, notifications.InAgent); err != nil {
		t.Fatal(err)
	}
}

const guidePath = "testdata/coach.md"

func guideData(t testing.TB) []byte {
	t.Helper()
	data, err := os.ReadFile(guidePath)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func testGuide(t testing.TB) Doc {
	t.Helper()
	d, err := Parse(guideData(t))
	if err != nil {
		t.Fatal(err)
	}
	d.Source = SourceOverride
	return d
}

func installGuide(t testing.TB, dir string) {
	t.Helper()
	if _, err := UseGuide(dir, guidePath); err != nil {
		t.Fatal(err)
	}
}

func open(t *testing.T, dir string) Session {
	t.Helper()
	installGuide(t, dir)
	return openSession(t, dir)
}

func openSession(t *testing.T, dir string) Session {
	t.Helper()
	optIn(t, dir, time.Unix(1_799_000_000, 0))
	s, ok := Open(dir, "", func(string) string { return "" }, prof.Harness, "sess-1", time.Unix(1_800_000_000, 0))
	if !ok {
		t.Fatal("Open refused a valid session")
	}
	return s
}

const coreOpening = "Terma coach v10 is observing this session"

func TestGuideParsesToASmallFilledCore(t *testing.T) {
	d := testGuide(t)
	if d.Version != 10 || d.ID != DefaultID {
		t.Fatalf("guide = %s v%d", d.ID, d.Version)
	}
	core := fill(d, prof, d.Core())
	if len(core) >= coreLimit {
		t.Errorf("core is %d chars", len(core))
	}
	for _, want := range []string{coreOpening, "`:: Terma suggestion · <topic>`", "`:: Terma tip · <topic>`", "RULES.md"} {
		if !strings.Contains(core, want) {
			t.Errorf("core lacks %q", want)
		}
	}
	if strings.Contains(core, "{{") {
		t.Errorf("core has an unfilled slot")
	}
}

func TestFillReplacesEveryPlaceholder(t *testing.T) {
	d := Doc{Version: 10}
	got := fill(d, Profile{}, "v{{version}} {{rules_file}} {{mute_hint}}")
	if want := "v10 the project's agent rules file " + MuteHint; got != want {
		t.Fatalf("fill = %q, want %q", got, want)
	}
}

func TestParseRejectsBrokenDocs(t *testing.T) {
	head := "<!-- terma-coach version: 2 -->\n<!-- terma-coach guide: default -->\n"
	for name, doc := range map[string]string{
		"empty":           "",
		"no version":      "<!-- section: core -->\nx",
		"missing core":    head,
		"empty core":      head + "<!-- section: core -->\n",
		"unknown section": head + "<!-- section: core -->\nx\n<!-- section: refresh -->\ny",
		"nudge section":   head + "<!-- section: core -->\nx\n<!-- section: nudge-fail -->\ny",
		"variant":         head + "<!-- section: core -->\nx\n<!-- section: core@quiet -->\ny",
		"variant only":    head + "<!-- section: core@guide -->\nx",
		"two cores":       head + "<!-- section: core -->\nx\n<!-- section: core -->\ny",
		"oversized core":  head + "<!-- section: core -->\n" + strings.Repeat("x", coreLimit+1),
	} {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

func liveDoc(t testing.TB, version, core string) []byte {
	t.Helper()
	_, body, _ := strings.Cut(string(guideData(t)), "\n")
	return []byte("<!-- terma-coach version: " + version + " -->\n" + strings.Replace(body,
		"<!-- section: core -->\n", "<!-- section: core -->\n"+core+"\n", 1))
}

func TestStartInjectsCoreAndTakeDoesNotRepeatIt(t *testing.T) {
	s := open(t, t.TempDir())
	if out := s.Start(prof); !strings.Contains(out, coreOpening) {
		t.Fatalf("start: %q", out)
	}
	if g, ok := SessionGuide(s.StateDir, s.ID); !ok || g != (Guide{ID: DefaultID, Version: 10, Source: SourceOverride}) {
		t.Fatalf("session guide = %+v, %v", g, ok)
	}
	for range 20 {
		if out := s.Take(prof); out != "" {
			t.Fatalf("take repeated core: %q", out)
		}
	}
}

func TestSessionGuideIsAbsentUntilAGuideIsDelivered(t *testing.T) {
	s := open(t, t.TempDir())
	if g, ok := SessionGuide(s.StateDir, s.ID); ok {
		t.Fatalf("guide before delivery = %+v", g)
	}
	s.Compacted()
	if g, ok := SessionGuide(s.StateDir, s.ID); ok {
		t.Fatalf("guide after a compaction with no delivery = %+v", g)
	}
	for _, id := range []string{"", "../sess-1", "other"} {
		if _, ok := SessionGuide(s.StateDir, id); ok {
			t.Fatalf("SessionGuide(%q) found a guide", id)
		}
	}
	if _, ok := SessionGuide("", s.ID); ok {
		t.Fatal("SessionGuide with no state dir found a guide")
	}
}

func TestSessionGuideFollowsTheMostRecentDelivery(t *testing.T) {
	s := open(t, t.TempDir())
	s.Start(prof)
	path := t.TempDir() + "/coach.md"
	if err := os.WriteFile(path, liveDoc(t, "11", "CHANGED"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := UseGuide(s.StateDir, path); err != nil {
		t.Fatal(err)
	}
	if g, _ := SessionGuide(s.StateDir, s.ID); g.Version != 10 {
		t.Fatalf("guide changed before it was delivered: %+v", g)
	}
	s.Compacted()
	s.Take(prof)
	if g, _ := SessionGuide(s.StateDir, s.ID); g.Version != 11 || g.Source != SourceOverride {
		t.Fatalf("guide after redelivery = %+v", g)
	}
	if err := ResetGuide(s.StateDir); err != nil {
		t.Fatal(err)
	}
	s.Start(prof)
	if g, _ := SessionGuide(s.StateDir, s.ID); g != (Guide{ID: DefaultID, Version: 10, Source: SourceEmbedded}) {
		t.Fatalf("guide after reset = %+v", g)
	}
}

func TestEmbeddedGuideIsTheFallbackAndMatchesTestdata(t *testing.T) {
	if string(embeddedGuide) != string(guideData(t)) {
		t.Fatal("default.md and testdata/coach.md differ")
	}
	d := Load(t.TempDir(), "")
	if !d.Loaded() || d.Source != SourceEmbedded || d.ID != DefaultID || d.Version != 10 {
		t.Fatalf("fallback = %+v", d)
	}
	s := openSession(t, t.TempDir())
	if out := s.Start(prof); !strings.Contains(out, coreOpening) {
		t.Fatalf("embedded start: %q", out)
	}
}

func TestStartAlwaysResendsCore(t *testing.T) {
	s := open(t, t.TempDir())
	s.Start(prof)
	if out := s.Start(prof); !strings.Contains(out, coreOpening) {
		t.Fatalf("resume start: %q", out)
	}
}

func TestTakeInjectsCoreWhenStartNeverRan(t *testing.T) {
	s := open(t, t.TempDir())
	if out := s.Take(prof); !strings.Contains(out, coreOpening) {
		t.Fatalf("first take: %q", out)
	}
	if out := s.Take(prof); out != "" {
		t.Fatalf("take repeated core: %q", out)
	}
}

func TestCompactionReinjectsCoreOnce(t *testing.T) {
	s := open(t, t.TempDir())
	s.Start(prof)
	s.Compacted()
	if out := s.Take(prof); !strings.Contains(out, coreOpening) {
		t.Fatalf("after compaction: %q", out)
	}
	if out := s.Take(prof); out != "" {
		t.Fatalf("re-injected twice: %q", out)
	}
}

func TestGuideUpdateMidSessionDoesNotResendCore(t *testing.T) {
	s := open(t, t.TempDir())
	s.Start(prof)
	path := t.TempDir() + "/coach.md"
	if err := os.WriteFile(path, liveDoc(t, "11", "CHANGED"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := UseGuide(s.StateDir, path); err != nil {
		t.Fatal(err)
	}
	if out := s.Take(prof); out != "" {
		t.Fatalf("guide update resent core: %q", out)
	}
	s.Compacted()
	if out := s.Take(prof); !strings.Contains(out, "CHANGED") {
		t.Fatalf("compaction after update: %q", out)
	}
}

func TestAnotherAccountStartsFromFreshSessionState(t *testing.T) {
	a := open(t, t.TempDir())
	a.Account = "acct-a"
	a.Start(prof)
	b := a
	b.Account = "acct-b"
	installGuide(t, b.StateDir)
	if out := b.Take(prof); !strings.Contains(out, coreOpening) {
		t.Fatalf("account B reused account A's state: %q", out)
	}
}

func TestCoachFollowsTheNotificationsOptIn(t *testing.T) {
	dir := t.TempDir()
	now := time.Unix(1_800_000_000, 0)
	none := func(string) string { return "" }
	if _, ok := Open(dir, "", none, "h", "sess-1", now); ok {
		t.Fatal("coach on before opt-in")
	}
	optIn(t, dir, now)
	if _, ok := Open(dir, "", none, "h", "sess-1", now); !ok {
		t.Fatal("coach off after opt-in")
	}
	if _, ok := Open(dir, "", func(k string) string {
		if k == OffEnv {
			return "off"
		}
		return ""
	}, "h", "sess-1", now); ok {
		t.Fatal("TERMA_COACH=off ignored")
	}
	if _, ok := Open(dir, "", func(k string) string {
		if k == notifications.MuteEnv {
			return "off"
		}
		return ""
	}, "h", "sess-1", now); !ok {
		t.Fatal("TERMA_NOTIFICATIONS=off turned the coach off; it only mutes server notes")
	}
	if _, ok := Open(dir, "", none, "h", "../evil", now); ok {
		t.Fatal("unsafe session id accepted")
	}
	if _, err := (notifications.Command{Verb: "snooze"}).Run(dir, now, nil, notifications.InAgent); err != nil {
		t.Fatal(err)
	}
	if _, ok := Open(dir, "", none, "h", "sess-1", now); ok {
		t.Fatal("coach on while snoozed")
	}
	if _, ok := Open(dir, "", none, "h", "sess-1", now.Add(25*time.Hour)); !ok {
		t.Fatal("coach still off after the snooze ended")
	}
	if _, err := (notifications.Command{Verb: "off"}).Run(dir, now, nil, notifications.InAgent); err != nil {
		t.Fatal(err)
	}
	if _, ok := Open(dir, "", none, "h", "sess-1", now); ok {
		t.Fatal("coach on after opt-out")
	}
}

func TestOptingBackInReinjectsCoreOnTheNextTake(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	s.Start(prof)
	if _, err := (notifications.Command{Verb: "off"}).Run(dir, s.Now, nil, notifications.InAgent); err != nil {
		t.Fatal(err)
	}
	later := s.Now.Add(time.Hour)
	optIn(t, dir, later)
	s2, ok := Open(dir, "", func(string) string { return "" }, prof.Harness, "sess-1", later)
	if !ok {
		t.Fatal("not on after opting back in")
	}
	if out := s2.Take(prof); !strings.Contains(out, coreOpening) {
		t.Fatalf("re-opt-in take = %q", out)
	}
	if out := s2.Take(prof); out != "" {
		t.Fatalf("core twice = %q", out)
	}
}

func TestConcurrentTakesDeliverCoreExactlyOnce(t *testing.T) {
	s := open(t, t.TempDir())
	var mu sync.Mutex
	got := 0
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if s.Take(prof) != "" {
				mu.Lock()
				got++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if got != 1 {
		t.Fatalf("core delivered %d times", got)
	}
}

var guideHashes = map[int]string{
	10: "076dbc2eb48db33f5688490e46c5f18bbd39775d3cabcea9ca07276f8e1051a8",
}

func TestEditingTheGuideBumpsItsVersion(t *testing.T) {
	sum := sha256.Sum256(guideData(t))
	if got := hex.EncodeToString(sum[:]); guideHashes[testGuide(t).Version] != got {
		t.Fatalf("coach.md changed (sha256 %s) without a version bump: bump the version so sessions pick it up, then add the new version and hash to guideHashes", got)
	}
}

func TestTermaLinesRecognizesCurrentAndLegacyPrefixes(t *testing.T) {
	for name, prefix := range map[string]string{
		"code label":            "> `:: Terma check-in` good work.",
		"code label with habit": "> `:: Terma suggestion · Change approach` Read the diff first.",
		"colon inside":          "> `:: Terma tip · Say what done looks like:` Name the test.",
		"colon after":           "> `:: Terma tip`: Name the test.",
		"no space after mark":   "> `::Terma check-in` good work.",
		"code in text":          "> `:: Terma tip` run `go test ./x/<pkg>` first.",
		"bold v7":               "> **:: Terma check-in:** good work.",
		"legacy":                "> **Terma check-in:** good work.",
		"plain":                 "> :: Terma tip: x",
		"italic":                "> _:: Terma check-in_ x",
		"bold italic":           "> ***:: Terma suggestion · Scope:*** Split it.",
		"code label code text":  "> `:: Terma check-in` `go test` passed.",
	} {
		t.Run(name, func(t *testing.T) {
			reply := "Done.\n\n" + prefix + "\n> " + MuteHint + "\n\nMore."
			want := prefix + "\n> " + MuteHint
			if !HasLine(reply) || TermaLines(reply) != want {
				t.Fatalf("TermaLines = %q, want %q", TermaLines(reply), want)
			}
		})
	}
	for name, line := range map[string]string{
		"missing mark":      "> `Terma check-in` good work.",
		"unknown kind":      "> `:: Terma praise` good work.",
		"no text":           "> `:: Terma check-in`",
		"placeholder text":  "> `:: Terma check-in` <what went well>.",
		"placeholder habit": "> `:: Terma tip · <habit>` Name the test.",
		"no mark or bold":   "> Terma tip: x",
		"not a kind":        "> :: Terma tips are not a kind.",
		"style only text":   "> `:: Terma tip`:",
		"style only bold":   "> **:: Terma tip:** **",
		"indented":          "  > **Terma tip:** indented.",
	} {
		t.Run(name, func(t *testing.T) {
			if reply := "Done.\n\n" + line + "\n> " + MuteHint; HasLine(reply) {
				t.Fatalf("TermaLines = %q, want none", TermaLines(reply))
			}
		})
	}
}

func TestGuideMarkerNamesTheGuide(t *testing.T) {
	body := string(liveDoc(t, "7", "Rules"))
	for marker, want := range map[string]string{"guide: local": "local", "pack: local": DefaultID} {
		d, err := Parse([]byte(strings.Replace(body, "guide: default", marker, 1)))
		if err != nil || d.ID != want {
			t.Fatalf("%s: id %q, %v; want %q", marker, d.ID, err, want)
		}
	}
}
