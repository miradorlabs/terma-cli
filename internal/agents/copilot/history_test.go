package copilot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func fxBasic(cwd string) *fxJournal {
	j := (&fxJournal{}).start(fxSession, cwd).git(cwd, "acme/app", "github.com")
	return j.user("i1", "p1", "PROMPT-ONE").turn("i1").usage(fxSession, 1, "call-1", "user", 100, 5).reply("i1", "p1", "call-1", "REPLY-ONE", nil)
}

func TestCopilotHistoryDiscovery(t *testing.T) {
	home := fxHome(t)
	cwd := t.TempDir()
	dir := fxWrite(t, home, fxSession, fxBasic(cwd), map[string]any{"id": fxSession, "cwd": cwd})
	fxWrite(t, home, fxOther, nil, map[string]any{"id": fxOther})
	if err := os.MkdirAll(filepath.Join(home, "session-state", ".session-operation-locks"), 0o755); err != nil {
		t.Fatal(err)
	}
	fxFile(t, filepath.Join(dir, ".workspace-fork.lock"), "")
	files, err := Agent{}.DiscoverHistory(context.Background(), agents.HistoryDiscoverOptions{})
	if err != nil || len(files) != 1 {
		t.Fatalf("discovered %+v (%v), want the one session with a journal", files, err)
	}
	f := files[0]
	if f.SessionID != fxSession || f.Path != filepath.Join(dir, copilotEventsName) || !slices.Equal(f.ExtraPaths, []string{filepath.Join(dir, copilotWorkspaceName)}) ||
		f.CompanionReadError != "" || f.Active || f.ModTime.IsZero() {
		t.Fatalf("file = %+v", f)
	}
	now := fxBase.Add(time.Hour + time.Minute)
	files, _ = Agent{}.DiscoverHistory(context.Background(), agents.HistoryDiscoverOptions{Now: now, ActiveWindow: time.Hour, Since: now})
	if !files[0].Active || !files[0].OutsideSince {
		t.Errorf("recent session not active or outside since: %+v", files[0])
	}
	fxFile(t, filepath.Join(dir, "inuse.999999999.lock"), "999999999\n")
	if files, _ = (Agent{}).DiscoverHistory(context.Background(), agents.HistoryDiscoverOptions{}); files[0].Active {
		t.Error("a dead process's lock marked the session active")
	}
	fxFile(t, filepath.Join(dir, "inuse."+strconv.Itoa(os.Getpid())+".lock"), strconv.Itoa(os.Getpid())+"\n")
	if files, _ = (Agent{}).DiscoverHistory(context.Background(), agents.HistoryDiscoverOptions{}); !files[0].Active {
		t.Error("a live process's lock did not mark the session active")
	}
}

