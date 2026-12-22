package muse

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

func TestSessionLogIsFoundByItsIdsLocalDate(t *testing.T) {
	data := t.TempDir()
	getenv := func(k string) string {
		if k == "XDG_DATA_HOME" {
			return data
		}
		return ""
	}
	root := filepath.Join(data, museDataDirName, "sessions")
	at, ok := uuidTime(fixtureRoot)
	if !ok {
		t.Fatal("the fixture id is no UUIDv7")
	}
	for _, shift := range []int{0, -1, 1, -40} {
		dir := filepath.Join(dayDir(root, at.AddDate(0, 0, shift)), fixtureRoot)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, sessionFile), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		got, ok := locateSession(fixtureRoot, "", getenv)
		if !ok || got != filepath.Join(dir, sessionFile) {
			t.Fatalf("shift %d: found %q, %v", shift, got, ok)
		}
		if again, _ := locateSession(fixtureRoot, got, getenv); again != got {
			t.Fatalf("the cached path was not used: %q", again)
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := locateSession("../"+fixtureRoot, "", getenv); ok {
		t.Fatal("found a session for an unsafe id")
	}
	link := filepath.Join(dayDir(root, at), fixtureRoot)
	_ = os.MkdirAll(filepath.Dir(link), 0o700)
	target := t.TempDir()
	_ = os.WriteFile(filepath.Join(target, sessionFile), nil, 0o600)
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if got, ok := locateSession(fixtureRoot, "", getenv); ok {
		t.Fatalf("followed a symlinked session directory to %s", got)
	}
}

func TestHooksFileKeepsTheDevelopersSettings(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, settingsFile), []byte(`{"schema_version":1,"tui":{"theme":"dark"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	command := hookmgr.UserHookCommandIn("/opt/it's/terma", map[string]string{"TERMA_CONFIG_DIR": "/x/terma"})
	plan, err := planHooks(dir, command, true)
	if err != nil || len(plan.Changes) != 1 {
		t.Fatalf("plan %+v, %v", plan, err)
	}
	var doc struct {
		Schema int            `json:"schema_version"`
		TUI    map[string]any `json:"tui"`
		Hooks  map[string][]struct {
			Hooks []struct {
				Command string `json:"command"`
				Async   bool   `json:"async"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(plan.Changes[0].After, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Schema != 1 || doc.TUI["theme"] != "dark" || len(doc.Hooks) != 6 {
		t.Fatalf("settings %s", plan.Changes[0].After)
	}
	for event, entries := range doc.Hooks {
		h := entries[0].Hooks[0]
		sync := event == "Stop" || event == "SessionEnd"
		if h.Async == sync || !strings.Contains(h.Command, "TERMA_CONFIG_DIR='/x/terma' '/opt/it'\\''s/terma' hook --user muse-") {
			t.Errorf("%s: %+v", event, h)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, settingsFile), plan.Changes[0].After, 0o600); err != nil {
		t.Fatal(err)
	}
	if again, _ := planHooks(dir, command, true); !again.Empty() {
		t.Fatalf("reinstall changed %s", again.Changes[0].After)
	}
	removed, _ := planHooks(dir, command, false)
	if after := string(removed.Changes[0].After); strings.Contains(after, "hook --user") || !strings.Contains(after, `"theme":"dark"`) {
		t.Fatalf("removal left %s", after)
	}
}

func TestEarlyDetachAndTimeouts(t *testing.T) {
	a := Agent{}
	getenv := func(string) string { return fixtureRoot }
	if args, ok := a.EarlyDetach(eventSessionEnd, getenv); !ok || !slices.Equal(args, drainArgs(triggerSessionEnd, 0)) {
		t.Fatalf("session end: %v %v", args, ok)
	}
	if _, ok := a.EarlyDetach(eventStop, getenv); ok {
		t.Fatal("Stop detached early")
	}
	if a.TimeoutFor(eventDrain) != 30*time.Second || a.TimeoutFor(eventStop) != 0 {
		t.Fatal("timeouts")
	}
	for _, tc := range []struct {
		args    []string
		trigger string
		depth   int
	}{
		{nil, triggerStop, maxDrainDepth},
		{[]string{triggerSessionEnd, "2"}, triggerSessionEnd, 2},
		{[]string{"other", "9"}, triggerStop, maxDrainDepth},
		{[]string{triggerStop, "-1"}, triggerStop, maxDrainDepth},
	} {
		if trigger, depth := parseDrainArgs(tc.args); trigger != tc.trigger || depth != tc.depth {
			t.Errorf("%v: %s %d", tc.args, trigger, depth)
		}
	}
	if _, ok := a.PayloadSession([]byte(`{"session_id":"` + fixtureRoot + `","cwd":"/tmp"}`)); ok {
		t.Fatal("a payload named the session")
	}
}

func TestDiscoverWatchesChildrenNotYetWritten(t *testing.T) {
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	at, _ := uuidTime(fixtureRoot)
	dir := filepath.Join(dayDir(filepath.Join(data, museDataDirName, "sessions"), at), fixtureRoot)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	seed, _ := os.ReadFile(fixturePath())
	if err := os.WriteFile(filepath.Join(dir, sessionFile), seed, 0o600); err != nil {
		t.Fatal(err)
	}
	files, err := Agent{}.DiscoverHistory(context.Background(), agents.HistoryDiscoverOptions{Now: time.Now()})
	if err != nil || len(files) != 1 {
		t.Fatalf("discovered %+v, %v", files, err)
	}
	f := files[0]
	if f.SessionID != fixtureRoot || len(f.ExtraPaths) != 0 || !slices.Equal(f.WatchDirs, []string{filepath.Join(dir, "subagent", fixtureChild)}) {
		t.Fatalf("file %+v", f)
	}
	child := filepath.Join(dir, "subagent", fixtureChild, sessionFile)
	_ = os.MkdirAll(filepath.Dir(child), 0o700)
	_ = os.WriteFile(child, nil, 0o600)
	files, _ = Agent{}.DiscoverHistory(context.Background(), agents.HistoryDiscoverOptions{Now: time.Now()})
	if f := files[0]; !slices.Equal(f.ExtraPaths, []string{child}) || len(f.WatchDirs) != 0 {
		t.Fatalf("file %+v", f)
	}
}

func TestPlanningCountsWithoutContent(t *testing.T) {
	var segs []agents.HistorySegment
	err := Agent{}.ReadHistory(context.Background(), agents.HistoryFile{SessionID: fixtureRoot, Path: fixturePath()}, agents.HistoryReadOptions{},
		func(s agents.HistorySegment) error { segs = append(segs, s); return nil })
	if err != nil || len(segs) != 1 || segs[0].SupplementalLogs != nil {
		t.Fatalf("segments %+v, %v", segs, err)
	}
	if segs[0].RecordCount != 53-16 {
		t.Fatalf("counted %d records, want the 53 less the 15 tool results and 1 skill load a nil AdmitPath withholds", segs[0].RecordCount)
	}
	if err := (Agent{}).ReadHistory(context.Background(), agents.HistoryFile{SessionID: fixtureChild, Path: fixturePath()}, agents.HistoryReadOptions{},
		func(agents.HistorySegment) error { return nil }); err == nil {
		t.Fatal("read a log under another session's id")
	}
}

func TestMuseSaysWhyItHasNoCoach(t *testing.T) {
	if why := (Agent{}).CoachUnsupported(); !strings.Contains(why, "coach") {
		t.Fatalf("reason = %q", why)
	}
}
