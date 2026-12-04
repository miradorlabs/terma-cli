package muse

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/hooks/dispatch"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func (g *museRig) cursor() *cursor {
	g.t.Helper()
	c := newCursor()
	b, err := os.ReadFile(filepath.Join(g.stateDir, cursorDir, hookrun.EvidenceID(fixtureRoot)+".json"))
	if err == nil {
		err = json.Unmarshal(b, c)
	}
	if err != nil {
		g.t.Fatal(err)
	}
	return c
}

func (g *museRig) appendRoot(records ...string) {
	g.t.Helper()
	for _, r := range records {
		g.lines = append(g.lines, logLine{text: r + "\n"})
	}
	g.writeAll()
}

func rootRecord(seq int, at int64, ptype, payload string) string {
	b, _ := json.Marshal(map[string]any{"schema_version": 1, "id": "rec-" + string(rune('a'+seq%26)) + time.UnixMicro(at).Format("150405.000000"),
		"stream": map[string]string{"kind": "session", "id": fixtureRoot}, "sequence": seq, "recorded_at": at,
		"payload_type": ptype, "payload_schema_version": 1, "payload": json.RawMessage(payload)})
	return string(b)
}

func withoutEnd(l logLine) bool { return strings.Contains(l.text, `"session.end"`) }

func TestSessionEndDetachesBeforeReadingAnything(t *testing.T) {
	var detached [][]string
	deps := dispatch.Deps{StateDir: t.TempDir(), Agents: agents.New(Agent{}),
		Profile: func() dispatch.Profile { time.Sleep(2 * time.Second); panic("SessionEnd read the profile") },
		Spool:   func() *spool.Spool { panic("SessionEnd opened the spool") },
		Detach:  func(dir string, args ...string) { detached = append(detached, append([]string{dir}, args...)) }}
	hookruntest.RelayOn(t, deps.StateDir)
	start := time.Now()
	status := dispatch.Run(context.Background(), deps, dispatch.Request{Event: eventSessionEnd, Stdin: strings.NewReader("{}"),
		Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}, Getenv: func(k string) string {
			if k == sessionEnv {
				return fixtureRoot
			}
			return ""
		}})
	if status != 0 || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("status %d after %v", status, time.Since(start))
	}
	home, _ := os.UserHomeDir()
	if len(detached) != 1 || !slices.Equal(detached[0], append([]string{home}, drainArgs(triggerSessionEnd, 0)...)) {
		t.Fatalf("detached %v", detached)
	}
	detached = nil
	dispatch.Run(context.Background(), deps, dispatch.Request{Event: eventSessionEnd, Stdin: strings.NewReader("{}"),
		Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}, Getenv: func(string) string { return "../escape" }})
	if len(detached) != 0 {
		t.Fatalf("detached for an unsafe session id: %v", detached)
	}
}

func TestDrainWaitsForTheSessionEndWrittenAfterItStarts(t *testing.T) {
	g := newMuseRig(t, true, true)
	g.write(withoutEnd)
	g.hook(eventStop)
	var wg sync.WaitGroup
	wg.Go(func() {
		time.Sleep(120 * time.Millisecond)
		g.writeAll()
	})
	start := time.Now()
	g.hook(eventDrain, triggerSessionEnd, "0")
	wg.Wait()
	if c := g.cursor(); c.Ended == 0 {
		t.Fatalf("the drain missed the session.end written after it started (%v)", time.Since(start))
	}
}

func TestDrainAfterAResumeIgnoresTheEarlierSessionEnd(t *testing.T) {
	g := newMuseRig(t, true, true)
	g.writeAll()
	g.hook(eventStop)
	ended := g.cursor().Ended
	g.appendRoot(rootRecord(500, 1796328500000000, typeResumed, `{"kind":"session_resumed","record":{"prior_turn_count":1}}`))
	var wg sync.WaitGroup
	wg.Go(func() {
		time.Sleep(150 * time.Millisecond)
		g.appendRoot(rootRecord(501, 1796328501000000, typeEnd, `{"kind":"session_end","record":{}}`))
	})
	g.hook(eventDrain, triggerSessionEnd, "0")
	wg.Wait()
	if c := g.cursor(); c.Ended != 501 || ended == 501 || c.Resumed != 500 {
		t.Fatalf("ended %d (before %d), resumed %d", c.Ended, ended, c.Resumed)
	}
}

func TestDrainOutlastsABusySpoolWithoutAnotherHook(t *testing.T) {
	g := newMuseRig(t, true, true)
	g.writeAll()
	unlock, err := flock.Lock(context.Background(), filepath.Join(g.spDir, "flush.lock"))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		time.Sleep(700 * time.Millisecond)
		unlock()
	})
	g.hook(eventDrain, triggerSessionEnd, "0")
	wg.Wait()
	if n := countOf(g.spooled(), semconv.TermaToolCallEvent); n != 15 {
		t.Fatalf("%d tool calls after the spool came back", n)
	}
	if len(g.detached) != 0 {
		t.Fatalf("detached %v", g.detached)
	}
}

func TestDrainPastItsDeadlineContinuesUntilItsDepthRunsOut(t *testing.T) {
	for _, tc := range []struct {
		depth string
		want  [][]string
	}{
		{"1", [][]string{append([]string{""}, drainArgs(triggerStop, 2)...)}},
		{"4", nil},
	} {
		g := newMuseRig(t, true, true)
		g.writeAll()
		unlock, err := flock.Lock(context.Background(), filepath.Join(g.spDir, "flush.lock"))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		g.ctx = ctx
		g.hook(eventDrain, triggerStop, tc.depth)
		cancel()
		unlock()
		home, _ := os.UserHomeDir()
		for _, d := range tc.want {
			d[0] = home
		}
		if !slices.EqualFunc(g.detached, tc.want, slices.Equal) {
			t.Errorf("depth %s: detached %v, want %v", tc.depth, g.detached, tc.want)
		}
		if c := g.cursor(); c.Started || c.Streams[""] != nil && c.Streams[""].Offset > int64(len(g.lines[0].text)) {
			t.Errorf("depth %s: the cursor moved past records the spool never took: %+v", tc.depth, c.Streams[""])
		}
		g.ctx = context.Background()
		g.hook(eventDrain, triggerStop, "0")
		if n := countOf(g.spooled(), semconv.TermaToolCallEvent); n != 15 {
			t.Errorf("depth %s: %d tool calls after a later drain", tc.depth, n)
		}
	}
}
