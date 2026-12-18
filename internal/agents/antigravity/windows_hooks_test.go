package antigravity

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

func runningOnWindows(t *testing.T) {
	t.Helper()
	onWindows = true
	t.Cleanup(func() { onWindows = false })
}

const windowsTerma = `C:\Users\Jo O'Neil\AppData\Local\terma\terma.exe`

func TestAntigravityWindowsHooksRunThroughCmd(t *testing.T) {
	runningOnWindows(t)
	command := hookmgr.UserHookCommand(windowsTerma)
	root := t.TempDir()
	hookruntest.WriteFile(t, root, "hooks.json", `{
  "terma": {"Stop": [{"type": "command", "command": `+testHookJSON(command, "antigravity-stop")+`, "timeout": 10}]},
  "lint": {"Stop": [{"command": "lint.cmd"}]}
}
`)
	plan, err := planUserHooks(root, command, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := hookmgr.Apply(root, plan); err != nil {
		t.Fatal(err)
	}
	got := hookruntest.ReadFile(t, root, "hooks.json")
	if strings.Contains(got, "sh -c") || !strings.Contains(got, `"lint.cmd"`) {
		t.Fatalf("after install on Windows:\n%s", got)
	}
	for _, h := range antigravityHooks {
		want, _ := hookmgr.CmdWrap(command(h.Hook))
		if b, _ := hookmgr.MarshalJSON(want, "", ""); !strings.Contains(got, string(b)) {
			t.Errorf("no cmd line for %s:\n%s", h.Event, got)
		}
	}
	if plan, err := planUserHooks(root, command, true); err != nil || !plan.Empty() {
		t.Fatalf("second install = %+v, %v", plan, err)
	}
	plan, err = planUserHooks(root, command, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := hookmgr.Apply(root, plan); err != nil {
		t.Fatal(err)
	}
	if got := hookruntest.ReadFile(t, root, "hooks.json"); strings.Contains(got, "hook --user") || !strings.Contains(got, `"lint.cmd"`) {
		t.Fatalf("after removal on Windows:\n%s", got)
	}
}

func TestAntigravityWindowsHooksRefuseAPathCmdWouldMangle(t *testing.T) {
	runningOnWindows(t)
	root := t.TempDir()
	hookruntest.WriteFile(t, root, "hooks.json", `{"terma": {"Stop": [{"type": "command", "command": `+testHookJSON(hookmgr.UserHookCommand(windowsTerma), "antigravity-stop")+`}]}}`)
	odd := hookmgr.UserHookCommand(`C:\Users\100%\terma.exe`)
	if _, err := planUserHooks(root, odd, true); err == nil || !strings.Contains(err.Error(), "cmd.exe") {
		t.Fatalf("install with a path cmd would mangle: %v", err)
	}
	plan, err := planUserHooks(root, odd, false)
	if err != nil || plan.Empty() {
		t.Fatalf("removal with a path cmd would mangle = %+v, %v", plan, err)
	}
}

func TestAntigravityDeclarativeHooksStayPOSIXOnWindows(t *testing.T) {
	runningOnWindows(t)
	got, err := renderAntigravityHooks(testCommand)
	if err != nil || !strings.Contains(string(got), testHookJSON(testCommand, "antigravity-stop")) {
		t.Fatalf("declarative hooks on Windows = %s, %v", got, err)
	}
}

func TestAntigravityTooOldOnWindows(t *testing.T) {
	fakeAgy(t, "1.5.7", 0)
	runningOnWindows(t)
	dir := filepath.Join(isolatedHome(t), ".gemini", "config")
	if _, err := (Agent{}).PlanUserHooks(dir, testCommand, true); err == nil || !strings.Contains(err.Error(), "1.5.8 or later") {
		t.Fatalf("install for agy 1.5.7 on Windows: %v", err)
	}
	if got := (Agent{}).Surfaces()[0].DisplayName; !strings.Contains(got, "1.5.8+") {
		t.Errorf("surface = %q", got)
	}
	fakeAgy(t, "1.5.8", 0)
	if why, old := tooOld(t.Context()); old {
		t.Fatalf("agy 1.5.8 on Windows is too old: %s", why)
	}
}
