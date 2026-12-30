package hookmgr

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestUserHookCommandShape(t *testing.T) {
	t.Parallel()
	cmd := UserHookCommand("/Users/dev/.local/bin/terma")("session-start")
	if cmd != `[ -x '/Users/dev/.local/bin/terma' ] && '/Users/dev/.local/bin/terma' hook --user session-start || true` {
		t.Fatalf("command = %s", cmd)
	}
	if !ownedHookCommand(cmd) || !ownedHookCommand(UserHookCommand("/a/it's/terma")("codex-stop")) {
		t.Fatal("a machine-wide entry is not recognized as terma's")
	}
	if ownedHookCommand(`[ -x '/bin/x' ] && '/bin/x' hook --user a; rm -rf / || true`) {
		t.Fatal("a command that only resembles terma's was taken for one")
	}
}

func TestManagedConfig(t *testing.T) {
	t.Parallel()
	cmd := ManagedHookCommand("$HOME/.local/bin/terma")
	if got := cmd("codex-stop"); got != `[ -x "$HOME/.local/bin/terma" ] && "$HOME/.local/bin/terma" hook --user codex-stop || true` || !ownedHookCommand(got) {
		t.Fatalf("managed command %q", got)
	}
}

func TestWindowsHookCommandShape(t *testing.T) {
	t.Parallel()
	const cmd = `C:\Windows\System32\cmd.exe`
	terma := `C:\Users\Jo O'Neil\terma (dev)\terma.exe`
	if _, ok := WindowsHookCommand(cmd, UserHookCommand(`C:\Program Files (x86)\Zoë's terma\terma.exe`)("codex-stop")); !ok {
		t.Fatal("refused a plain path")
	}
	got, ok := WindowsHookCommand(cmd, UserHookCommand(terma)("codex-stop"))
	if want := cmd + ` /d /c if exist "` + terma + `" "` + terma + `" hook --user codex-stop ` + "`& exit 0"; !ok || got != want {
		t.Fatalf("got %q, %v; want %q", got, ok, want)
	}
	for _, other := range []string{
		ManagedHookCommand("$HOME/.local/bin/terma")("codex-stop"),
		`[ -x '/bin/a' ] && '/bin/b' hook --user codex-stop || true`,
		`[ -x '/bin/a' ] && '/bin/a' hook --user codex-stop; rm -rf / || true`,
		UserHookCommand(`C:\Users\100%\terma.exe`)("codex-stop"),
		UserHookCommand(`C:\Users\$mith\terma.exe`)("codex-stop"),
		UserHookCommand(`C:\Users\!NAME!\terma.exe`)("codex-stop"),
		UserHookCommand("C:\\Users\\a`b\\terma.exe")("codex-stop"),
		UserHookCommand(`C:\a&b\terma.exe`)("codex-stop"),
		UserHookCommand(`C:\a (1)&b\terma.exe`)("codex-stop"),
		UserHookCommand(`C:\x(1)\terma.exe`)("codex-stop"),
		UserHookCommand(`C:\Users\Jo “Dev”\terma.exe`)("codex-stop"),
	} {
		if _, ok := WindowsHookCommand(cmd, other); ok {
			t.Fatalf("a Windows command made from %q", other)
		}
	}
	for _, bad := range []string{`C:\Program Files\cmd.exe`, `C:\W%x%\cmd.exe`, `C:\Jo's\cmd.exe`, `C:\{w}\cmd.exe`, `cmd.exe`, `\\srv\share\cmd.exe`} {
		if _, ok := WindowsHookCommand(bad, UserHookCommand(terma)("codex-stop")); ok {
			t.Fatalf("a Windows command led by %q", bad)
		}
	}
}

func TestSystemCmd(t *testing.T) {
	t.Setenv("SystemRoot", `D:\Win`)
	if got := SystemCmd(); got != `D:\Win\System32\cmd.exe` {
		t.Fatalf("SystemCmd() = %q", got)
	}
	t.Setenv("SystemRoot", "")
	if got := SystemCmd(); got != `C:\Windows\System32\cmd.exe` {
		t.Fatalf("SystemCmd() without SystemRoot = %q", got)
	}
}

