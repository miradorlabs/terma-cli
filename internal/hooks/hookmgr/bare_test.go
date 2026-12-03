package hookmgr

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBareUserHookCommand(t *testing.T) {
	t.Parallel()
	cmd := UserHookCommand("terma")("session-start")
	if cmd != `command -v 'terma' >/dev/null 2>&1 && 'terma' hook --user session-start || true` {
		t.Fatalf("command = %s", cmd)
	}
	bin, event, bare, ok := parseUserHookCommand(cmd)
	if !ok || !bare || bin != "terma" || event != "session-start" {
		t.Fatalf("parse = %q %q %v %v", bin, event, bare, ok)
	}
	if !ownedHookCommand(cmd) {
		t.Fatal("a bare-name hook is not recognized as terma's")
	}
	if _, ok := WindowsHookCommand(`C:\Windows\System32\cmd.exe`, cmd); ok {
		t.Fatal("a bare-name hook got a Windows command")
	}
	for _, bad := range []string{
		`[ -x 'terma' ] && 'terma' hook --user stop || true`,
		`command -v '/usr/bin/terma' >/dev/null 2>&1 && '/usr/bin/terma' hook --user stop || true`,
		`command -v 'terma' >/dev/null 2>&1 && 'other' hook --user stop || true`,
		`command -v 'terma' >/dev/null 2>&1 && 'terma' hook --user stop; rm -rf / || true`,
	} {
		if _, _, _, ok := parseUserHookCommand(bad); ok {
			t.Errorf("parsed %q", bad)
		}
	}
	data := []byte(`{"hooks":{"Stop":[{"command":` + jsonString(cmd) + `}]}}`)
	if got := TermaPaths(data); len(got) != 1 || got[0] != "terma" {
		t.Fatalf("TermaPaths = %q", got)
	}
	removed, ok, err := WithoutTerma(json.RawMessage(`{"command":` + jsonString(cmd) + `}`))
	if err != nil || !ok || removed != nil {
		t.Fatalf("WithoutTerma kept a bare-name hook: %s %v %v", removed, ok, err)
	}
}

func TestLegacyDoubleQuotedHooksStillRemoved(t *testing.T) {
	t.Parallel()
	legacy := ManagedHookCommand("/opt/terma/bin/terma")("stop")
	removed, ok, err := WithoutTerma(json.RawMessage(`{"command":` + jsonString(legacy) + `}`))
	if err != nil || !ok || removed != nil {
		t.Fatalf("WithoutTerma kept a legacy hook: %s %v %v", removed, ok, err)
	}
}

func TestSameHookEntryComparesWholeEntries(t *testing.T) {
	t.Parallel()
	entry := func(cmd string, timeout int) json.RawMessage {
		return json.RawMessage(`{"matcher":"x","hooks":[{"type":"command","command":` + jsonString(cmd) + `,"timeout":` + strings.Repeat("1", timeout) + `}]}`)
	}
	a := UserHookCommand("/opt/a/terma")("stop")
	if !SameHookEntry(entry(a, 2), entry(a, 2)) {
		t.Fatal("identical entries differ")
	}
	if SameHookEntry(entry(a, 2), entry(a, 1)) {
		t.Fatal("entries with different timeouts match")
	}
	if SameHookEntry(entry(a, 2), entry(UserHookCommand("/opt/a/terma")("start"), 2)) {
		t.Fatal("entries for different events match")
	}
	if SameHookEntry(entry(a, 2), entry(UserHookCommand("/opt/b/terma")("stop"), 2)) {
		t.Fatal("entries for two missing binaries match")
	}
	if SameHookEntry(entry(a, 2), json.RawMessage(`{`)) {
		t.Fatal("malformed JSON matched")
	}
}

func TestRenderEventHooksReadsNothing(t *testing.T) {
	t.Parallel()
	g, err := Group("Stop", "", map[string]string{"type": "command", "command": UserHookCommand("terma")("stop")})
	if err != nil {
		t.Fatal(err)
	}
	out, err := RenderEventHooks(HooksFile{Path: "/nonexistent/hooks.json", Defaults: map[string]json.RawMessage{"version": json.RawMessage("1")}}, []EventHook{g})
	if err != nil {
		t.Fatal(err)
	}
	want := `{
  "hooks": {
    "Stop": [
      {
        "hooks": [
          {
            "command": "command -v 'terma' >/dev/null 2>&1 && 'terma' hook --user stop || true",
            "type": "command"
          }
        ]
      }
    ]
  },
  "version": 1
}
`
	if string(out) != want {
		t.Fatalf("RenderEventHooks =\n%s\nwant\n%s", out, want)
	}
	plan, err := MergeEventHooks(t.TempDir(), HooksFile{Path: "hooks.json"}, []EventHook{g}, true)
	if err != nil || len(plan.Changes) != 1 {
		t.Fatal(plan, err)
	}
}
