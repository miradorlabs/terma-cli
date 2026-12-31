package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A rendered definition says which state directory its relay runs in.
func TestStateDirOf(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		goos, def, want string
	}{
		{"darwin", Launchd("n", "/t", "/home/a & b/state/relay/daemon.log", nil), "/home/a & b/state"},
		{"darwin", "<plist/>", ""},
		{"linux", Systemd("/t", map[string]string{"HOME": "/home/dev", "TERMA_ENV": "dev"}), "/home/dev/.local/state/terma"},
		{"linux", Systemd("/t", map[string]string{"HOME": "/home/dev", "XDG_STATE_HOME": `/x "y"`}), `/x "y"/terma`},
		{"linux", Systemd("/t", map[string]string{"HOME": "/home/dev", "XDG_STATE_HOME": "/x", "TERMA_CONFIG_DIR": "/c"}), "/c"},
		{"linux", Systemd("/t", map[string]string{"TERMA_STATE_DIR": "/s", "TERMA_CONFIG_DIR": "/c"}), "/s"},
		{"linux", Systemd("/t", nil), ""},
	} {
		if got := stateDirOf(tc.goos, tc.def); got != filepath.FromSlash(tc.want) && got != tc.want {
			t.Errorf("stateDirOf(%s) = %q, want %q\n%s", tc.goos, got, tc.want, tc.def)
		}
	}
}

func TestStartsLauncher(t *testing.T) {
	t.Parallel()
	const path = `C:\Users\dev\terma\relay\service.vbs`
	for value, want := range map[string]bool{
		`"C:\Windows\System32\wscript.exe" //B //Nologo "C:\Users\Dev\terma\relay\service.vbs"`: true,
		`"C:\Windows\System32\wscript.exe" //B //Nologo "D:\other\relay\service.vbs"`:           false,
		`"C:\mine.exe"`: false,
	} {
		if got := startsLauncher(value, path); got != want {
			t.Errorf("startsLauncher(%s) = %t, want %t", value, got, want)
		}
	}
}

// Setups in different state directories can share the service's name: only the one whose
// definition is installed stops and removes it.
func TestRemoveLeavesAnotherSetupsService(t *testing.T) {
	if !Supported() || filepath.Separator == '\\' {
		t.Skip("no service definition file here")
	}
	sandboxHome(t)
	orig := command
	t.Cleanup(func() { command = orig })
	ran := 0
	command = func(context.Context, string, ...string) (string, error) { ran++; return "", nil }

	theirs := testManager(t)
	theirs.RelayDir = filepath.Join(t.TempDir(), "relay")
	theirs.Env["TERMA_STATE_DIR"] = filepath.Dir(theirs.RelayDir)
	def, err := theirs.Definition()
	if err != nil {
		t.Fatal(err)
	}
	writeDefinition(t, theirs, def)
	path, _ := theirs.Path()

	ours := testManager(t)
	if removed, err := ours.Remove(t.Context()); removed || !errors.Is(err, ErrNotOurs) || ran != 0 {
		t.Errorf("Remove = %t, %v after %d commands, want ErrNotOurs and none", removed, err, ran)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the other setup's definition went: %v", err)
	}
	if removed, err := theirs.Remove(t.Context()); !removed || err != nil || ran == 0 {
		t.Errorf("its own Remove = %t, %v after %d commands", removed, err, ran)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("its own Remove left the definition: %v", err)
	}
}

// Any launcher setup rendered is recognised, for whatever terma and environment, and an edited
// one is not.
func TestIsLauncher(t *testing.T) {
	launcher := Windows(`C:\Program Files\terma\terma.exe`, map[string]string{"TERMA_STATE_DIR": `C:\a "b"`, "TERMA_CONFIG_DIR": `C:\c`})
	for data, want := range map[string]bool{
		launcher:                         true,
		Windows(`C:\terma.exe`, nil):     true,
		launcher + "MsgBox \"mine\"\r\n": false,
		strings.Replace(launcher, ", 0, False", ", 1, False", 1): false,
		"": false,
	} {
		if got := isLauncher([]byte(data)); got != want {
			t.Errorf("isLauncher(%q) = %t, want %t", data, got, want)
		}
	}
}
