package grok

import (
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

const windowsTerma = `C:\Users\Jo O'Neil\AppData\Local\terma\terma.exe`

func runningOnWindows(t *testing.T) {
	t.Helper()
	t.Setenv("SystemRoot", "")
	onWindows = true
	t.Cleanup(func() { onWindows = false })
}

func TestGrokWindowsHooksRunThroughPowerShell(t *testing.T) {
	runningOnWindows(t)
	command := hookmgr.UserHookCommand(windowsTerma)
	stale, _ := hookmgr.MarshalJSON(command(eventStop), "", "")
	root := t.TempDir()
	hookruntest.WriteFile(t, root, hooksFileName, `{"hooks": {"Stop": [{"matcher": "", "hooks": [{"type": "command", "command": `+string(stale)+`, "timeout": 10}, {"type": "command", "command": "lint.cmd"}]}]}}`)
	plan, err := planUserHooks(root, command, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := hookmgr.Apply(root, plan); err != nil {
		t.Fatal(err)
	}
	got := hookruntest.ReadFile(t, root, hooksFileName)
	if strings.Contains(got, "[ -x") || !strings.Contains(got, `"lint.cmd"`) {
		t.Fatalf("after install on Windows:\n%s", got)
	}
	for _, h := range grokHooks {
		want, _ := hookmgr.WindowsHookCommand(hookmgr.SystemCmd(), command(h.Hook))
		if b, _ := hookmgr.MarshalJSON(want, "", ""); !strings.Contains(got, string(b)) {
			t.Errorf("no Windows line for %s:\n%s", h.Event, got)
		}
	}
	if plan, err := planUserHooks(root, command, true); err != nil || !plan.Empty() {
		t.Fatalf("second install = %+v, %v", plan, err)
	}
	if plan, err = planUserHooks(root, command, false); err != nil {
		t.Fatal(err)
	}
	if err := hookmgr.Apply(root, plan); err != nil {
		t.Fatal(err)
	}
	if got := hookruntest.ReadFile(t, root, hooksFileName); strings.Contains(got, "hook --user") || !strings.Contains(got, `"lint.cmd"`) {
		t.Fatalf("after removal on Windows:\n%s", got)
	}
}

func TestGrokWindowsHooksRefuseAPathPowerShellWouldMangle(t *testing.T) {
	runningOnWindows(t)
	root := t.TempDir()
	line, _ := hookmgr.WindowsHookCommand(hookmgr.SystemCmd(), hookmgr.UserHookCommand(windowsTerma)(eventStop))
	b, _ := hookmgr.MarshalJSON(line, "", "")
	hookruntest.WriteFile(t, root, hooksFileName, `{"hooks": {"Stop": [{"matcher": "", "hooks": [{"type": "command", "command": `+string(b)+`}]}]}}`)
	odd := hookmgr.UserHookCommand(`C:\Users\$mith\terma.exe`)
	if _, err := planUserHooks(root, odd, true); err == nil || !strings.Contains(err.Error(), "PowerShell") {
		t.Fatalf("install with a path PowerShell would mangle: %v", err)
	}
	if plan, err := planUserHooks(root, odd, false); err != nil || plan.Empty() {
		t.Fatalf("removal with a path PowerShell would mangle = %+v, %v", plan, err)
	}
}

func TestGrokDeclarativeHooksStayPOSIXOnWindows(t *testing.T) {
	runningOnWindows(t)
	cfg, err := Agent{}.DeclarativeConfig(agents.DeclarativeRequest{Terma: "/opt/terma/bin/terma"})
	if err != nil || len(cfg.Files) == 0 || !strings.Contains(cfg.Files[0].Content, "[ -x '/opt/terma/bin/terma' ]") {
		t.Fatalf("declarative hooks on Windows = %+v, %v", cfg, err)
	}
}

func TestGrokFileURLKeepsTheDriveOnWindows(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"/C:/Users/jo/a.go": `C:\Users\jo\a.go`, "/d:/x": `d:\x`, "/C:": "/C:", "/1:/x": "/1:/x", "/usr/x": "/usr/x"} {
		if got := windowsDrivePath(in, true); got != want && got != strings.ReplaceAll(want, `\`, "/") {
			t.Errorf("windowsDrivePath(%q) = %q, want %q", in, got, want)
		}
	}
	if got := windowsDrivePath("/C:/x", false); got != "/C:/x" {
		t.Errorf("off Windows: %q", got)
	}
}
