package hookmgr

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSameHookEntryMatchesTheSameWindowsBinary(t *testing.T) {
	dir := t.TempDir()
	binary, link, other := filepath.Join(dir, "terma.exe"), filepath.Join(dir, "link.exe"), filepath.Join(dir, "other.exe")
	if err := errors.Join(os.WriteFile(binary, []byte("terma"), 0o755), os.Link(binary, link), os.WriteFile(other, []byte("other"), 0o755)); err != nil {
		t.Fatal(err)
	}
	entry := func(cmd, bin string) json.RawMessage {
		inner := UserHookCommand(bin)("codex-stop")
		line, ok := WindowsHookCommand(cmd, inner)
		if !ok {
			t.Fatalf("no Windows command for %q", inner)
		}
		return json.RawMessage(`{"command":` + jsonString(inner) + `,"commandWindows":` + jsonString(line) + `}`)
	}
	want := entry(`C:\Windows\cmd.exe`, binary)
	if !SameHookEntry(entry(`C:\Windows\cmd.exe`, link), want) {
		t.Error("another path to the same binary is not recognized")
	}
	if SameHookEntry(entry(`C:\Windows\cmd.exe`, other), want) || SameHookEntry(entry(`C:\other\cmd.exe`, link), want) {
		t.Error("another binary or launcher passes for Terma's hook")
	}
}