func TestCopilotHistorySkipsSymlinksAndFailsClosedOnBrokenCompanions(t *testing.T) {
	cwd := t.TempDir()
	cases := []struct {
		name    string
		setup   func(t *testing.T, home, dir string)
		want    int
		unreadL bool
	}{
		{"symlinked session folder", func(t *testing.T, home, dir string) {
			moved := filepath.Join(t.TempDir(), "real")
			if err := os.Rename(dir, moved); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(moved, dir); err != nil {
				t.Fatal(err)
			}
		}, 0, false},
		{"symlinked journal", func(t *testing.T, home, dir string) { fxRelink(t, filepath.Join(dir, copilotEventsName)) }, 0, false},
		{"symlinked workspace", func(t *testing.T, home, dir string) { fxRelink(t, filepath.Join(dir, copilotWorkspaceName)) }, 0, false},
		{"workspace naming another session", func(t *testing.T, home, dir string) {
			fxFile(t, filepath.Join(dir, copilotWorkspaceName), "id: "+fxOther+"\n")
		}, 0, false},
		{"corrupt workspace", func(t *testing.T, home, dir string) {
			fxFile(t, filepath.Join(dir, copilotWorkspaceName), "id: [unclosed\n")
		}, 1, true},
		{"missing journal link predecessor", func(t *testing.T, home, dir string) { fxLink(t, dir, "events.0.jsonl", fxSession, false) }, 1, true},
		{"journal link naming another session", func(t *testing.T, home, dir string) { fxLink(t, dir, "events.0.jsonl", fxOther, true) }, 1, true},
		{"symlinked journal link predecessor", func(t *testing.T, home, dir string) {
			fxLink(t, dir, "events.0.jsonl", fxSession, true)
			fxRelink(t, filepath.Join(dir, "events.0.jsonl"))
		}, 1, true},
		{"malformed journal link", func(t *testing.T, home, dir string) {
			body, _ := os.ReadFile(filepath.Join(dir, copilotEventsName))
			fxFile(t, filepath.Join(dir, copilotEventsName), `{"type":"session.journal_link","data":{"previousFile":7}}`+"\n"+string(body))
		}, 1, true},
		{"journal link escaping the folder", func(t *testing.T, home, dir string) { fxLink(t, dir, "../events.0.jsonl", fxSession, false) }, 1, true},
		{"detached child", func(t *testing.T, home, dir string) {
			j := (&fxJournal{}).ev("session.start", map[string]any{"sessionId": fxSession, "detachedFromSpawningParentSessionId": fxOther, "context": map[string]any{"cwd": cwd}})
			fxFile(t, filepath.Join(dir, copilotEventsName), j.text())
		}, 1, true},
		{"detached child in a rotated journal", func(t *testing.T, home, dir string) {
			fxLink(t, dir, "events.0.jsonl", fxSession, true)
			j := (&fxJournal{}).ev("session.start", map[string]any{"sessionId": fxSession, "detachedFromSpawningParentSessionId": fxOther, "context": map[string]any{"cwd": cwd}})
			fxFile(t, filepath.Join(dir, "events.0.jsonl"), j.text())
		}, 1, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := fxHome(t)
			dir := fxWrite(t, home, fxSession, fxBasic(cwd), map[string]any{"id": fxSession, "cwd": cwd})
			tc.setup(t, home, dir)
			files, err := Agent{}.DiscoverHistory(context.Background(), agents.HistoryDiscoverOptions{Now: fxBase.Add(48 * time.Hour), ActiveWindow: time.Hour})
			if err != nil || len(files) != tc.want {
				t.Fatalf("discovered %+v (%v)", files, err)
			}
			if tc.want == 1 && ((files[0].CompanionReadError != "") != tc.unreadL || tc.unreadL && (!files[0].ModTime.IsZero() || files[0].ExtraPaths != nil)) {
				t.Errorf("file = %+v", files[0])
			}
		})
	}
}

func fxRelink(t *testing.T, path string) {
	t.Helper()
	moved := filepath.Join(t.TempDir(), filepath.Base(path))
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, path); err != nil {
		t.Fatal(err)
	}
}

func fxLink(t *testing.T, dir, prev, sessionID string, writePrev bool) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(dir, copilotEventsName))
	if err != nil {
		t.Fatal(err)
	}
	link := (&fxJournal{}).ev("session.journal_link", map[string]any{"previousFile": prev, "sessionId": sessionID, "version": 1})
	fxFile(t, filepath.Join(dir, copilotEventsName), link.text()+string(body))
	if writePrev {
		fxFile(t, filepath.Join(dir, prev), (&fxJournal{}).start(fxSession, "/nowhere").text())
	}
}

