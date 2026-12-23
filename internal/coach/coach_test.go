package coach

import (
	"errors"
	"os"
	"strconv"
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
	s.Lane = firstAccount
	return s
}

func start(s Session) string {
	var out string
	_ = s.Start(prof, func(guide string) error { out = guide; return nil })
	return out
}

func take(s Session) string {
	var out string
	_ = s.Take(prof, func(guide string) error { out = guide; return nil })
	return out
}

func useLiveGuide(t testing.TB, dir, version, core string) {
	t.Helper()
	path := t.TempDir() + "/coach.md"
	if err := os.WriteFile(path, liveDoc(t, version, core), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := UseGuide(dir, path); err != nil {
		t.Fatal(err)
	}
}

const coreOpening = "Terma coach v10 is observing this session"

func TestGuideParsesToASmallFilledCore(t *testing.T) {
	d := testGuide(t)
	if d.Version != 10 || d.ID != DefaultID {
		t.Fatalf("guide = %s v%d", d.ID, d.Version)
	}
	core := d.render(prof)
	if len(core) >= textLimit {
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
		"two habits":      head + "<!-- section: core -->\nx\n<!-- section: habits -->\n<!-- section: habits -->\ny",
		"two followings":  head + "<!-- section: core -->\nx\n<!-- section: following -->\ny\n<!-- section: following -->",
		"habits only":     head + "<!-- section: habits -->\nx\n<!-- section: following -->\ny",
		"blank core":      head + "<!-- section: core -->\n \t\n<!-- section: habits -->\nx",
	} {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

const guideHead = "<!-- terma-coach version: 10 -->\n<!-- terma-coach guide: default -->\n"

func TestSectionsAreCombinedInOrder(t *testing.T) {
	const core, habits, following = "<!-- section: core -->\n", "<!-- section: habits -->\n", "<!-- section: following -->\n"
	for name, tc := range map[string]struct{ body, want string }{
		"core only":        {core + "Guide v{{version}}.\n", "Guide v10."},
		"both empty":       {core + "Guide v{{version}}.\n\n" + habits + "\n" + following, "Guide v10."},
		"both whitespace":  {core + "Guide v{{version}}.\n\n" + habits + " \n\t\n" + following + "  \n\n", "Guide v10."},
		"following absent": {core + "Guide v{{version}}.\n\n" + habits, "Guide v10."},
		"habits absent":    {core + "Guide v{{version}}.\n\n" + following, "Guide v10."},
		"only habits":      {core + "Guide v{{version}}.\n\n" + habits + "- H\n\n" + following, "Guide v10.\n\n- H"},
		"only following":   {core + "Guide v{{version}}.\n\n" + habits + "\n" + following + "- F\n", "Guide v10.\n\n- F"},
		"all filled":       {core + "Guide v{{version}}.\n\n" + habits + "## H\n\n- one {{version}}\n\n" + following + "- F\n", "Guide v10.\n\n## H\n\n- one {{version}}\n\n- F"},
		"out of order":     {following + "- F\n" + habits + "- H\n" + core + "Guide v{{version}}.\n", "Guide v10.\n\n- H\n\n- F"},
	} {
		d, err := Parse([]byte(guideHead + tc.body))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got := d.render(prof); got != tc.want {
			t.Errorf("%s: rendered %q, want %q", name, got, tc.want)
		}
	}
}

func TestTheSizeCapIsOnTheCombinedText(t *testing.T) {
	doc := func(size int) []byte {
		return []byte(guideHead + "<!-- section: core -->\n" + strings.Repeat("c", 5000) + "\n\n<!-- section: habits -->\n" +
			strings.Repeat("h", 2000) + "\n\n<!-- section: following -->\n" + strings.Repeat("f", size-7004) + "\n")
	}
	coreOnly := func(size int) []byte {
		return []byte(guideHead + "<!-- section: core -->\n" + strings.Repeat("c", size) + "\n")
	}
	for name, sized := range map[string]func(int) []byte{"three sections": doc, "core only": coreOnly} {
		d, err := Parse(sized(9000))
		if err != nil || len(d.text()) != 9000 {
			t.Errorf("%s: 9,000 bytes: %d, %v", name, len(d.text()), err)
		}
		if _, err := Parse(sized(9001)); err == nil {
			t.Errorf("%s: 9,001 bytes parsed", name)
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
	if out := start(s); !strings.Contains(out, coreOpening) {
		t.Fatalf("start: %q", out)
	}
	if g, ok := SessionGuide(s.StateDir, s.Lane, s.ID, s.Now); !ok || g != (Guide{ID: DefaultID, Version: 10, Source: SourceOverride, Since: s.Now.UTC()}) {
		t.Fatalf("session guide = %+v, %v", g, ok)
	}
	for range 20 {
		if out := take(s); out != "" {
			t.Fatalf("take repeated core: %q", out)
		}
	}
}

func TestSessionGuideIsAbsentUntilAGuideIsDelivered(t *testing.T) {
	s := open(t, t.TempDir())
	if g, ok := SessionGuide(s.StateDir, s.Lane, s.ID, s.Now); ok {
		t.Fatalf("guide before delivery = %+v", g)
	}
	s.Compacted()
	if g, ok := SessionGuide(s.StateDir, s.Lane, s.ID, s.Now); ok {
		t.Fatalf("guide after a compaction with no delivery = %+v", g)
	}
	for _, id := range []string{"", "../sess-1", "other"} {
		if _, ok := SessionGuide(s.StateDir, s.Lane, id, s.Now); ok {
			t.Fatalf("SessionGuide(%q) found a guide", id)
		}
	}
	if _, ok := SessionGuide("", s.Lane, s.ID, s.Now); ok {
		t.Fatal("SessionGuide with no state dir found a guide")
	}
}

func TestSessionGuideIsTheOneInForceAtThatTime(t *testing.T) {
	s := open(t, t.TempDir())
	first := s.Now
	start(s)
	useLiveGuide(t, s.StateDir, "11", "CHANGED")
	if g, _ := SessionGuide(s.StateDir, s.Lane, s.ID, first.Add(time.Hour)); g.Version != 10 {
		t.Fatalf("guide changed before it was delivered: %+v", g)
	}
	s.Now = first.Add(time.Minute)
	take(s)
	s.Now = first.Add(time.Hour)
	s.Compacted()
	take(s)
	for at, want := range map[time.Time]int{
		first.Add(-time.Nanosecond):              0,
		first:                                    10,
		first.Add(time.Minute - time.Nanosecond): 10,
		first.Add(time.Minute):                   11,
		first.Add(2 * time.Hour):                 11,
	} {
		if g, ok := SessionGuide(s.StateDir, s.Lane, s.ID, at); g.Version != want || ok != (want > 0) {
			t.Errorf("guide at %v = %+v, %v; want v%d", at.Sub(first), g, ok, want)
		}
	}
	if n := len(SessionGuides(s.StateDir, s.Lane, s.ID)); n != 2 {
		t.Errorf("%d deliveries recorded, want 2: a redelivery is not a switch", n)
	}
}

func TestTheDeliveryHistoryStaysBounded(t *testing.T) {
	s := open(t, t.TempDir())
	for i := range maxDelivered + 5 {
		useLiveGuide(t, s.StateDir, strconv.Itoa(i+1), strconv.Itoa(i))
		s.Now = s.Now.Add(time.Minute)
		if take(s) == "" {
			t.Fatalf("change %d was not delivered", i)
		}
	}
	got := SessionGuides(s.StateDir, s.Lane, s.ID)
	if len(got) != maxDelivered || got[len(got)-1].Version != maxDelivered+5 {
		t.Fatalf("%d deliveries kept, last v%d", len(got), got[len(got)-1].Version)
	}
}

func TestSessionGuideIsOnlyForTheAccountItWasDeliveredUnder(t *testing.T) {
	s := open(t, t.TempDir())
	start(s)
	for _, lane := range []string{"", "no_person", "2222222222222222"} {
		if g, ok := SessionGuide(s.StateDir, lane, s.ID, s.Now); ok {
			t.Errorf("lane %q reads the guide delivered under %q: %+v", lane, s.Lane, g)
		}
	}
	next := s
	next.Lane = "2222222222222222"
	if out := take(next); !strings.Contains(out, coreOpening) {
		t.Fatalf("the next account's first take = %q", out)
	}
	if _, ok := SessionGuide(s.StateDir, next.Lane, s.ID, s.Now); !ok {
		t.Error("no guide after delivery under the next account")
	}
	if g, ok := SessionGuide(s.StateDir, s.Lane, s.ID, s.Now); ok {
		t.Errorf("the previous account reads the next one's guide: %+v", g)
	}
}

func TestStartAlwaysResendsCore(t *testing.T) {
	s := open(t, t.TempDir())
	start(s)
	if out := start(s); !strings.Contains(out, coreOpening) {
		t.Fatalf("resume start: %q", out)
	}
}

func TestTakeInjectsCoreWhenStartNeverRan(t *testing.T) {
	s := open(t, t.TempDir())
	if out := take(s); !strings.Contains(out, coreOpening) {
		t.Fatalf("first take: %q", out)
	}
	if out := take(s); out != "" {
		t.Fatalf("take repeated core: %q", out)
	}
}

func TestCompactionReinjectsCoreOnce(t *testing.T) {
	s := open(t, t.TempDir())
	start(s)
	s.Compacted()
	if out := take(s); !strings.Contains(out, coreOpening) {
		t.Fatalf("after compaction: %q", out)
	}
	if out := take(s); out != "" {
		t.Fatalf("re-injected twice: %q", out)
	}
}

func TestAChangedGuideReplacesTheEarlierOneOnce(t *testing.T) {
	for name, version := range map[string]string{"new version": "11", "same version": "10"} {
		t.Run(name, func(t *testing.T) {
			s := open(t, t.TempDir())
			if out := start(s); strings.Contains(out, replacesLine) {
				t.Fatalf("the first delivery claims to replace one: %q", out)
			}
			useLiveGuide(t, s.StateDir, version, "CHANGED")
			if out := take(s); !strings.HasPrefix(out, replacesLine+"\n\nCHANGED") || !strings.Contains(out, "observing this session") {
				t.Fatalf("changed guide = %q", out)
			}
			for range 3 {
				if out := take(s); out != "" {
					t.Fatalf("repeated an unchanged guide: %q", out)
				}
			}
			s.Compacted()
			if out := take(s); !strings.HasPrefix(out, "CHANGED") {
				t.Fatalf("redelivery after compaction = %q", out)
			}
		})
	}
}

func TestAnUndeliveredWriteIsNotRecorded(t *testing.T) {
	s := open(t, t.TempDir())
	closed := errors.New("broken pipe")
	if err := s.Take(prof, func(string) error { return closed }); !errors.Is(err, closed) {
		t.Fatalf("take = %v", err)
	}
	if g := SessionGuides(s.StateDir, s.Lane, s.ID); len(g) != 0 {
		t.Fatalf("recorded a guide that was never written: %+v", g)
	}
	if out := take(s); !strings.Contains(out, coreOpening) {
		t.Fatalf("next take = %q", out)
	}
}

func TestAFailedStartIsRetriedByTheNextTake(t *testing.T) {
	s := open(t, t.TempDir())
	start(s)
	closed := errors.New("broken pipe")
	if err := s.Start(prof, func(string) error { return closed }); !errors.Is(err, closed) {
		t.Fatalf("start = %v", err)
	}
	if out := take(s); !strings.HasPrefix(out, coreOpening) {
		t.Fatalf("take after a failed start = %q", out)
	}
	if out := take(s); out != "" {
		t.Fatalf("second take = %q", out)
	}
}

func TestAStartKilledDuringItsWriteIsRetriedByTheNextTake(t *testing.T) {
	s := open(t, t.TempDir())
	start(s)
	var during []byte
	if err := s.Start(prof, func(string) error {
		var err error
		during, err = os.ReadFile(s.path())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path(), during, 0o600); err != nil {
		t.Fatal(err)
	}
	if out := take(s); !strings.HasPrefix(out, coreOpening) {
		t.Fatalf("take after a killed start = %q", out)
	}
	if out := take(s); out != "" {
		t.Fatalf("second take = %q", out)
	}
}

func TestAVersionOnlyChangeReplacesTheGuideOnce(t *testing.T) {
	s := open(t, t.TempDir())
	start(s)
	path := t.TempDir() + "/coach.md"
	next := strings.Replace(string(guideData(t)), "version: 10", "version: 11", 1)
	if err := os.WriteFile(path, []byte(next), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := UseGuide(s.StateDir, path); err != nil {
		t.Fatal(err)
	}
	s.Now = s.Now.Add(time.Minute)
	if out := take(s); !strings.HasPrefix(out, replacesLine+"\n\nTerma coach v11 is observing this session") {
		t.Fatalf("take after a version-only change = %q", out)
	}
	if out := take(s); out != "" {
		t.Fatalf("second take = %q", out)
	}
	if g, ok := SessionGuide(s.StateDir, s.Lane, s.ID, s.Now); !ok || g.Version != 11 {
		t.Fatalf("guide in force = %+v, %v; want v11", g, ok)
	}
}

func TestTheWriterRunsOnceEvenWithNothingToDeliver(t *testing.T) {
	delivered := open(t, t.TempDir())
	start(delivered)
	for name, s := range map[string]Session{"closed": {}, "no guide": openSession(t, t.TempDir()), "already delivered": delivered} {
		var got []string
		if err := s.Take(prof, func(guide string) error { got = append(got, guide); return nil }); err != nil || len(got) != 1 || got[0] != "" {
			t.Errorf("%s: writes = %q, %v; want one empty write", name, got, err)
		}
	}
}

func TestMissingSaysWhenAnActiveCoachHasNoGuide(t *testing.T) {
	dir := t.TempDir()
	now := time.Unix(1_800_000_000, 0)
	on := func(string) string { return "" }
	if got := Missing(dir, firstAccount, on, now); got != "" {
		t.Fatalf("coach off = %q", got)
	}
	optIn(t, dir, now)
	if got := Missing(dir, firstAccount, on, now); !strings.HasPrefix(got, "No coach guide has been downloaded yet") {
		t.Fatalf("no guide = %q", got)
	}
	if got := Missing(dir, firstAccount, func(string) string { return "off" }, now); got != "" {
		t.Fatalf("TERMA_COACH=off = %q", got)
	}
	installGuide(t, dir)
	if got := Missing(dir, firstAccount, on, now); got != "" {
		t.Fatalf("with a guide = %q", got)
	}
}

func TestAnotherAccountStartsFromFreshSessionState(t *testing.T) {
	a := open(t, t.TempDir())
	a.Account = "acct-a"
	start(a)
	b := a
	b.Account = "acct-b"
	installGuide(t, b.StateDir)
	if out := take(b); !strings.Contains(out, coreOpening) {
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
	start(s)
	if _, err := (notifications.Command{Verb: "off"}).Run(dir, s.Now, nil, notifications.InAgent); err != nil {
		t.Fatal(err)
	}
	later := s.Now.Add(time.Hour)
	optIn(t, dir, later)
	s2, ok := Open(dir, "", func(string) string { return "" }, prof.Harness, "sess-1", later)
	if !ok {
		t.Fatal("not on after opting back in")
	}
	if out := take(s2); !strings.Contains(out, coreOpening) {
		t.Fatalf("re-opt-in take = %q", out)
	}
	if out := take(s2); out != "" {
		t.Fatalf("core twice = %q", out)
	}
}

func TestConcurrentTakesDeliverCoreExactlyOnce(t *testing.T) {
	first := open(t, t.TempDir())
	changed := open(t, t.TempDir())
	start(changed)
	useLiveGuide(t, changed.StateDir, "11", "CHANGED")
	for name, s := range map[string]Session{"first guide": first, "changed guide": changed} {
		t.Run(name, func(t *testing.T) { concurrentTakesDeliverOnce(t, s) })
	}
}

func concurrentTakesDeliverOnce(t *testing.T, s Session) {
	t.Helper()
	var mu sync.Mutex
	got := 0
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if take(s) != "" {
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
