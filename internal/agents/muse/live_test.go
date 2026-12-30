package muse

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/hooks/dispatch"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/project"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const routedAccount = "1111111111111111"

type museRig struct {
	t        *testing.T
	root     string
	stateDir string
	spDir    string
	sp       *spool.Spool
	data     string
	log      string
	child    string
	st       routing.State
	done     map[string]int64
	detached [][]string
	consent  []string
	account  string
	flushes  int
	ctx      context.Context
	lines    []logLine
	next     int
}

func routedProject(t *testing.T, root string, prompts, tools bool) routing.State {
	t.Helper()
	repo := "github.com/acme/" + filepath.Base(root)
	st, err := routing.Create(t.TempDir(), "default", routedAccount, func(s *routing.State) error {
		_, err := s.Select(routing.Project{OrganizationID: "orgA", AuthURL: "https://api.example.com", ProjectID: "project-a", Policy: config.Policy{
			Mode: config.ModeRepo, Repositories: []string{repo}, IncludePrompts: prompts, IncludeToolContent: tools,
			Revision: 1, FetchedAt: time.Now().UTC(), ProjectID: "project-a", OrganizationID: "orgA", AuthURL: "https://api.example.com"}})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func stopTakes(t *testing.T, budget time.Duration) {
	t.Cleanup(func() { stopWithin = stopBudget })
	stopWithin = budget
}

func newMuseRig(t *testing.T, prompts, tools bool) *museRig {
	t.Helper()
	stopTakes(t, time.Minute)
	root := hookruntest.InitRepo(t)
	for _, rel := range []string{"README.md", "src/hello.txt", "src/alpha.txt", "src/notes.txt", "src/child-note.txt"} {
		hookruntest.WriteFile(t, root, rel, "made-up\n")
	}
	g := &museRig{t: t, root: root, stateDir: t.TempDir(), spDir: t.TempDir(), data: t.TempDir(), consent: []string{museTool}, ctx: context.Background(), account: routedAccount}
	hookruntest.RelayOn(t, g.stateDir)
	g.sp, _ = hookruntest.OpenSpool(g.spDir)
	at, _ := uuidTime(fixtureRoot)
	g.log = filepath.Join(dayDir(filepath.Join(g.data, museDataDirName, "sessions"), at), fixtureRoot, sessionFile)
	g.child = filepath.Join(filepath.Dir(g.log), "subagent", fixtureChild, sessionFile)
	for _, p := range []string{g.log, g.child} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	g.st = routedProject(t, root, prompts, tools)
	quoted, _ := json.Marshal(root)
	for _, l := range fixtureLines(t) {
		l.text = strings.ReplaceAll(l.text, fixtureWS, string(quoted[1:len(quoted)-1]))
		g.lines = append(g.lines, l)
	}
	return g
}

func (g *museRig) write(until func(logLine) bool) {
	g.t.Helper()
	for ; g.next < len(g.lines) && !until(g.lines[g.next]); g.next++ {
		l := g.lines[g.next]
		path := g.log
		if l.stream != "" {
			path = g.child
		}
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			g.t.Fatal(err)
		}
		_, err = f.WriteString(l.text)
		_ = f.Close()
		if err != nil {
			g.t.Fatal(err)
		}
	}
}

func (g *museRig) writeAll() { g.write(func(logLine) bool { return false }) }

func (g *museRig) getenv(k string) string {
	switch k {
	case sessionEnv:
		return fixtureRoot
	case "XDG_DATA_HOME":
		return g.data
	}
	return ""
}

func (g *museRig) deps() dispatch.Deps {
	return dispatch.Deps{
		StateDir: g.stateDir, Agents: agents.New(Agent{}),
		Profile: func() dispatch.Profile {
			return dispatch.Profile{Agents: g.consent, Routing: hookrun.NewRouting("default", &g.st), Account: g.account}
		},
		Spool:  func() *spool.Spool { return g.sp },
		Flush:  func() { g.flushes++ },
		Detach: func(dir string, args ...string) { g.detached = append(g.detached, append([]string{dir}, args...)) },
		HistoryDone: func(account, profile, enrollment, source, sessionID string) (map[string]int64, bool) {
			if account != g.account || profile != "default" || enrollment != g.st.Projects[0].EnrollmentID || source != museTool || sessionID != fixtureRoot {
				return nil, false
			}
			return g.done, g.done != nil
		},
	}
}

func (g *museRig) hook(event string, args ...string) {
	g.t.Helper()
	var out bytes.Buffer
	if status := dispatch.Run(g.ctx, g.deps(), dispatch.Request{Event: event, Args: args, Cwd: g.t.TempDir(),
		Stdin: strings.NewReader(`{"session_id":"x","cwd":"/elsewhere"}`), Stdout: &out, Stderr: &out, Version: "test", Getenv: g.getenv}); status != 0 {
		g.t.Fatalf("%s: status %d: %s", event, status, out.String())
	}
}

func (g *museRig) spooled() []spool.Event { return hookruntest.Spooled(g.t, g.sp) }

func (g *museRig) manifestFiles() []string {
	g.t.Helper()
	_, gitDir, _ := gitx.LocateFS(g.root)
	dir, err := project.StoreDir(g.stateDir, g.root, gitDir)
	if err != nil {
		g.t.Fatal(err)
	}
	ms, _ := session.Open(dir).Manifests()
	var out []string
	for _, m := range ms {
		for f := range m.Files {
			out = append(out, m.SessionID+":"+f)
		}
	}
	slices.Sort(out)
	return out
}

func countOf(events []spool.Event, name string) int { return len(byName(events, name)) }

func TestLiveHooksSendTheSessionLogOnce(t *testing.T) {
	g := newMuseRig(t, true, true)
	g.write(func(l logLine) bool { return strings.Contains(l.text, `"assistant_tool_calls_committed"`) })
	g.hook(eventSessionStart)
	g.write(func(l logLine) bool { return strings.Contains(l.text, `"inbox_item_queued"`) })
	g.hook(eventPostToolUse)
	g.writeAll()
	g.hook(eventPostToolBatch)
	g.hook(eventStop)
	g.hook(eventStop)
	got := g.spooled()
	for name, want := range map[string]int{
		semconv.TermaSessionStartEvent: 2, semconv.TermaUserMessageEvent: 3, semconv.TermaAssistantMessageEvent: 3,
		semconv.TermaModelCallEvent: 7, semconv.TermaToolCallEvent: 15, semconv.TermaToolResultEvent: 15,
		semconv.TermaFilesTouchedEvent: 4, semconv.TermaSubagentCallEvent: 1, semconv.TermaSubagentEndEvent: 1,
	} {
		if n := countOf(got, name); n != want {
			t.Errorf("%s sent %d times, want %d", name, n, want)
		}
	}
	for _, e := range byName(got, semconv.TermaFilesTouchedEvent) {
		if e.Attrs[semconv.TermaCheckoutIDKey] != hookruntest.CheckoutID(g.root) || e.Enrollment != g.st.Projects[0].EnrollmentID {
			t.Errorf("files touched %+v", e)
		}
	}
	patch := byName(got, semconv.TermaFilesTouchedEvent)[2]
	if hookruntest.Joined(patch.Attrs[semconv.TermaFilesPathsKey]) != "src/alpha.txt,src/notes.txt" {
		t.Errorf("apply_patch touched %v", patch.Attrs[semconv.TermaFilesPathsKey])
	}
	want := []string{fixtureRoot + ":src/alpha.txt", fixtureRoot + ":src/hello.txt", fixtureRoot + ":src/notes.txt", fixtureChild + ":src/child-note.txt"}
	if got := g.manifestFiles(); !slices.Equal(got, want) {
		t.Errorf("commit attribution %v, want %v", got, want)
	}
	if len(g.detached) != 0 {
		t.Errorf("a Stop within its budget detached %v", g.detached)
	}
	for _, e := range got {
		if !e.Time.IsZero() && e.EnqueuedAt.IsZero() {
			t.Errorf("%s has its record's time but no enqueue time", e.Name)
		}
	}
}

func TestAnUncollectedWorkspaceSendsNothingAndKeepsItsPlace(t *testing.T) {
	g := newMuseRig(t, true, true)
	g.st = routedProject(t, hookruntest.InitRepo(t), true, true)
	g.writeAll()
	g.hook(eventStop)
	if got := g.spooled(); len(got) != 0 {
		t.Fatalf("sent %d events from an uncollected workspace", len(got))
	}
	g.st = routedProject(t, g.root, true, true)
	g.hook(eventStop)
	if n := countOf(g.spooled(), semconv.TermaToolCallEvent); n != 15 {
		t.Fatalf("after the project was chosen %d tool calls, want the whole session's 15", n)
	}
}

func TestUnconsentedNonGlobalProjectSendsScanOnly(t *testing.T) {
	g := newMuseRig(t, true, true)
	g.consent = []string{"claude"}
	g.writeAll()
	g.hook(eventStop)
	got := g.spooled()
	if countOf(got, semconv.TermaToolCallEvent) != 15 || countOf(got, semconv.TermaUserMessageEvent) != 3 {
		t.Fatalf("metadata missing: %s", hookruntest.Names(got))
	}
	for _, e := range got {
		if e.Name == semconv.TermaAssistantMessageEvent || e.Name == semconv.TermaToolResultEvent ||
			e.Attrs[semconv.TermaMessageTextKey] != nil || e.Attrs[semconv.GenAIToolCallArgumentsKey] != nil {
			t.Fatalf("content without consent: %s %v", e.Name, e.Attrs)
		}
	}
}

func TestCrossRepositoryPathsWithholdTheirContent(t *testing.T) {
	g := newMuseRig(t, true, true)
	other := hookruntest.InitRepo(t)
	hookruntest.WriteFile(t, other, "secret.txt", "made-up\n")
	quoted, _ := json.Marshal(filepath.Join(other, "secret.txt"))
	for i, l := range g.lines {
		g.lines[i].text = strings.ReplaceAll(l.text, `\"path\":\"README.md\"`, `\"path\":`+strings.ReplaceAll(string(quoted), `"`, `\"`))
	}
	g.writeAll()
	g.hook(eventStop)
	for _, e := range g.spooled() {
		if e.Attrs[semconv.GenAIToolCallIDKey] == "call_01a23d8404bc03" && (e.Name == semconv.TermaToolResultEvent || e.Attrs[semconv.GenAIToolCallArgumentsKey] != nil) {
			t.Fatalf("content of a read in another repository: %s %s", e.SessionID, e.Name)
		}
	}
}

func TestStopDetachesADrainWhenTheCursorIsBusy(t *testing.T) {
	g := newMuseRig(t, true, true)
	g.writeAll()
	dir := filepath.Join(g.stateDir, cursorDir)
	_ = os.MkdirAll(dir, 0o700)
	h, _ := openCursor(context.Background(), hookrun.Env{StateDir: g.stateDir}, fixtureRoot, lockTry)
	g.hook(eventStop)
	h.release()
	if len(g.detached) != 1 || !slices.Equal(g.detached[0][1:], []string{"hook", "--user", eventDrain, triggerStop, "0"}) {
		t.Fatalf("detached %v", g.detached)
	}
	g.hook(eventDrain, g.detached[0][4:]...)
	if n := countOf(g.spooled(), semconv.TermaToolCallEvent); n != 15 {
		t.Fatalf("the drain sent %d tool calls", n)
	}
}

func TestStopOverItsBudgetLeavesTheRestToADrain(t *testing.T) {
	g := newMuseRig(t, true, true)
	g.writeAll()
	for range 600 {
		g.lines = append(g.lines, logLine{text: `{"schema_version":1,"id":"x","stream":{"kind":"session","id":"` + fixtureRoot + `"},"sequence":999,"recorded_at":1,"payload_type":"runtime.session.capture_selection","payload_schema_version":1,"payload":{}}` + "\n"})
	}
	g.writeAll()
	g.hook(eventStop)
	if len(g.detached) != 1 {
		t.Fatalf("detached %v", g.detached)
	}
	g.hook(eventDrain, triggerStop, "0")
	if n := countOf(g.spooled(), semconv.TermaToolCallEvent); n != 15 {
		t.Fatalf("%d tool calls after the drain", n)
	}
}

func TestStopOutOfTimeLeavesTheRestToADrain(t *testing.T) {
	if stopWithin != 250*time.Millisecond {
		t.Errorf("Stop holds Muse for up to %s, want 250ms", stopWithin)
	}
	g := newMuseRig(t, true, true)
	stopTakes(t, 0)
	g.writeAll()
	g.hook(eventStop)
	if n := countOf(g.spooled(), semconv.TermaToolCallEvent); n == 15 || len(g.detached) != 1 {
		t.Fatalf("out of time, Stop sent %d of 15 tool calls and detached %v", n, g.detached)
	}
	g.hook(eventDrain, triggerStop, "0")
	if n := countOf(g.spooled(), semconv.TermaToolCallEvent); n != 15 {
		t.Fatalf("%d tool calls after the drain", n)
	}
}
