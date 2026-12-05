package antigravity

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

var testCommand = hookmgr.UserHookCommand("/opt/terma/bin/terma")

func testHookCommand(cmd func(string) string, event string) string {
	return hookmgr.ShellWrap(cmd(event))
}

func testHookJSON(cmd func(string) string, event string) string {
	b, _ := hookmgr.MarshalJSON(testHookCommand(cmd, event), "", "")
	return string(b)
}

func TestAntigravityHooksMergeKeepsOtherNamedHooks(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	hookruntest.WriteFile(t, root, "hooks.json", `{
  "lint": {"PostToolUse": [{"matcher": "run_command", "hooks": [{"command": "./lint.sh"}]}]}
}
`)
	plan, err := planUserHooks(root, testCommand, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := hookmgr.Apply(root, plan); err != nil {
		t.Fatal(err)
	}
	got := hookruntest.ReadFile(t, root, "hooks.json")
	var doc map[string]map[string][]struct {
		Type    string  `json:"type"`
		Command string  `json:"command"`
		Timeout int     `json:"timeout"`
		Matcher *string `json:"matcher"`
		Hooks   []struct {
			Command string `json:"command"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(got), &doc); err != nil {
		t.Fatalf("%v:\n%s", err, got)
	}
	if len(doc["lint"]["PostToolUse"]) != 1 || doc["lint"]["PostToolUse"][0].Hooks[0].Command != "./lint.sh" {
		t.Fatalf("developer's hook changed:\n%s", got)
	}
	own := doc["terma"]
	if len(own) != len(antigravityHooks) {
		t.Fatalf("terma's events = %v", own)
	}
	for _, h := range antigravityHooks {
		entries := own[h.Event]
		if len(entries) != 1 {
			t.Fatalf("%s: %+v", h.Event, entries)
		}
		command := entries[0].Command
		if h.Grouped {
			if entries[0].Matcher == nil || *entries[0].Matcher != "" || len(entries[0].Hooks) != 1 {
				t.Fatalf("%s should be one group matching every tool: %s", h.Event, got)
			}
			command = entries[0].Hooks[0].Command
		} else if entries[0].Type != "command" || entries[0].Timeout != 10 {
			t.Fatalf("%s handler: %+v", h.Event, entries[0])
		}
		if command != testHookCommand(testCommand, h.Hook) {
			t.Errorf("%s runs %q", h.Event, command)
		}
	}
	if _, ok := own["PreToolUse"]; ok {
		t.Error("terma must not gate tools: agy reads a reply without a decision as a denial")
	}
	if again, _ := planUserHooks(root, testCommand, true); !again.Empty() {
		t.Fatal("install should be idempotent")
	}
	if moved, _ := planUserHooks(root, hookmgr.UserHookCommand("/usr/local/bin/terma"), true); moved.Empty() {
		t.Fatal("a moved terma should rewrite its entries")
	}

	un, err := planUserHooks(root, testCommand, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := hookmgr.Apply(root, un); err != nil {
		t.Fatal(err)
	}
	got = hookruntest.ReadFile(t, root, "hooks.json")
	if strings.Contains(got, "terma") || !strings.Contains(got, "./lint.sh") {
		t.Fatalf("uninstall wrong:\n%s", got)
	}
}

func TestAntigravityHooksCreateAndRemoveFile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if un, err := planUserHooks(root, testCommand, false); err != nil || !un.Empty() {
		t.Fatalf("removal from no file = %+v, %v", un, err)
	}
	plan, err := planUserHooks(root, testCommand, true)
	if err != nil || len(plan.Changes) != 1 || plan.Changes[0].Action() != "create" {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	if err := hookmgr.Apply(root, plan); err != nil {
		t.Fatal(err)
	}
	un, err := planUserHooks(root, testCommand, false)
	if err != nil || len(un.Changes) != 1 || un.Changes[0].Action() != "delete" {
		t.Fatalf("uninstall = %+v, %v", un, err)
	}
}

func TestAntigravityHooksMergeIntoADevelopersTermaHook(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	hookruntest.WriteFile(t, root, "hooks.json", `{"terma": {"Stop": [{"command": "./my-terma-notes.sh"}]}}`)
	plan, err := planUserHooks(root, testCommand, true)
	if err != nil {
		t.Fatalf("install over the developer's hook: %v", err)
	}
	if err := hookmgr.Apply(root, plan); err != nil {
		t.Fatal(err)
	}
	got := hookruntest.ReadFile(t, root, "hooks.json")
	if !strings.Contains(got, "./my-terma-notes.sh") || !strings.Contains(got, testHookJSON(testCommand, "antigravity-stop")) {
		t.Fatalf("after install:\n%s", got)
	}
	un, err := planUserHooks(root, testCommand, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := hookmgr.Apply(root, un); err != nil {
		t.Fatal(err)
	}
	if got := hookruntest.ReadFile(t, root, "hooks.json"); strings.Contains(got, "hook --user") || !strings.Contains(got, "./my-terma-notes.sh") {
		t.Fatalf("after removal:\n%s", got)
	}

	other := t.TempDir()
	hookruntest.WriteFile(t, other, "hooks.json", `{"terma": ["not", "a", "hook"]}`)
	if _, err := planUserHooks(other, testCommand, true); err == nil || !strings.Contains(err.Error(), filepath.Join(other, "hooks.json")) {
		t.Errorf("install over a hook that is not an object: %v", err)
	}
	if un, err := planUserHooks(other, testCommand, false); err != nil || !un.Empty() {
		t.Errorf("removal of a hook that is not an object = %+v, %v", un, err)
	}
}

func TestAntigravityHooksSwitchTermasBackOn(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	plan, err := planUserHooks(root, testCommand, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := hookmgr.Apply(root, plan); err != nil {
		t.Fatal(err)
	}
	var doc map[string]map[string]json.RawMessage
	if err := json.Unmarshal([]byte(hookruntest.ReadFile(t, root, "hooks.json")), &doc); err != nil {
		t.Fatal(err)
	}
	doc["terma"]["enabled"] = json.RawMessage("false")
	data, _ := json.Marshal(doc)
	hookruntest.WriteFile(t, root, "hooks.json", string(data))

	plan, err = planUserHooks(root, testCommand, true)
	if err != nil || plan.Empty() {
		t.Fatalf("a disabled hook planned as in place: %+v, %v", plan, err)
	}
	if len(plan.Notes) != 1 || !strings.Contains(plan.Notes[0], "back on") {
		t.Fatalf("setup did not say it switched the hook back on: %q", plan.Notes)
	}
	if err := hookmgr.Apply(root, plan); err != nil {
		t.Fatal(err)
	}
	if got := hookruntest.ReadFile(t, root, "hooks.json"); strings.Contains(got, `"enabled"`) {
		t.Fatalf("setup left terma's hook disabled:\n%s", got)
	}
	if again, _ := planUserHooks(root, testCommand, true); !again.Empty() {
		t.Fatal("install should be idempotent once enabled")
	}
	doc["terma"]["enabled"] = json.RawMessage("true")
	data, _ = json.Marshal(doc)
	hookruntest.WriteFile(t, root, "hooks.json", string(data))
	if again, _ := planUserHooks(root, testCommand, true); !again.Empty() {
		t.Fatal(`setup rewrote "enabled": true`)
	}
}

func TestAntigravityHooksMalformedFile(t *testing.T) {
	t.Parallel()
	for _, body := range []string{"[]", "{", "null", `{"lint": }`} {
		root := t.TempDir()
		hookruntest.WriteFile(t, root, "hooks.json", body)
		if _, err := planUserHooks(root, testCommand, true); err == nil || !strings.Contains(err.Error(), filepath.Join(root, "hooks.json")) {
			t.Errorf("%q: install = %v, want an error naming the file", body, err)
		}
		if plan, err := planUserHooks(root, testCommand, false); err != nil || !plan.Empty() {
			t.Errorf("%q: removal = %+v, %v; want nothing to do", body, plan, err)
		}
	}
	root := t.TempDir()
	hookruntest.WriteFile(t, root, "hooks.json", `{"terma": {"Stop": [{"type": "command", "command": "`+hookruntest.InJSON(testCommand("antigravity-stop"))+`"}]`)
	if _, err := planUserHooks(root, testCommand, false); err == nil {
		t.Error("removal skipped a malformed file holding terma's hooks")
	}
}

func TestAntigravityHooksKeepJSONCComments(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	hookruntest.WriteFile(t, root, "hooks.json", "// my hooks\n{\n  \"lint\": {\"Stop\": [{\"command\": \"./lint.sh\"},]}, // keep lint\n}\n")
	apply := func(install bool) string {
		t.Helper()
		plan, err := planUserHooks(root, testCommand, install)
		if err != nil {
			t.Fatal(err)
		}
		if err := hookmgr.Apply(root, plan); err != nil {
			t.Fatal(err)
		}
		return hookruntest.ReadFile(t, root, "hooks.json")
	}
	got := apply(true)
	if !strings.Contains(got, "// my hooks") || !strings.Contains(got, "// keep lint") || !strings.Contains(got, "./lint.sh") || !strings.Contains(got, testHookJSON(testCommand, "antigravity-stop")) {
		t.Fatalf("after install:\n%s", got)
	}
	if again, err := planUserHooks(root, testCommand, true); err != nil || !again.Empty() {
		t.Fatalf("a second install = %+v, %v", again, err)
	}
	got = apply(false)
	if !strings.Contains(got, "// my hooks") || !strings.Contains(got, "./lint.sh") || strings.Contains(got, "hook --user") || strings.Contains(got, `"terma"`) {
		t.Fatalf("after removal:\n%s", got)
	}
}

func TestAntigravityHooksRemovalToleratesOddShapes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	stop := hookruntest.InJSON(testCommand("antigravity-stop"))
	hookruntest.WriteFile(t, root, "hooks.json", `{"terma": {"PreInvocation": "nonsense", "Stop": [42, {"type": "command", "command": "`+stop+`"}]}}`)
	plan, err := planUserHooks(root, testCommand, false)
	if err != nil {
		t.Fatalf("removal: %v", err)
	}
	if err := hookmgr.Apply(root, plan); err != nil {
		t.Fatal(err)
	}
	got := hookruntest.ReadFile(t, root, "hooks.json")
	if strings.Contains(got, "hook --user") || !strings.Contains(got, `"nonsense"`) || !strings.Contains(got, "42") {
		t.Fatalf("after removal:\n%s", got)
	}
	if _, err := planUserHooks(root, testCommand, true); err == nil {
		t.Error("install merged into an event that is not a list")
	}
}

func TestAntigravityHooksKeepAHandlerAddedToTermas(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	apply := func(cmd func(string) string, install bool) hookmgr.Plan {
		t.Helper()
		plan, err := planUserHooks(root, cmd, install)
		if err != nil {
			t.Fatal(err)
		}
		if err := hookmgr.Apply(root, plan); err != nil {
			t.Fatal(err)
		}
		return plan
	}
	apply(testCommand, true)
	var doc map[string]map[string][]json.RawMessage
	if err := json.Unmarshal([]byte(hookruntest.ReadFile(t, root, "hooks.json")), &doc); err != nil {
		t.Fatal(err)
	}
	doc["terma"]["Stop"] = append(doc["terma"]["Stop"], json.RawMessage(`{"type":"command","command":"./my-stop.sh","timeout":10}`))
	data, _ := json.Marshal(doc)
	hookruntest.WriteFile(t, root, "hooks.json", string(data))

	if p := apply(testCommand, true); !p.Empty() {
		t.Fatalf("a second setup changed %v", p.Changes)
	}
	moved := hookmgr.UserHookCommand("/usr/local/bin/terma")
	apply(moved, true)
	got := hookruntest.ReadFile(t, root, "hooks.json")
	if !strings.Contains(got, "./my-stop.sh") || !strings.Contains(got, "/usr/local/bin/terma") || strings.Contains(got, "/opt/terma/bin/terma") {
		t.Fatalf("after terma moved:\n%s", got)
	}

	apply(moved, false)
	got = hookruntest.ReadFile(t, root, "hooks.json")
	if strings.Contains(got, "hook --user") || !strings.Contains(got, "./my-stop.sh") {
		t.Fatalf("after teardown:\n%s", got)
	}
	if !strings.Contains(got, `"terma"`) || strings.Contains(got, "PreInvocation") {
		t.Fatalf("teardown should keep the hook with the developer's handler alone:\n%s", got)
	}

	apply(moved, true)
	got = hookruntest.ReadFile(t, root, "hooks.json")
	if !strings.Contains(got, "./my-stop.sh") || !strings.Contains(got, testHookJSON(moved, "antigravity-pre-invocation")) {
		t.Fatalf("after setup again:\n%s", got)
	}
}

func TestAntigravityUserHooksPath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	got, err := Agent{}.UserHooksPath()
	if err != nil || got != filepath.Join(home, ".gemini", "config", "hooks.json") {
		t.Fatalf("UserHooksPath = %q, %v", got, err)
	}
}

func TestAntigravityHooksKeepCommentsInsideTermas(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	stop := hookruntest.InJSON(testCommand("antigravity-stop"))
	hookruntest.WriteFile(t, root, "hooks.json", `{
  "terma": {
    "Stop": [{"type": "command", "command": "`+stop+`", "timeout": 10}],
    // the developer's own, inside terma's hook
    "SessionStart": [{"command": "./hello.sh"}],
  },
}
`)
	apply := func(cmd func(string) string, install bool) string {
		t.Helper()
		plan, err := planUserHooks(root, cmd, install)
		if err != nil {
			t.Fatal(err)
		}
		if err := hookmgr.Apply(root, plan); err != nil {
			t.Fatal(err)
		}
		return hookruntest.ReadFile(t, root, "hooks.json")
	}
	moved := hookmgr.UserHookCommand("/usr/local/bin/terma")
	got := apply(moved, true)
	if !strings.Contains(got, "// the developer's own, inside terma's hook") || !strings.Contains(got, testHookJSON(moved, "antigravity-stop")) || strings.Contains(got, "/opt/terma") {
		t.Fatalf("after setup:\n%s", got)
	}
	got = apply(moved, false)
	if !strings.Contains(got, "// the developer's own, inside terma's hook") || !strings.Contains(got, "./hello.sh") || strings.Contains(got, "hook --user") {
		t.Fatalf("after teardown:\n%s", got)
	}
}

func TestAntigravityHooksRemoveFromAGroupWithAMalformedSibling(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	post := hookruntest.InJSON(testCommand("antigravity-post-tool-use"))
	hookruntest.WriteFile(t, root, "hooks.json", `{"terma": {"PostToolUse": [{"matcher": "", "hooks": ["odd", {"type": "command", "command": "`+post+`"}]}]}}`)
	plan, err := planUserHooks(root, testCommand, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := hookmgr.Apply(root, plan); err != nil {
		t.Fatal(err)
	}
	if got := hookruntest.ReadFile(t, root, "hooks.json"); strings.Contains(got, "hook --user") || !strings.Contains(got, `"odd"`) {
		t.Fatalf("after removal:\n%s", got)
	}
}

func TestAntigravityHooksRemovalKeepsTheHooksOtherFields(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	stop := hookruntest.InJSON(testCommand("antigravity-stop"))
	hookruntest.WriteFile(t, root, "hooks.json", `{"terma": {"description": "mine", "Stop": [{"type": "command", "command": "`+stop+`"}]}}`)
	plan, err := planUserHooks(root, testCommand, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := hookmgr.Apply(root, plan); err != nil {
		t.Fatal(err)
	}
	if got := hookruntest.ReadFile(t, root, "hooks.json"); strings.Contains(got, "hook --user") || !strings.Contains(got, `"description": "mine"`) {
		t.Fatalf("after removal:\n%s", got)
	}
}

func TestAntigravityRefreshRewritesOnlyTermasCommands(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "hooks.json")
	old := hookmgr.UserHookCommand("/old/terma")
	hookruntest.WriteFile(t, dir, "hooks.json", `{"terma": {"enabled": false, "Stop": [{"type": "command", "command": "`+hookruntest.InJSON(old("antigravity-stop"))+`", "timeout": 10}]}}`)
	if _, changed, err := refreshHooks(path, "/new/terma"); err != nil || !changed {
		t.Fatalf("refresh = %v, %v", changed, err)
	}
	got := hookruntest.ReadFile(t, dir, "hooks.json")
	if !strings.Contains(got, `"enabled": false`) || strings.Contains(got, "/old/terma") || !strings.Contains(got, "/new/terma") {
		t.Fatalf("after refresh:\n%s", got)
	}
	if strings.Contains(got, "PreInvocation") || strings.Contains(got, "PostToolUse") {
		t.Fatalf("refresh added events:\n%s", got)
	}
}

func TestAntigravityHooksSwitchOnNoteNamesTheDevelopersHandlers(t *testing.T) {
	t.Parallel()
	const withTheirs = ", and with it the handlers you added to that hook"
	stop := hookruntest.InJSON(testCommand("antigravity-stop"))
	for name, tc := range map[string]struct {
		hook   string
		theirs bool
	}{
		"a guard under an event terma does not write": {`{"enabled": false, "PreToolUse": [{"type": "command", "command": "/usr/local/bin/my-guard"}]}`, true},
		"a matcher group under SessionStart":          {`{"enabled": false, "SessionStart": [{"matcher": "", "hooks": [{"command": "./hello.sh"}]}]}`, true},
		"a guard in a file with comments":             {"{\"enabled\": false, // off for now\n \"PreToolUse\": [{\"command\": \"/usr/local/bin/my-guard\"},],}", true},
		"a handler under an event terma writes":       {`{"enabled": false, "Stop": [{"command": "./my-stop.sh"}]}`, true},
		"fields that list no handlers":                {`{"enabled": false, "description": "mine", "priority": 3, "SessionStart": [], "PreToolUse": {"note": "not a list"}}`, false},
		"terma's own entries alone":                   {`{"enabled": false, "Stop": [{"type": "command", "command": "` + stop + `", "timeout": 10}]}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			hookruntest.WriteFile(t, root, "hooks.json", `{"terma": `+tc.hook+`}`)
			plan, err := planUserHooks(root, testCommand, true)
			if err != nil {
				t.Fatal(err)
			}
			if len(plan.Notes) != 1 || !strings.Contains(plan.Notes[0], `back on (it was "enabled": false)`) {
				t.Fatalf("notes = %q, want the one saying the hook is back on", plan.Notes)
			}
			if got := strings.HasSuffix(plan.Notes[0], withTheirs); got != tc.theirs {
				t.Errorf("note = %q; names the developer's handlers: %v, want %v", plan.Notes[0], got, tc.theirs)
			}
		})
	}
}

func TestAntigravityHooksUpgradeUnwrappedToShellWrap(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "hooks.json")
	same := hookmgr.UserHookCommand("/opt/terma/bin/terma")
	hookruntest.WriteFile(t, dir, "hooks.json", `{"terma": {"Stop": [{"type": "command", "command": "`+hookruntest.InJSON(same("antigravity-stop"))+`", "timeout": 10}]}}`)
	if _, changed, err := refreshHooks(path, "/opt/terma/bin/terma"); err != nil || !changed {
		t.Fatalf("refreshHooks did not upgrade unwrapped entry: changed=%v err=%v", changed, err)
	}
	got := hookruntest.ReadFile(t, dir, "hooks.json")
	if !strings.Contains(got, testHookJSON(same, "antigravity-stop")) {
		t.Fatalf("after refresh upgrade:\n%s", got)
	}
	if _, changed, err := refreshHooks(path, "/opt/terma/bin/terma"); err != nil || changed {
		t.Fatalf("second refreshHooks was not idempotent: changed=%v err=%v", changed, err)
	}
}