func TestCopilotDiscoveryReadsHeadersAcrossBufferBoundaries(t *testing.T) {
	home := fxHome(t)
	padding := strings.Repeat("x", 12<<10)
	checkpoint := `{"checkpoint":true,"type":"session.start","data":{"text":"` + padding + `"}}` + "\n"
	link := (&fxJournal{}).ev("session.journal_link", map[string]any{"padding": padding, "previousFile": "events.1.jsonl", "sessionId": fxSession})
	dir := fxWrite(t, home, fxSession, nil, nil)
	fxFile(t, filepath.Join(dir, copilotEventsName), checkpoint+link.text())
	previous := filepath.Join(dir, "events.1.jsonl")
	fxFile(t, previous, fxBasic(t.TempDir()).text())
	files, err := (Agent{}).DiscoverHistory(t.Context(), agents.HistoryDiscoverOptions{})
	if err != nil || len(files) != 1 || files[0].CompanionReadError != "" || !slices.Contains(files[0].ExtraPaths, previous) {
		t.Fatalf("lost journal link: %+v err=%v", files, err)
	}
	start := `{"type":"session.start","data":{"text":"` + padding + `","detachedFromSpawningParentSessionId":"` + fxOther + `"}}`
	fxFile(t, previous, checkpoint+start)
	files, err = (Agent{}).DiscoverHistory(t.Context(), agents.HistoryDiscoverOptions{})
	if err != nil || len(files) != 1 || files[0].CompanionReadError == "" {
		t.Fatalf("missed detached child: %+v err=%v", files, err)
	}
}

func TestCopilotHistoryRotatedJournalSkipsCheckpointsAndRejectsHugeLines(t *testing.T) {
	home := fxHome(t)
	cwd := t.TempDir()
	old := (&fxJournal{}).start(fxSession, cwd).git(cwd, "acme/app", "github.com").user("i1", "p1", "OLD-PROMPT").turn("i1").
		usage(fxSession, 1, "call-1", "user", 10, 1).reply("i1", "p1", "call-1", "OLD-REPLY", nil)
	cur := (&fxJournal{n: 100}).ev("session.journal_link", map[string]any{"previousFile": "events.1.jsonl", "sessionId": fxSession, "version": 1})
	for _, l := range old.lines {
		cur.lines = append(cur.lines, strings.Replace(l, `{"data"`, `{"checkpoint":true,"data"`, 1))
	}
	cur.user("i2", "p2", "NEW-PROMPT").turn("i2").usage(fxSession, 2, "call-2", "user", 20, 2).reply("i2", "p2", "call-2", "NEW-REPLY", nil)
	dir := fxWrite(t, home, fxSession, cur, map[string]any{"id": fxSession, "cwd": cwd})
	fxFile(t, filepath.Join(dir, "events.1.jsonl"), old.text())
	segs, err := fxRead(t, fxSession)
	spans, _ := fxAll(segs)
	if err != nil || len(segs) != 2 || len(fxNamed(spans, "chat")) != 2 {
		t.Fatalf("segments %d, chats %d (%v), want one chat per turn and no checkpoint replays", len(segs), len(fxNamed(spans, "chat")), err)
	}
	files, _ := Agent{}.DiscoverHistory(context.Background(), agents.HistoryDiscoverOptions{})
	if !slices.Contains(files[0].ExtraPaths, filepath.Join(dir, "events.1.jsonl")) {
		t.Errorf("extra paths %v miss the rotated journal", files[0].ExtraPaths)
	}
	fxFile(t, filepath.Join(dir, copilotEventsName), cur.text()+`{"type":"user.message","data":{"content":"`+strings.Repeat("x", copilotLineMax)+`"}}`+"\n")
	err = Agent{}.ReadHistory(context.Background(), files[0], agents.HistoryReadOptions{}, func(agents.HistorySegment) error { return nil })
	if !errors.Is(err, errCopilotLineTooLong) {
		t.Errorf("oversized line: %v", err)
	}
}

