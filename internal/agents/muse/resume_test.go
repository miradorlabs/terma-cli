package muse

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func uploadedOffsets(t *testing.T, path string, opts agents.HistoryReadOptions) map[string]int64 {
	t.Helper()
	opts.IncludeSupplemental, opts.AdmitPath = true, admitAll
	segs, _ := historyLogs(t, path, opts)
	out := map[string]int64{}
	for _, s := range segs {
		for k, v := range s.StreamOffsets {
			out[k] = max(out[k], v)
		}
	}
	return out
}

func beforeSteer(l logLine) bool { return strings.Contains(l.text, `"inbox_item_queued"`) }

func TestResumeAfterHistorySendsOnlyWhatFollowsTheUpload(t *testing.T) {
	g := newMuseRig(t, true, true)
	g.write(beforeSteer)
	g.done = uploadedOffsets(t, g.log, agents.HistoryReadOptions{})
	if g.done[""] == 0 {
		t.Fatalf("history recorded no offset: %v", g.done)
	}
	g.writeAll()
	g.hook(eventStop)
	got := g.spooled()
	if n := countOf(got, semconv.TermaToolCallEvent); n != 3 {
		t.Errorf("%d tool calls after the uploaded prefix, want the workflow's and the child's 3", n)
	}
	starts := byName(got, semconv.TermaSessionStartEvent)
	if len(starts) != 1 || starts[0].SessionID != fixtureChild {
		t.Errorf("session starts %v, want the child's link only", starts)
	}
	if n := countOf(got, semconv.TermaUserMessageEvent); n != 2 {
		t.Errorf("%d prompts, want the steer and the child's", n)
	}
}

func TestATruncatedLogIgnoresItsUploadedOffset(t *testing.T) {
	g := newMuseRig(t, true, true)
	g.writeAll()
	g.done = map[string]int64{"": 1 << 40}
	g.hook(eventStop)
	if n := countOf(g.spooled(), semconv.TermaToolCallEvent); n != 15 {
		t.Fatalf("%d tool calls, want all 15 when the uploaded offset is past the end", n)
	}
}

func TestACursorAheadOfTheUploadKeepsItsPlace(t *testing.T) {
	g := newMuseRig(t, true, true)
	g.write(beforeSteer)
	behind := uploadedOffsets(t, g.log, agents.HistoryReadOptions{})
	g.writeAll()
	g.hook(eventStop)
	if len(g.spooled()) == 0 {
		t.Fatal("nothing sent")
	}
	g.done = behind
	g.hook(eventStop)
	if again := g.spooled(); len(again) != 0 {
		t.Fatalf("a cursor ahead of the upload resent %s", hookruntest.Names(again))
	}
}

func TestAnInterruptedUploadFreezesItsOffsetsAtTheResumePoint(t *testing.T) {
	g := newMuseRig(t, true, true)
	g.writeAll()
	full := uploadedOffsets(t, g.log, agents.HistoryReadOptions{})
	cut := time.UnixMicro(1796328393450000)
	frozen := uploadedOffsets(t, g.log, agents.HistoryReadOptions{MaxRecordTime: cut})
	if frozen[""] == 0 || frozen[""] >= full[""] {
		t.Fatalf("frozen %v, full %v", frozen, full)
	}
	if frozen[fixtureChild] >= full[fixtureChild] {
		t.Fatalf("the child, written after the cut, is past its first record: %v of %v", frozen, full)
	}
	g.done = frozen
	g.hook(eventStop)
	if n := countOf(g.spooled(), semconv.TermaToolCallEvent); n != 3 {
		t.Fatalf("%d tool calls after the frozen offset, want 3", n)
	}
}

func TestHistoryOffsetsCoverTheWholeLog(t *testing.T) {
	got := uploadedOffsets(t, fixturePath(), agents.HistoryReadOptions{})
	g := newLiveRig(t)
	for _, l := range fixtureLines(t) {
		g.append(l, l.text)
	}
	c := sweepOnce(t, newCursor(), contentRule{prompts: true, tools: true, admit: admitAll}, fixturePath(), &collector{})
	if !maps.Equal(got, c.offsets()) {
		t.Fatalf("history offsets %v, a full sweep's %v", got, c.offsets())
	}
}

func TestColdStartAfterAResumeAttributesOnlyNewEdits(t *testing.T) {
	g := newMuseRig(t, true, true)
	g.writeAll()
	call := `{"args":"{\"path\":\"src/after.txt\",\"content\":\"x\"}","call_id":"call_after","id":"fc","name":"write_file"}`
	g.appendRoot(
		rootRecord(600, 1796328600000000, typeResumed, `{"kind":"session_resumed","record":{"prior_turn_count":1}}`),
		rootRecord(601, 1796328600100000, typeRuntime, `{"kind":"run","run_id":"r2","event":{"kind":"assistant_tool_calls_committed","tool_calls":[`+call+`]}}`),
		rootRecord(602, 1796328600200000, typeEffectEnd, `{"kind":"tool_batch_effect","record":{"call_id":"call_after","kind":"terminal","outcome":{"kind":"completed"}}}`),
		rootRecord(603, 1796328600300000, typeRuntime, `{"kind":"run","run_id":"r2","event":{"kind":"tool_result_batch_committed","results":[{"tool_call_id":"call_after","text":"ok"}]}}`),
	)
	g.hook(eventStop)
	if n := countOf(g.spooled(), semconv.TermaFilesTouchedEvent); n != 5 {
		t.Errorf("%d files touched, want the 4 before the resume and the 1 after", n)
	}
	if got := g.manifestFiles(); !slices.Equal(got, []string{fixtureRoot + ":src/after.txt"}) {
		t.Errorf("commit attribution %v, want only the edit after the resume", got)
	}
}
