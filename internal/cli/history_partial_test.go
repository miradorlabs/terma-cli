package cli

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestHistoryUploadSaysWhenASessionIsOnlyHeldInPart(t *testing.T) {
	fx := newHistoryFixture(t)
	fx.held = map[string][]map[string]any{"project-b": {{"source_system": "codex", "session_id": "22222222-2222-2222-2222-222222222222"}}}
	upload := func() string {
		t.Helper()
		out, _, err := termaRun{}.exec(t, "history", "upload", "--active-window", "0")
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return out
	}
	const held, changed = "Parts from before terma was recording them are not sent.", "session(s) changed after their upload"
	if out := upload(); !strings.Contains(out, "already_held=1") || !strings.Contains(out, held) || strings.Contains(out, changed) {
		t.Errorf("first upload:\n%s", out)
	}
	if out := upload(); !strings.Contains(out, "already_done=1") || strings.Contains(out, changed) {
		t.Errorf("a repeat with nothing changed:\n%s", out)
	}
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(fx.ccPath, later, later); err != nil {
		t.Fatal(err)
	}
	if out := upload(); !strings.Contains(out, "1 of the already_done session(s) changed after their upload.") || fx.receivedBy("project-a") != 1 {
		t.Errorf("a repeat after the session grew, %d uploads:\n%s", fx.receivedBy("project-a"), out)
	}
}
