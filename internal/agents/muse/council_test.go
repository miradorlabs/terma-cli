package muse

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func beforeResults(l logLine) bool { return strings.Contains(l.text, `"tool_result_batch_committed"`) }

func TestAnotherAccountNeverGetsArgumentsSavedForTheFirst(t *testing.T) {
	g := newMuseRig(t, true, true)
	g.write(beforeResults)
	g.hook(eventSessionStart)
	if c := g.cursor(); c.Streams[""] == nil || len(c.Streams[""].Calls) == 0 || c.Streams[""].Calls["call_01a23d8404bc05"].Args == "" {
		t.Fatalf("no arguments saved for the pending calls: %+v", c.Streams[""])
	}
	g.spooled()
	g.account = "2222222222222222"
	g.writeAll()
	g.hook(eventStop)
	for _, e := range g.spooled() {
		id, _ := e.Attrs[semconv.GenAIToolCallIDKey].(string)
		if e.SessionID == fixtureRoot && strings.HasPrefix(id, "call_01a23d8404bc") {
			t.Fatalf("account %s got %s for call %s, saved under %s", e.Account, e.Name, id, routedAccount)
		}
	}
}

func TestAChildBoundBeforeTheUploadIsLinkedAgainBeforeItsNewRecords(t *testing.T) {
	g := newMuseRig(t, true, true)
	g.write(func(l logLine) bool { return strings.Contains(l.text, `"model_completed"`) && l.stream == fixtureChild })
	g.done = uploadedOffsets(t, g.log, agents.HistoryReadOptions{})
	if g.done[fixtureChild] == 0 {
		t.Fatalf("the child was not part of the upload: %v", g.done)
	}
	g.writeAll()
	g.hook(eventSessionStart)
	got := g.spooled()
	link := -1
	for i, e := range got {
		if e.SessionID != fixtureChild {
			continue
		}
		if e.Name == semconv.TermaSessionStartEvent {
			link = i
			if e.Attrs[semconv.TermaSessionParentIDKey] != fixtureRoot || !e.Time.Equal(time.UnixMicro(1796328438391827).UTC()) {
				t.Errorf("link %+v", e)
			}
		} else if link < 0 {
			t.Fatalf("%s for the child before its link", e.Name)
		}
	}
	if link < 0 {
		t.Fatal("no link before the child's new records")
	}
}

func TestStopLeavesAColdScanPastItsBudgetToADrain(t *testing.T) {
	g := newMuseRig(t, true, true)
	g.writeAll()
	if pre := prescan(g.log, true, time.Now().Add(-time.Second)); pre.complete {
		t.Fatal("a scan past its deadline reported complete")
	}
	if pre := prescan(g.log, true, time.Time{}); !pre.complete || !pre.found || pre.branch != "main" {
		t.Fatalf("scan %+v", pre)
	}
	env := hookrun.Env{StateDir: g.stateDir, Getenv: g.getenv, Account: g.account, Routing: hookrun.NewRouting("default", &g.st), Spool: g.sp}
	run, busy := beginRun(context.Background(), env, fixtureRoot, lockTry, time.Now().Add(-time.Second))
	if run != nil || !busy {
		t.Fatalf("a cold start past its budget ran inline (busy %v)", busy)
	}
	if c := g.cursor(); c.Primed {
		t.Fatal("primed without a complete scan")
	}
}

func TestStopFlushesWhatItSentEvenAfterAnEarlierUnparkFlushed(t *testing.T) {
	g := newMuseRig(t, true, true)
	g.writeAll()
	g.hook(eventSessionStart)
	env := hookrun.Env{StateDir: g.stateDir, Cwd: g.root, Account: g.account, Routing: hookrun.NewRouting("default", &g.st)}
	r, err := env.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !env.EmitFor(r, spool.Event{Name: "parked", SessionID: "s"}) {
		t.Fatal("not parked")
	}
	g.appendRoot(rootRecord(700, 1796328700000000, typeRuntime, `{"kind":"run","run_id":"r3","event":{"kind":"started","prompt":"late"}}`))
	g.flushes = 0
	g.hook(eventStop)
	if g.flushes != 2 {
		t.Fatalf("Stop flushed %d times; want once for the unparked event and once after its own records", g.flushes)
	}
	if names := hookruntest.Names(g.spooled()); !strings.Contains(names, semconv.TermaUserMessageEvent) {
		t.Fatalf("spooled %s", names)
	}
}

func TestAWorkflowChildScheduledBeforeItsSpawnKeepsItsBuiltInName(t *testing.T) {
	data, err := os.ReadFile(fixturePath())
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if scheduled, spawned := strings.Index(text, `"status":"scheduled"`), strings.Index(text, typeSpawn); scheduled < 0 || spawned < 0 || scheduled > spawned {
		t.Fatal("the fixture no longer schedules the workflow child before accepting its spawn, as Muse 1.4.25 does")
	}
	events := fullRead(t, contentRule{prompts: true, tools: true, admit: admitAll}, fixturePath())
	for _, name := range []string{semconv.TermaSessionStartEvent, semconv.TermaSubagentCallEvent, semconv.TermaSubagentEndEvent, semconv.TermaUserMessageEvent} {
		found := false
		for _, e := range byName(events, name) {
			if e.SessionID != fixtureChild && e.Attrs[semconv.TermaAgentIDKey] != fixtureChild {
				continue
			}
			found = true
			if got := e.Attrs[semconv.GenAIAgentNameKey]; got != "workflow-subagent" {
				t.Errorf("%s names the child %v, want workflow-subagent", name, got)
			}
		}
		if !found {
			t.Errorf("no %s for the child", name)
		}
	}
}
