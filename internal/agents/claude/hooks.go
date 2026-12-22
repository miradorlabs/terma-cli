package claude

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

var claudeHooks = []struct {
	Event   string
	Matcher string
	Hook    string
}{
	{"SessionStart", "", "session-start"},
	{"SessionEnd", "", "session-end"},
	{"PostToolUse", "Edit|Write|MultiEdit|NotebookEdit|Agent|Task|Bash", "post-tool-use"},
	{"PostToolUseFailure", "", "post-tool-use-failure"},
	{"PostToolBatch", "", "post-tool-batch"},
	{"Interrupt", "user", "interrupt"},
	{"Stop", "", "stop"},
	{"StopFailure", "", "stop-failure"},
	{"UserPromptSubmit", "", "user-prompt-submit"},
	{"SubagentStart", "", "subagent-start"},
	{"SubagentStop", "", "subagent-stop"},
}

const newEventsVersion = "2.1.335"

var newEvents = map[string]bool{"Interrupt": true, "PostToolBatch": true}

var claudeVersion = func() string {
	path, err := exec.LookPath("claude")
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	for _, name := range []string{filepath.Base(path), filepath.Base(filepath.Dir(path))} {
		if versionAtLeast(name, "0.0.0") {
			return name
		}
	}
	return ""
}

func planUserHooks(configDir string, command func(event string) string, install bool) (hookmgr.Plan, error) {
	return planClaude(configDir, "settings.json", command, install, supportsNewEvents(claudeVersion()))
}

func planClaude(root, path string, command func(event string) string, install, newer bool) (hookmgr.Plan, error) {
	own, err := claudeEventHooks(command, newer)
	if err != nil {
		return hookmgr.Plan{}, err
	}
	return hookmgr.MergeEventHooks(root, hookmgr.HooksFile{Path: path}, own, install)
}

func claudeEventHooks(command func(event string) string, newer bool) ([]hookmgr.EventHook, error) {
	type hookCmd struct {
		Type    string `json:"type"`
		Command string `json:"command"`
		Timeout int    `json:"timeout,omitempty"`
	}
	own := make([]hookmgr.EventHook, 0, len(claudeHooks)+1)
	for _, h := range claudeHooks {
		if newEvents[h.Event] && !newer {
			own = append(own, hookmgr.EventHook{Event: h.Event})
			continue
		}
		entry, err := hookmgr.Group(h.Event, h.Matcher, hookCmd{Type: "command", Command: command(h.Hook), Timeout: 10})
		if err != nil {
			return nil, err
		}
		own = append(own, entry)
	}
	return append(own, hookmgr.EventHook{Event: "PreToolUse"}), nil
}

func refreshUserHooks(path string) (bool, error) {
	data, err := hookmgr.ReadFile(path)
	if err != nil || data == nil {
		return false, err
	}
	termas := hookmgr.TermaPaths(data)
	if len(termas) != 1 {
		return false, nil
	}
	dir := filepath.Dir(path)
	plan, err := planClaude(dir, filepath.Base(path), hookmgr.UserHookCommand(termas[0]), true, supportsNewEvents(claudeVersion()))
	if err != nil || plan.Empty() {
		return false, err
	}
	if err := hookmgr.ApplyThroughLinks(dir, plan); err != nil {
		return false, err
	}
	return true, nil
}

func managedSettings(command func(event string) string) ([]byte, error) {
	dir, err := os.MkdirTemp("", "terma-managed")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	plan, err := planClaude(dir, "managed-settings.json", command, true, true)
	if err != nil {
		return nil, err
	}
	if err := hookmgr.Apply(dir, plan); err != nil {
		return nil, err
	}
	return os.ReadFile(filepath.Join(dir, "managed-settings.json"))
}

func supportsNewEvents(version string) bool {
	return strings.TrimSpace(version) == "" || versionAtLeast(version, newEventsVersion)
}

func versionAtLeast(version, minimum string) bool {
	parse := func(v string) []int {
		var out []int
		for _, part := range strings.SplitN(strings.TrimPrefix(strings.TrimSpace(v), "v"), ".", 3) {
			n, err := strconv.Atoi(strings.TrimRightFunc(part, func(r rune) bool { return r < '0' || r > '9' }))
			if err != nil {
				return nil
			}
			out = append(out, n)
		}
		return out
	}
	got, want := parse(version), parse(minimum)
	return len(got) == 3 && slices.Compare(got, want) >= 0
}