func TestCopilotHistoryUsageDedupePairingAndLegacyFallback(t *testing.T) {
	home := fxHome(t)
	cwd := t.TempDir()
	j := fxBasic(cwd)
	j.usage(fxSession, 1, "call-1", "user", 100, 5)
	j.turn("i1").usage(fxSession, 2, "call-1", "agent", 50, 3).reply("i1", "p1", "call-1", "SAME-ID-REPLY", nil)
	j.usage(fxOther, 9, "foreign", "agent", 999, 9)
	j.user("i2", "p2", "LEGACY-PROMPT").turn("i2").reply("i2", "p2", "legacy-1", "PART-A ", nil)
	j.ev("assistant.message", map[string]any{"messageId": "m-x", "model": "claude-sonnet-4", "content": "PART-B", "interactionId": "i2", "apiCallId": "legacy-1", "outputTokens": 7})
	j.ev("assistant.message", map[string]any{"messageId": "synthetic", "content": "", "toolRequests": []any{}})
	j.usage(fxSession, 3, "compact-1", "agent", 30, 1, func(m map[string]any) {
		m["data"].(map[string]any)["usage"].(map[string]any)["interactionType"] = "conversation-compaction"
	})
	fxWrite(t, home, fxSession, j, map[string]any{"id": fxSession, "cwd": cwd})
	segs, err := fxRead(t, fxSession)
	if err != nil {
		t.Fatal(err)
	}
	spans, _ := fxAll(segs)
	chats := fxNamed(spans, "chat")
	var ins []string
	for _, c := range chats {
		v, ok := fxAttr(c.GetAttributes(), "gen_ai.usage.input_tokens")
		out, _ := fxAttr(c.GetAttributes(), "gen_ai.usage.output_tokens")
		ins = append(ins, strconv.FormatBool(ok)+":"+strconv.FormatInt(v.GetIntValue(), 10)+"/"+strconv.FormatInt(out.GetIntValue(), 10)+":"+fxStr(c.GetAttributes(), "github.copilot.initiator"))
	}
	want := []string{"true:100/5:user", "true:50/3:agent", "false:0/7:user", "true:30/1:agent"}
	if !slices.Equal(ins, want) {
		t.Fatalf("chats = %v, want %v", ins, want)
	}
	if one, two := fxStr(chats[0].GetAttributes(), "gen_ai.output.messages"), fxStr(chats[1].GetAttributes(), "gen_ai.output.messages"); !strings.Contains(one, "REPLY-ONE") ||
		strings.Contains(one, "SAME-ID-REPLY") || !strings.Contains(two, "SAME-ID-REPLY") {
		t.Errorf("replies sharing a call id merged: %q / %q", one, two)
	}
	if got := fxStr(chats[2].GetAttributes(), "gen_ai.output.messages"); !strings.Contains(got, "PART-A PART-B") {
		t.Errorf("legacy chunks not joined: %s", got)
	}
}