func TestTermaPaths(t *testing.T) {
	t.Parallel()
	odd := "/opt/it's terma/bin/terma"
	data := []byte(`// hooks
{"a": {"Stop": [{"command": ` + jsonString(UserHookCommand(odd)("x-stop")) + `}]},
 "b": [{"hooks": [{"command": ` + jsonString(UserHookCommand("/usr/local/bin/terma")("y")) + `}]}, {"command": "terma hook --user z"}],
 "c": {"command": ` + jsonString(UserHookCommand(odd)("x-start")) + `},}`)
	got := TermaPaths(data)
	if len(got) != 2 || got[0] != odd || got[1] != "/usr/local/bin/terma" {
		t.Fatalf("TermaPaths = %q", got)
	}
	if TermaPaths([]byte("{")) != nil {
		t.Fatal("a file that does not parse named a terma")
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestShellWrapRoundTripAndOwnership(t *testing.T) {
	t.Parallel()
	odd := "/opt/it's terma/bin/terma"
	inner := UserHookCommandIn(odd, map[string]string{envTermaEnv: "dev"})("antigravity-stop")
	wrapped := ShellWrap(inner)
	if !ownedHookCommand(wrapped) {
		t.Fatalf("wrapped command not recognized as terma's: %s", wrapped)
	}
	if ownedHookCommand(ShellWrap("./my-hook.sh")) {
		t.Fatal("user sh -c command was claimed as terma's")
	}
	if ownedHookCommand(ShellWrap(inner + "; rm -rf /")) {
		t.Fatal("injected sh -c command was claimed as terma's")
	}
	data := []byte(`{"terma":{"Stop":[{"type":"command","command":` + jsonString(wrapped) + `,"timeout":10}]}}`)
	paths := TermaPaths(data)
	if len(paths) != 1 || paths[0] != odd {
		t.Fatalf("TermaPaths = %q, want [%q]", paths, odd)
	}
	env := TermaHookEnv(data)
	if env[envTermaEnv] != "dev" {
		t.Fatalf("TermaHookEnv = %v, want TERMA_ENV=dev", env)
	}
	entryWrapped := json.RawMessage(`{"type":"command","command":` + jsonString(wrapped) + `,"timeout":10}`)
	entryUnwrapped := json.RawMessage(`{"type":"command","command":` + jsonString(inner) + `,"timeout":10}`)
	if !SameHookEntry(entryWrapped, entryWrapped) {
		t.Fatal("identical wrapped entries did not match")
	}
	if SameHookEntry(entryUnwrapped, entryWrapped) {
		t.Fatal("unwrapped entry matched wrapped entry; upgrades would be skipped")
	}
	if rest, removed, err := WithoutTerma(entryWrapped); err != nil || !removed || rest != nil {
		t.Fatalf("WithoutTerma(wrapped) = %s, %v, %v", rest, removed, err)
	}
	userWrapped := json.RawMessage(`{"type":"command","command":` + jsonString(ShellWrap("./mine.sh")) + `}`)
	if rest, removed, err := WithoutTerma(userWrapped); err != nil || removed || rest == nil {
		t.Fatalf("WithoutTerma(user sh -c) = %s, %v, %v", rest, removed, err)
	}
}

func TestCmdWrapShapeAndOwnership(t *testing.T) {
	t.Parallel()
	terma := `C:\Users\Jo O'Neil\terma (dev)\terma.exe`
	inner := UserHookCommand(terma)("antigravity-stop")
	got, ok := CmdWrap(inner)
	if want := `if exist "` + terma + `" "` + terma + `" hook --user antigravity-stop & exit 0`; !ok || got != want {
		t.Fatalf("CmdWrap = %q, %v; want %q", got, ok, want)
	}
	if !ownedHookCommand(got) {
		t.Fatalf("cmd line not recognized as terma's: %s", got)
	}
	if paths := TermaPaths([]byte(`{"terma":{"Stop":[{"command":` + jsonString(got) + `}]}}`)); len(paths) != 1 || paths[0] != terma {
		t.Fatalf("TermaPaths = %q", paths)
	}
	cmdEntry := json.RawMessage(`{"type":"command","command":` + jsonString(got) + `}`)
	shEntry := json.RawMessage(`{"type":"command","command":` + jsonString(ShellWrap(inner)) + `}`)
	if !SameHookEntry(cmdEntry, cmdEntry) || SameHookEntry(shEntry, cmdEntry) {
		t.Fatal("a cmd line must match itself and not the sh -c line it replaces")
	}
	if rest, removed, err := WithoutTerma(cmdEntry); err != nil || !removed || rest != nil {
		t.Fatalf("WithoutTerma(cmd line) = %s, %v, %v", rest, removed, err)
	}
	for _, other := range []string{
		UserHookCommand("terma")("antigravity-stop"),
		UserHookCommandIn(terma, map[string]string{envTermaEnv: "dev"})("antigravity-stop"),
		UserHookCommand(`C:\Users\100%\terma.exe`)("antigravity-stop"),
		UserHookCommand(`C:\a&b\terma.exe`)("antigravity-stop"),
	} {
		if line, ok := CmdWrap(other); ok {
			t.Fatalf("a cmd line %q made from %q", line, other)
		}
	}
	for _, theirs := range []string{
		`if exist "C:\a\terma.exe" "C:\b\terma.exe" hook --user antigravity-stop & exit 0`,
		`if exist "C:\a\terma.exe" "C:\a\terma.exe" hook --user antigravity-stop & del x & exit 0`,
		`if exist "C:\a&b\terma.exe" "C:\a&b\terma.exe" hook --user antigravity-stop & exit 0`,
	} {
		if ownedHookCommand(theirs) {
			t.Fatalf("claimed as terma's: %s", theirs)
		}
	}
}

func TestWindowsHookCommandIsTermas(t *testing.T) {
	t.Parallel()
	const cmd = `C:\Windows\System32\cmd.exe`
	terma := `C:\Users\Jo O'Neil\terma.exe`
	inner := UserHookCommand(terma)("grok-stop")
	line, ok := WindowsHookCommand(cmd, inner)
	if !ok || !ownedHookCommand(line) {
		t.Fatalf("Windows line %q not recognized as terma's", line)
	}
	if paths := TermaPaths([]byte(`{"c":` + jsonString(line) + `}`)); len(paths) != 1 || paths[0] != terma {
		t.Fatalf("TermaPaths = %q", paths)
	}
	entry := json.RawMessage(`{"command":` + jsonString(line) + `}`)
	if !SameHookEntry(entry, entry) || SameHookEntry(json.RawMessage(`{"command":`+jsonString(inner)+`}`), entry) {
		t.Fatal("a Windows line must match itself and not the POSIX line it replaces")
	}
	other, _ := WindowsHookCommand(`D:\Windows\System32\cmd.exe`, inner)
	if SameHookEntry(json.RawMessage(`{"command":`+jsonString(other)+`}`), entry) {
		t.Fatal("a Windows line naming another cmd.exe matched; refresh would never rewrite it")
	}
	upper, _ := WindowsHookCommand(strings.ToUpper(cmd), inner)
	if !SameHookEntry(json.RawMessage(`{"command":`+jsonString(upper)+`}`), entry) {
		t.Fatal("the same cmd.exe in another case did not match")
	}
	for _, theirs := range []string{
		cmd + ` /d /c if exist "C:\a\terma.exe" "C:\b\terma.exe" hook --user grok-stop ` + "`& exit 0",
		cmd + ` /d /c if exist "C:\a\terma.exe" "C:\a\terma.exe" hook --user grok-stop & exit 0`,
		`C:\Program Files\cmd.exe /d /c if exist "C:\a\terma.exe" "C:\a\terma.exe" hook --user grok-stop ` + "`& exit 0",
	} {
		if ownedHookCommand(theirs) {
			t.Fatalf("claimed as terma's: %s", theirs)
		}
	}
}

func TestCmdBareWrapShapeAndOwnership(t *testing.T) {
	t.Parallel()
	terma := `C:\Users\jo\AppData\Local\Programs\terma\terma.exe`
	env := map[string]string{envConfigDir: `C:\Users\Jo O'Neil\AppData\Roaming\terma`, envStateDir: `C:\Users\Jo O'Neil\AppData\Local\terma`}
	inner := UserHookCommandIn(terma, env)("muse-stop")
	got, ok := CmdBareWrap(inner)
	want := `set TERMA_CONFIG_DIR=` + env[envConfigDir] + `& set TERMA_STATE_DIR=` + env[envStateDir] + `& if exist ` + terma + ` ` + terma + ` hook --user muse-stop & exit 0`
	if !ok || got != want {
		t.Fatalf("CmdBareWrap = %q, %v; want %q", got, ok, want)
	}
	if !ownedHookCommand(got) || !maps.Equal(TermaHookEnv([]byte(`{"c":`+jsonString(got)+`}`)), env) {
		t.Fatalf("bare cmd line not read back as terma's with its env: %s", got)
	}
	x86 := UserHookCommandIn(terma, map[string]string{envConfigDir: `C:\Program Files (x86)\terma`})("muse-stop")
	if line, ok := CmdBareWrap(x86); !ok || !ownedHookCommand(line) {
		t.Fatalf("CmdBareWrap with a parenthesised folder = %q, %v", line, ok)
	}
	if plain, ok := CmdBareWrap(UserHookCommand(terma)("muse-stop")); !ok || plain != `if exist `+terma+` `+terma+` hook --user muse-stop & exit 0` || !ownedHookCommand(plain) {
		t.Fatalf("CmdBareWrap without env = %q, %v", plain, ok)
	}
	for _, other := range []string{
		UserHookCommand(`C:\Users\Jo Smith\terma.exe`)("muse-stop"),
		UserHookCommand(`C:\a&b\terma.exe`)("muse-stop"),
		UserHookCommand(`C:\a(1)\terma.exe`)("muse-stop"),
		UserHookCommandIn(terma, map[string]string{envConfigDir: `C:\100%\terma`})("muse-stop"),
		UserHookCommand("terma")("muse-stop"),
	} {
		if line, ok := CmdBareWrap(other); ok {
			t.Fatalf("a bare cmd line %q made from %q", line, other)
		}
	}
	for _, theirs := range []string{
		`if exist C:\a\terma.exe C:\b\terma.exe hook --user muse-stop & exit 0`,
		`set PATH=C:\evil& if exist C:\a\terma.exe C:\a\terma.exe hook --user muse-stop & exit 0`,
		`if exist C:\a\terma.exe C:\a\terma.exe hook --user muse-stop & del x & exit 0`,
	} {
		if ownedHookCommand(theirs) {
			t.Fatalf("claimed as terma's: %s", theirs)
		}
	}
}

func TestTheSameBinaryUnderTwoPathsIsTheSameWindowsHook(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("a Windows hook line names a Windows path")
	}
	t.Parallel()
	dir := t.TempDir()
	first, second, other := filepath.Join(dir, "terma.exe"), filepath.Join(dir, "linked", "terma.exe"), filepath.Join(dir, "other", "terma.exe")
	if err := errors.Join(os.Mkdir(filepath.Dir(second), 0o700), os.Mkdir(filepath.Dir(other), 0o700),
		os.WriteFile(first, []byte("terma"), 0o700), os.WriteFile(other, []byte("another"), 0o700)); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(first, second); err != nil {
		t.Skipf("no hard links here: %v", err)
	}
	entry := func(terma string) json.RawMessage {
		command := UserHookCommand(terma)("codex-stop")
		line, ok := WindowsHookCommand(`C:\Windows\System32\cmd.exe`, command)
		if !ok {
			t.Fatalf("no Windows line for %s", terma)
		}
		return json.RawMessage(`{"command":` + jsonString(command) + `,"commandWindows":` + jsonString(line) + `}`)
	}
	if !SameHookEntry(entry(first), entry(second)) {
		t.Error("two paths of one binary are not the same hook")
	}
	if SameHookEntry(entry(first), entry(other)) {
		t.Error("two binaries are the same hook")
	}
}
