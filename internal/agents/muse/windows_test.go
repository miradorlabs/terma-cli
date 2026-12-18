package muse

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

const windowsTerma = `C:\Users\jo\AppData\Local\Programs\terma\terma.exe`

var windowsEnv = map[string]string{
	"TERMA_CONFIG_DIR": `C:\Users\Jo O'Neil\AppData\Roaming\terma`,
	"TERMA_STATE_DIR":  `C:\Users\Jo O'Neil\AppData\Local\terma`,
}

func runningOnWindows(t *testing.T) {
	t.Helper()
	onWindows = true
	t.Cleanup(func() { onWindows = false })
}

func TestMuseWindowsHooksCarryNoQuotes(t *testing.T) {
	runningOnWindows(t)
	command := hookmgr.UserHookCommandIn(windowsTerma, windowsEnv)
	stale, _ := hookmgr.MarshalJSON(command(eventStop), "", "")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, settingsFile), []byte(`{"schema_version":1,"hooks":{"Stop":[{"hooks":[{"type":"command","command":`+string(stale)+`},{"type":"command","command":"lint.cmd"}]}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	plan, err := planHooks(dir, command, true)
	if err != nil || len(plan.Changes) != 1 {
		t.Fatalf("plan %+v, %v", plan, err)
	}
	var doc struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(plan.Changes[0].After, &doc); err != nil {
		t.Fatal(err)
	}
	for _, h := range museHooks {
		want, _ := hookmgr.CmdBareWrap(command(h.Hook))
		var commands []string
		for _, group := range doc.Hooks[h.Event] {
			for _, handler := range group.Hooks {
				commands = append(commands, handler.Command)
			}
		}
		if !strings.Contains(strings.Join(commands, "\n"), want) || strings.Contains(want, `"`) || strings.Contains(strings.Join(commands, "\n"), "[ -x") {
			t.Errorf("%s: %q, want %q", h.Event, commands, want)
		}
	}
	if !strings.Contains(string(plan.Changes[0].After), `"lint.cmd"`) {
		t.Fatalf("the developer's hook went: %s", plan.Changes[0].After)
	}
	if err := os.WriteFile(filepath.Join(dir, settingsFile), plan.Changes[0].After, 0o600); err != nil {
		t.Fatal(err)
	}
	if again, err := planHooks(dir, command, true); err != nil || !again.Empty() {
		t.Fatalf("reinstall = %+v, %v", again, err)
	}
	removed, err := planHooks(dir, command, false)
	if err != nil || len(removed.Changes) != 1 {
		t.Fatalf("removal = %+v, %v", removed, err)
	}
	if after := string(removed.Changes[0].After); strings.Contains(after, "hook --user") || !strings.Contains(after, `"lint.cmd"`) || !strings.Contains(after, `"schema_version"`) {
		t.Fatalf("removal left %s", after)
	}
}

func TestMuseWindowsHooksLeaveAPathWithSpacesUnwritten(t *testing.T) {
	runningOnWindows(t)
	dir := t.TempDir()
	good, _ := hookmgr.CmdBareWrap(hookmgr.UserHookCommandIn(windowsTerma, windowsEnv)(eventStop))
	stale, _ := hookmgr.MarshalJSON(good, "", "")
	if err := os.WriteFile(filepath.Join(dir, settingsFile), []byte(`{"schema_version":1,"hooks":{"Stop":[{"hooks":[{"type":"command","command":`+string(stale)+`},{"type":"command","command":"lint.cmd"}]}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	odd := hookmgr.UserHookCommandIn(`C:\Users\Jo Smith\AppData\Local\Programs\terma\terma.exe`, windowsEnv)
	plan, err := planHooks(dir, odd, true)
	if err != nil || len(plan.Notes) != 1 || !strings.Contains(plan.Notes[0], "cmd.exe") || len(plan.Changes) != 1 {
		t.Fatalf("install with a spaced path = %+v, %v", plan, err)
	}
	if after := string(plan.Changes[0].After); strings.Contains(after, "hook --user") || !strings.Contains(after, `"lint.cmd"`) {
		t.Fatalf("terma's old line stayed, or the developer's went: %s", after)
	}
	if plan, err := planHooks(t.TempDir(), odd, true); err != nil || !plan.Empty() || len(plan.Notes) != 1 {
		t.Fatalf("fresh install with a spaced path = %+v, %v", plan, err)
	}
}

func TestMuseDeclarativeHooksStayPOSIXOnWindows(t *testing.T) {
	runningOnWindows(t)
	got, err := renderHooks(hookmgr.UserHookCommand("/opt/terma/bin/terma"))
	if err != nil || !strings.Contains(string(got), "[ -x '/opt/terma/bin/terma' ]") {
		t.Fatalf("declarative hooks on Windows = %s, %v", got, err)
	}
}

func TestMuseWorkspaceRootDropsTheExtendedPrefix(t *testing.T) {
	t.Parallel()
	var m metadata
	if err := json.Unmarshal([]byte(`{"workspace_root":"\\\\?\\C:\\repo","model_id":"m"}`), &m); err != nil || m.WorkspaceRoot != `C:\repo` || m.ModelID != "m" {
		t.Fatalf("metadata = %+v, %v", m, err)
	}
}