func TestCopilotHistoryPromptSelection(t *testing.T) {
	home := fxHome(t)
	cwd := t.TempDir()
	j := (&fxJournal{}).start(fxSession, cwd).git(cwd, "acme/app", "github.com")
	for i, src := range []string{"", "user", "command-review", "schedule-daily", "autopilot-objective", "autopilot", "agent-xyz"} {
		inter, msg := "s"+strconv.Itoa(i), "sp"+strconv.Itoa(i)
		j.user(inter, msg, "SRC-"+strconv.Itoa(i), map[string]any{"source": src}).turn(inter).usage(fxSession, 10+i, "s-call-"+strconv.Itoa(i), "user", 1, 1).
			reply(inter, msg, "s-call-"+strconv.Itoa(i), "", nil)
	}
	j.user("c1", "cp", "CONT", map[string]any{"isAutopilotContinuation": true}).turn("c1").usage(fxSession, 30, "c-call", "user", 1, 1).reply("c1", "", "c-call", "", nil)
	j.user("st", "fixA", "Fix A").turn("st").usage(fxSession, 40, "st-1", "user", 1, 1).reply("st", "fixA", "st-1", "", nil)
	j.user("st", "fixB", "Also fix B", map[string]any{"delivery": "steering"}).turn("st").usage(fxSession, 41, "st-2", "user", 1, 1).reply("st", "fixB", "st-2", "", nil)
	j.user("bt", "b1", "BATCH-ONE").user("bt", "b2", "BATCH-TWO").turn("bt").usage(fxSession, 50, "bt-1", "user", 1, 1).reply("bt", "b2", "bt-1", "", nil)
	j.user("at", "att", "").turn("at").usage(fxSession, 60, "at-1", "user", 1, 1).reply("at", "att", "at-1", "", nil)
	fxWrite(t, home, fxSession, j, map[string]any{"id": fxSession, "cwd": cwd})
	segs, err := fxRead(t, fxSession)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range segs {
		for _, c := range fxNamed(fxSpans(s), "chat") {
			got = append(got, fxStr(c.GetAttributes(), "github.copilot.initiator")+"="+fxStr(c.GetAttributes(), "gen_ai.input.messages"))
		}
	}
	msg := func(texts ...string) string {
		return "user=" + messagesJSON("user", strings.Join(texts, ""))
	}
	want := []string{msg("SRC-0"), msg("SRC-1"), msg("SRC-2"), msg("SRC-3"), msg("SRC-4"), "agent=", "agent=", "agent=", msg("Fix A"), msg("Also fix B"),
		msg("BATCH-TWO"), "user="}
	if !slices.Equal(got, want) {
		t.Errorf("chats:\n got %q\nwant %q", got, want)
	}
}

func TestCopilotHistoryProviderNeverCallsBYOKGitHub(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		u    *cpUsage
		byok string
		want string
	}{
		{&cpUsage{IsByok: &no}, "anthropic", "github"},
		{&cpUsage{IsByok: &yes, ModelProvider: "anthropic"}, "", "anthropic"},
		{&cpUsage{IsByok: &yes, ModelProvider: "other", ProviderType: "google"}, "", "google"},
		{&cpUsage{IsByok: &yes}, "", "byok"},
		{&cpUsage{}, "anthropic", "anthropic"},
		{nil, "", "github"},
	} {
		if got := providerName(tc.u, tc.byok); got != tc.want {
			t.Errorf("providerName(%+v, %q) = %q, want %q", tc.u, tc.byok, got, tc.want)
		}
	}
	if byokSurface("anthropic:byok:search:agent=") != "anthropic" || byokSurface("capi:search:agent=") != "" {
		t.Error("tool baseline surface not read")
	}
}

func TestCopilotHistorySessionErrorNeedsDispatchEvidence(t *testing.T) {
	home := fxHome(t)
	cwd := t.TempDir()
	j := (&fxJournal{}).start(fxSession, cwd).git(cwd, "acme/app", "github.com").user("i1", "p1", "hi").turn("i1")
	j.ev("session.error", map[string]any{"errorCode": "no_account", "errorType": "authentication", "statusCode": 401})
	j.ev("session.error", map[string]any{"errorCode": "ai_credit_soft_cap_exhausted", "errorType": "session_limits", "providerCallId": "x"})
	j.ev("session.error", map[string]any{"errorType": "query", "message": "boom"})
	j.ev("session.error", map[string]any{"errorType": "query", "statusCode": 500, "serviceRequestId": "svc-1"})
	fxWrite(t, home, fxSession, j, map[string]any{"id": fxSession, "cwd": cwd})
	segs, err := fxRead(t, fxSession)
	if err != nil {
		t.Fatal(err)
	}
	chats := fxNamed(fxSpans(segs[0]), "chat")
	if len(chats) != 1 || fxStr(chats[0].GetAttributes(), "error.type") != "query" || chats[0].GetStatus().GetCode() != tracepb.Status_STATUS_CODE_ERROR {
		t.Fatalf("chats = %v, want the one dispatched failure", chats)
	}
}
