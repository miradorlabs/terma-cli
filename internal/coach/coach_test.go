package coach

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

var prof = Profile{Harness: "testharness", RulesFile: "RULES.md"}

func optIn(t *testing.T, dir string, at time.Time) {
	t.Helper()
	if _, err := (notifications.Command{Verb: "on"}).Run(dir, at, nil, notifications.InAgent); err != nil {
		t.Fatal(err)
	}
	if err := notifications.SetNudges(dir, notifications.NudgesBalanced); err != nil {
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

func TestGuideParsesWithEverySectionAndSmallCore(t *testing.T) {
	d := testGuide(t)
	if d.Version < 1 {
		t.Fatalf("version = %d", d.Version)
	}
	for _, name := range Sections {
		if d.Section(name) == "" {
			t.Errorf("section %s empty", name)
		}
	}
	core := render(d, prof, SectionCore, "")
	if len(core) >= CoreLimit {
		t.Errorf("core is %d chars", len(core))
	}
	for _, brand := range []string{"`:: Terma suggestion", "`:: Terma tip", "`:: Terma check-in`", "RULES.md", "terma coach off"} {
		if !strings.Contains(core, brand) {
			t.Errorf("core lacks %q", brand)
		}
	}
	if strings.Contains(core, "{{") {
		t.Errorf("core has an unfilled slot")
	}
}

func TestParseRejectsBrokenDocs(t *testing.T) {
	for name, doc := range map[string]string{
		"empty":      "",
		"no version": "<!-- section: core -->\nx",
		"missing":    "<!-- terma-coach version: 2 -->\n<!-- section: core -->\nx",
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

func TestStartInjectsCoreAndPromptDoesNotRepeatIt(t *testing.T) {
	s := open(t, t.TempDir())
	if out := s.Start(prof); !strings.Contains(out, "Terma coach v8 is on") {
		t.Fatalf("start: %q", out)
	}
	if out := s.Prompt(prof, "fix the build please"); out != "" {
		t.Fatalf("prompt repeated core: %q", out)
	}
}

func TestPromptInjectsCoreWhenStartNeverRan(t *testing.T) {
	s := open(t, t.TempDir())
	if out := s.Prompt(prof, "hello there friend"); !strings.Contains(out, "Terma coach v8 is on") {
		t.Fatalf("first prompt: %q", out)
	}
	if out := s.Take(prof); out != "" {
		t.Fatalf("take repeated core: %q", out)
	}
}

func TestCompactionReinjectsCoreOnce(t *testing.T) {
	s := open(t, t.TempDir())
	s.Start(prof)
	s.Compacted()
	if out := s.Prompt(prof, "carry on with the task"); !strings.Contains(out, "Terma coach v8 is on") {
		t.Fatalf("after compaction: %q", out)
	}
	if out := s.Prompt(prof, "and then the next bit"); out != "" {
		t.Fatalf("re-injected twice: %q", out)
	}
}

func TestRepeatedFailuresNudgeOncePerPattern(t *testing.T) {
	s := open(t, t.TempDir())
	s.Start(prof)
	fail := Call{Tool: "Bash", Shape: "go test", Input: "go test ./a", Failed: true}
	s.Observe(fail, Call{Tool: "Read", Input: "x"}, fail)
	if out := s.Take(prof); strings.Contains(out, "has failed") {
		t.Fatalf("nudged below threshold: %q", out)
	}
	s.Observe(Call{Tool: "Bash", Shape: "go test", Input: "go test ./b", Failed: true})
	out := s.Take(prof)
	if !strings.Contains(out, "Terma coach: `Bash` has failed 3 times") || !strings.Contains(out, "Terma coach, repeated tool failures") {
		t.Fatalf("no failure nudge: %q", out)
	}
	if strings.Contains(out, "go test") {
		t.Fatalf("nudge leaked the command: %q", out)
	}
	s.Observe(fail, fail)
	if out := s.Take(prof); out != "" {
		t.Fatalf("nudged the same pattern twice: %q", out)
	}
	s.Observe(Call{Tool: "Bash", Shape: "make lint", Input: "1", Failed: true}, Call{Tool: "Bash", Shape: "make lint", Input: "2", Failed: true}, Call{Tool: "Bash", Shape: "make lint", Input: "3", Failed: true})
	out = s.Take(prof)
	if !strings.Contains(out, "has failed 3 times") || strings.Contains(out, "Terma coach, repeated tool failures") {
		t.Fatalf("second pattern should nudge without repeating the section: %q", out)
	}
}

func TestAnotherAccountStartsFromFreshSessionState(t *testing.T) {
	a := open(t, t.TempDir())
	a.Account = "acct-a"
	a.Start(prof)
	fail := Call{Tool: "Bash", Shape: "go test", Input: "go test ./a", Failed: true}
	a.Observe(fail, fail)
	b := a
	b.Account = "acct-b"
	b.Observe(fail)
	if out := b.Take(prof); strings.Contains(out, "has failed") {
		t.Fatalf("account B was nudged with account A's failures: %q", out)
	}
	b.Observe(fail, fail)
	if out := b.Take(prof); !strings.Contains(out, "`Bash` has failed 3 times") {
		t.Fatalf("account B's own failures did not nudge: %q", out)
	}
}

func TestIdenticalCallsInARowNudgeLoop(t *testing.T) {
	s := open(t, t.TempDir())
	s.Start(prof)
	c := Call{Tool: "Edit", Input: "same edit"}
	s.Observe(c, c, c)
	if out := s.Take(prof); !strings.Contains(out, "the same `Edit` call has run 3 times in a row") || !strings.Contains(out, "Terma coach, a loop") {
		t.Fatalf("loop: %q", out)
	}
}

func TestRepeatedPromptInjectsLoopsSection(t *testing.T) {
	s := open(t, t.TempDir())
	s.Start(prof)
	s.Prompt(prof, "Please fix the login redirect")
	out := s.Prompt(prof, "please   fix the login redirect ")
	if !strings.Contains(out, "nearly the same request") || !strings.Contains(out, "Terma coach, a loop") {
		t.Fatalf("repeat prompt: %q", out)
	}
	if out := s.Prompt(prof, "yes"); out != "" {
		t.Fatalf("short prompt: %q", out)
	}
}

func TestBigTurnInjectsCheckInsOncePerTurn(t *testing.T) {
	s := open(t, t.TempDir())
	s.Start(prof)
	edits := levelFor(notifications.NudgesBalanced).bigTurnEdits
	for i := range edits {
		s.Observe(Call{Tool: "Edit", Input: string(rune('a' + i)), Edit: true})
	}
	out := s.Take(prof)
	if !strings.Contains(out, "check-in due") || !strings.Contains(out, "prompt habits") {
		t.Fatalf("big turn: %q", out)
	}
	s.Observe(Call{Tool: "Edit", Input: "z", Edit: true})
	if out := s.Take(prof); out != "" {
		t.Fatalf("check-ins twice in one turn: %q", out)
	}
	s.Prompt(prof, "now the next big job")
	for i := range edits {
		s.Observe(Call{Tool: "Edit", Input: string(rune('k' + i)), Edit: true})
	}
	if out := s.Take(prof); !strings.Contains(out, "Terma check-in") || strings.Contains(out, "check-in due") {
		t.Fatalf("next turn check-in: %q", out)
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

func TestOptingBackInReinjectsCoreOnTheNextPrompt(t *testing.T) {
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
	if out := s2.Prompt(prof, "carry on please"); !strings.Contains(out, "Terma coach v8 is on") {
		t.Fatalf("re-opt-in prompt = %q", out)
	}
	if out := s2.Prompt(prof, "and the next thing"); out != "" {
		t.Fatalf("core twice = %q", out)
	}
}

func TestStateHoldsNoPromptOrCommandText(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	s.Prompt(prof, "my secret prompt about payroll")
	s.Observe(Call{Tool: "Bash", Shape: "curl secret", Input: "curl https://secret.example", Failed: true})
	data, err := os.ReadFile(s.path())
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"payroll", "secret", "curl"} {
		if strings.Contains(string(data), leak) {
			t.Fatalf("state holds %q: %s", leak, data)
		}
	}
}

func TestConcurrentObserversNudgeExactlyOnce(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	s.Start(prof)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			s.Observe(Call{Tool: "Bash", Shape: "go test", Input: "x", Failed: true})
		})
	}
	wg.Wait()
	out := s.Take(prof)
	if strings.Count(out, "`Bash` has failed") != 1 {
		t.Fatalf("want one failure nudge, got %q", out)
	}
}

func TestCommandShape(t *testing.T) {
	for in, want := range map[string]string{
		"FOO=1 go test ./x -run Y": "go test",
		"make && make lint":        "make",
		"  ls  ":                   "ls",
	} {
		if got := CommandShape(in); got != want {
			t.Errorf("CommandShape(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTurnKeepsNudgesForTheNextDelivery(t *testing.T) {
	s := open(t, t.TempDir())
	s.Start(prof)
	s.Turn("please fix the flaky login test")
	s.Turn("please fix the flaky login test")
	if out := s.Take(prof); !strings.Contains(out, "nearly the same request") {
		t.Fatalf("take = %q", out)
	}
}

func TestFailedReadsCommonResponseShapes(t *testing.T) {
	for raw, want := range map[string]bool{
		`{"exit_code":1}`:            true,
		`{"exit_code":0}`:            false,
		`{"success":false}`:          true,
		`{"is_error":true}`:          true,
		`{"status":"failed"}`:        true,
		`{"interrupted":true}`:       false,
		`{"error":"boom"}`:           true,
		`{"error":null}`:             false,
		`"plain output"`:             false,
		`{"output":"ok","status":0}`: false,
	} {
		if got := Failed([]byte(raw)); got != want {
			t.Errorf("Failed(%s) = %v", raw, got)
		}
	}
	if got := InputShape([]byte(`{"command":["bash","-lc","go test ./..."]}`)); got != "go test" {
		t.Errorf("argv shape = %q", got)
	}
}

var guideHashes = map[int]string{
	2: "67134950071a48960801a77fe44ab75fb9814fcb9e2f10ef65950c90b349fd4b",
	3: "a098c0b1a3faace2ebfc6bc8bf4cd2584126ef5c0bbf34390db9101d3883dfa0",
	4: "0e0d1955d09a9a3554c7cc3b82e5d9358a770a018828e43ed9c4450da9652feb",
	5: "c039583f6a88c13d6d5ed776b04df22b6196f342b3c38969d52bb545185cd231",
	7: "51fe39e3da11b1d30e89d4413c7d3d13138dc55854c0acb82046cc5644f748af",
	8: "0182ba45e73e5ba433a757256acb210fbdfc5083010ab1e21360fd535cbbdab3",
}

func TestEditingTheGuideBumpsItsVersion(t *testing.T) {
	sum := sha256.Sum256(guideData(t))
	if got := hex.EncodeToString(sum[:]); guideHashes[testGuide(t).Version] != got {
		t.Fatalf("coach.md changed (sha256 %s) without a version bump: bump the version so sessions pick it up, then add the new version and hash to guideHashes", got)
	}
}

func TestNoticeNamesTheDeliveredNudgeAndStatusLineKeepsItBriefly(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	s.Start(prof)
	if n := s.Notice(); n != "" {
		t.Fatalf("notice without a nudge: %q", n)
	}
	for _, in := range []string{"a", "b", "c"} {
		s.Observe(Call{Tool: "Edit", Input: in, Edit: true})
	}
	s.Take(prof)
	if n := s.Notice(); n != "Terma coach: big turn — asked the agent for a check-in" {
		t.Fatalf("bigturn notice = %q", n)
	}
	for _, in := range []string{"go test ./a", "go test ./b", "go test ./c"} {
		s.Observe(Call{Tool: "Bash", Shape: "go test", Input: in, Failed: true})
	}
	s.Take(prof)
	if n := s.Notice(); n != "Terma coach: repeated tool failures — asked the agent to change approach" {
		t.Fatalf("notice = %q", n)
	}
	if s.Take(prof); s.Notice() != "" {
		t.Fatalf("notice survived a delivery without nudges: %q", s.Notice())
	}
	if got := RecentNudge(dir, "", noEnv, prof.Harness, "sess-1", s.Now.Add(time.Minute)); got != "" {
		t.Fatalf("recent before the state dir is ready = %q", got)
	}
	if err := config.MarkStateReady(dir); err != nil {
		t.Fatal(err)
	}
	if got := RecentNudge(dir, "", noEnv, prof.Harness, "sess-1", s.Now.Add(time.Minute)); got != "coach: fail nudge" {
		t.Fatalf("recent = %q", got)
	}
	if got := RecentNudge(dir, "", noEnv, prof.Harness, "sess-1", s.Now.Add(NoticeWindow+time.Second)); got != "" {
		t.Fatalf("stale recent = %q", got)
	}
	if got := RecentNudge(dir, "", noEnv, prof.Harness, "other", s.Now); got != "" {
		t.Fatalf("other session = %q", got)
	}
	if _, err := (notifications.Command{Verb: "off"}).Run(dir, s.Now, nil, notifications.InAgent); err != nil {
		t.Fatal(err)
	}
	if got := RecentNudge(dir, "", noEnv, prof.Harness, "sess-1", s.Now.Add(time.Minute)); got != "" {
		t.Fatalf("recent after terma coach off = %q", got)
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
