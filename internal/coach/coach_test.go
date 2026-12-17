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
	if _, err := (notifications.Command{Verb: "on"}).Run(dir, at, false, notifications.InAgent); err != nil {
		t.Fatal(err)
	}
}

func open(t *testing.T, dir string) Session {
	t.Helper()
	optIn(t, dir, time.Unix(1_799_000_000, 0))
	s, ok := Open(dir, func(string) string { return "" }, prof.Harness, "sess-1", time.Unix(1_800_000_000, 0))
	if !ok {
		t.Fatal("Open refused a valid session")
	}
	return s
}

func TestEmbeddedDocParsesWithEverySectionAndSmallCore(t *testing.T) {
	d := Embedded()
	if d.Version < 1 {
		t.Fatalf("version = %d", d.Version)
	}
	for _, name := range Sections {
		if d.Section(name) == "" {
			t.Errorf("section %s empty", name)
		}
	}
	core := render(d, prof, SectionCore)
	if len(core) >= CoreLimit {
		t.Errorf("core is %d chars", len(core))
	}
	for _, brand := range []string{"**Terma suggestion", "**Terma tip", "**Terma check-in:**", "RULES.md", "terma off"} {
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

func liveDoc(version string, core string) []byte {
	return []byte(strings.Replace(strings.Replace(string(embedded), "version: 1 -->", "version: "+version+" -->", 1),
		"<!-- section: core -->\n", "<!-- section: core -->\n"+core+"\n", 1))
}

func TestLoadFallsBackToEmbeddedWhenLiveIsMissingOrCorrupt(t *testing.T) {
	dir := t.TempDir()
	if got := Load(dir); got.Version != Embedded().Version {
		t.Fatalf("missing live: version %d", got.Version)
	}
	if err := os.MkdirAll(dir+"/coach", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(LivePath(dir), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := Load(dir); got.Version != Embedded().Version {
		t.Fatalf("corrupt live: version %d", got.Version)
	}
	if err := WriteLive(dir, []byte("garbage")); err == nil {
		t.Fatal("WriteLive accepted a broken doc")
	}
	if err := WriteLive(dir, liveDoc("7", "LIVE7")); err != nil {
		t.Fatal(err)
	}
	if got := Load(dir); got.Version != 7 || !strings.Contains(got.Section(SectionCore), "LIVE7") {
		t.Fatalf("live doc not read: %d", got.Version)
	}
}

func TestSyncWritesOnlyWhenEmbeddedIsNewer(t *testing.T) {
	dir := t.TempDir()
	if wrote, err := Sync(dir); err != nil || !wrote {
		t.Fatalf("first sync wrote=%v err=%v", wrote, err)
	}
	if wrote, _ := Sync(dir); wrote {
		t.Fatal("second sync rewrote an up-to-date doc")
	}
	if err := WriteLive(dir, liveDoc("9", "NEWER")); err != nil {
		t.Fatal(err)
	}
	if wrote, _ := Sync(dir); wrote {
		t.Fatal("sync downgraded a newer live doc")
	}
}

func TestStartInjectsCoreAndPromptDoesNotRepeatIt(t *testing.T) {
	s := open(t, t.TempDir())
	if out := s.Start(prof); !strings.Contains(out, "Terma coach v1 is on") {
		t.Fatalf("start: %q", out)
	}
	if out := s.Prompt(prof, "fix the build please"); out != "" {
		t.Fatalf("prompt repeated core: %q", out)
	}
}

func TestPromptInjectsCoreWhenStartNeverRan(t *testing.T) {
	s := open(t, t.TempDir())
	if out := s.Prompt(prof, "hello there friend"); !strings.Contains(out, "Terma coach v1 is on") {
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
	if out := s.Prompt(prof, "carry on with the task"); !strings.Contains(out, "Terma coach v1 is on") {
		t.Fatalf("after compaction: %q", out)
	}
	if out := s.Prompt(prof, "and then the next bit"); out != "" {
		t.Fatalf("re-injected twice: %q", out)
	}
}

func TestVersionChangeReinjectsOnce(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	s.Start(prof)
	if err := WriteLive(dir, liveDoc("2", "V2CORE")); err != nil {
		t.Fatal(err)
	}
	out := s.Prompt(prof, "next prompt in the session")
	if !strings.HasPrefix(out, "Terma coach updated to v2.") || !strings.Contains(out, "V2CORE") {
		t.Fatalf("update: %q", out)
	}
	if out := s.Prompt(prof, "another prompt in the session"); out != "" {
		t.Fatalf("update announced twice: %q", out)
	}
	if err := WriteLive(dir, liveDoc("3", "V3CORE")); err != nil {
		t.Fatal(err)
	}
	if out := s.Take(prof); !strings.HasPrefix(out, "Terma coach updated to v3.") {
		t.Fatalf("mid-turn update for harnesses without a prompt hook: %q", out)
	}
}

func TestRepeatedFailuresNudgeOncePerPattern(t *testing.T) {
	s := open(t, t.TempDir())
	s.Start(prof)
	fail := Call{Tool: "Bash", Shape: "go test", Input: "go test ./a", Failed: true}
	s.Observe(fail, Call{Tool: "Read", Input: "x"}, fail)
	if out := s.Take(prof); out != "" {
		t.Fatalf("nudged below threshold: %q", out)
	}
	s.Observe(Call{Tool: "Bash", Shape: "go test", Input: "go test ./b", Failed: true})
	out := s.Take(prof)
	if !strings.Contains(out, "Terma coach: `Bash` has failed 3 times") || !strings.Contains(out, "fixing repeated tool failures") {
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
	if !strings.Contains(out, "has failed 3 times") || strings.Contains(out, "fixing repeated tool failures") {
		t.Fatalf("second pattern should nudge without repeating the section: %q", out)
	}
}

func TestIdenticalCallsInARowNudgeLoop(t *testing.T) {
	s := open(t, t.TempDir())
	s.Start(prof)
	c := Call{Tool: "Edit", Input: "same edit"}
	s.Observe(c, c, c)
	if out := s.Take(prof); !strings.Contains(out, "the same `Edit` call has run 3 times in a row") || !strings.Contains(out, "breaking a loop") {
		t.Fatalf("loop: %q", out)
	}
}

func TestRepeatedPromptInjectsLoopsSection(t *testing.T) {
	s := open(t, t.TempDir())
	s.Start(prof)
	s.Prompt(prof, "Please fix the login redirect")
	out := s.Prompt(prof, "please   fix the login redirect ")
	if !strings.Contains(out, "nearly the same request") || !strings.Contains(out, "breaking a loop") {
		t.Fatalf("repeat prompt: %q", out)
	}
	if out := s.Prompt(prof, "yes"); out != "" {
		t.Fatalf("short prompt: %q", out)
	}
}

func TestBigTurnInjectsCheckInsOncePerSession(t *testing.T) {
	s := open(t, t.TempDir())
	s.Start(prof)
	for i := range BigTurnEdits {
		s.Observe(Call{Tool: "Edit", Input: string(rune('a' + i)), Edit: true})
	}
	out := s.Take(prof)
	if !strings.Contains(out, "check-in due") || !strings.Contains(out, "prompt habits") {
		t.Fatalf("big turn: %q", out)
	}
	s.Prompt(prof, "now the next big job")
	for i := range BigTurnEdits {
		s.Observe(Call{Tool: "Edit", Input: string(rune('k' + i)), Edit: true})
	}
	if out := s.Take(prof); out != "" {
		t.Fatalf("check-ins twice: %q", out)
	}
}

func TestOffPhraseInjectsOffSwitchSection(t *testing.T) {
	s := open(t, t.TempDir())
	s.Start(prof)
	if out := s.Prompt(prof, "OK, stop coaching me now"); !strings.Contains(out, "off switch") {
		t.Fatalf("off phrase: %q", out)
	}
}

func TestCoachFollowsTheNotificationsOptIn(t *testing.T) {
	dir := t.TempDir()
	now := time.Unix(1_800_000_000, 0)
	none := func(string) string { return "" }
	if _, ok := Open(dir, none, "h", "sess-1", now); ok {
		t.Fatal("coach on before opt-in")
	}
	optIn(t, dir, now)
	if _, ok := Open(dir, none, "h", "sess-1", now); !ok {
		t.Fatal("coach off after opt-in")
	}
	if _, ok := Open(dir, func(k string) string {
		if k == OffEnv {
			return "off"
		}
		return ""
	}, "h", "sess-1", now); ok {
		t.Fatal("TERMA_COACH=off ignored")
	}
	if _, ok := Open(dir, none, "h", "../evil", now); ok {
		t.Fatal("unsafe session id accepted")
	}
	if _, err := (notifications.Command{Verb: "snooze", Snooze: "1h"}).Run(dir, now, false, notifications.InAgent); err != nil {
		t.Fatal(err)
	}
	if _, ok := Open(dir, none, "h", "sess-1", now); ok {
		t.Fatal("coach on while snoozed")
	}
	if _, ok := Open(dir, none, "h", "sess-1", now.Add(2*time.Hour)); !ok {
		t.Fatal("coach still off after the snooze ended")
	}
	if _, err := (notifications.Command{Verb: "off"}).Run(dir, now, false, notifications.InAgent); err != nil {
		t.Fatal(err)
	}
	if _, ok := Open(dir, none, "h", "sess-1", now); ok {
		t.Fatal("coach on after opt-out")
	}
}

func TestOptingBackInReinjectsCoreOnTheNextPrompt(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	s.Start(prof)
	if _, err := (notifications.Command{Verb: "off"}).Run(dir, s.Now, false, notifications.InAgent); err != nil {
		t.Fatal(err)
	}
	later := s.Now.Add(time.Hour)
	optIn(t, dir, later)
	s2, ok := Open(dir, func(string) string { return "" }, prof.Harness, "sess-1", later)
	if !ok {
		t.Fatal("not on after opting back in")
	}
	if out := s2.Prompt(prof, "carry on please"); !strings.Contains(out, "Terma coach v1 is on") {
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

var guideHashes = map[int]string{1: "c661d3c2290010a1227bf8f4e9047a30563a5eff4d7a592414d61e7f59a5d944"}

func TestEditingTheGuideBumpsItsVersion(t *testing.T) {
	sum := sha256.Sum256(embedded)
	if got := hex.EncodeToString(sum[:]); guideHashes[Embedded().Version] != got {
		t.Fatalf("coach.md changed (sha256 %s) without a version bump: raise the version line so Sync reaches running machines, then add the new version and hash to guideHashes", got)
	}
}

func TestCorrectionPromptInjectsPromptHabitsOnce(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	s.Start(prof)
	if out := s.Prompt(prof, "Fix the retry logic in the webhook"); out != "" {
		t.Fatalf("plain prompt = %q", out)
	}
	out := s.Prompt(prof, "No, the other file. As I said, it's retry.go")
	if !strings.Contains(out, "looks like a correction") || !strings.Contains(out, "prompt habits") {
		t.Fatalf("correction = %q", out)
	}
	if out := s.Prompt(prof, "I told you, WRONG FILE again"); out != "" {
		t.Fatalf("second correction = %q", out)
	}
	data, err := os.ReadFile(s.path())
	if err != nil || strings.Contains(string(data), "retry") || strings.Contains(string(data), "webhook") {
		t.Fatalf("state holds prompt text: %s %v", data, err)
	}
}

func TestCorrectionPhrases(t *testing.T) {
	for in, want := range map[string]bool{
		"like i said, use the staging db": true,
		"i already tried that":            true,
		"not that file":                   true,
		"no, that's fine, ship it":        false,
		"please add tests":                false,
	} {
		if got := correction(normalize(in)); got != want {
			t.Errorf("correction(%q) = %v", in, got)
		}
	}
}
