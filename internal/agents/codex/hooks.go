package codex

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
	"github.com/miradorlabs/terma-cli/internal/procinfo"
)

var codexHooks = []struct {
	Event   string
	Hook    string
	Async   bool
	Timeout int
	Matcher string
}{
	{"SessionStart", "codex-session-start", false, 10, ""},
	{"UserPromptSubmit", "codex-user-prompt-submit", false, 10, ""},
	{"PermissionRequest", "codex-permission-request", false, 10, ""},
	{"PreToolUse", "codex-pre-tool-use", false, 10, codexShellTool},
	{"PostToolUse", "codex-post-tool-use", true, 10, ""},
	{"Stop", "codex-stop", false, 3, ""},
	{"SessionEnd", "codex-session-end", false, 3, ""},
	{"SubagentStart", "codex-subagent-start", true, 10, ""},
	{"SubagentStop", "codex-subagent-stop", false, 3, ""},
}

type codexHookHandler struct {
	Type           string `json:"type"`
	Command        string `json:"command"`
	CommandWindows string `json:"commandWindows,omitempty"`
	Timeout        int    `json:"timeout,omitempty"`
	Async          bool   `json:"async,omitempty"`
}

var onWindows = runtime.GOOS == "windows"

func planUserHooks(codexHome string, command func(event string) string, install bool) (hookmgr.Plan, error) {
	if install && onWindows {
		c := command(codexHooks[0].Hook)
		if _, ok := hookmgr.WindowsHookCommand(hookmgr.SystemCmd(), c); !ok {
			return hookmgr.Plan{}, fmt.Errorf("no Windows hook command for %q: terma's path, or %s, holds a character cmd or PowerShell would not pass on as written", c, hookmgr.SystemCmd())
		}
	}
	own, err := ownGroupsFor(command, onWindows)
	if err != nil {
		return hookmgr.Plan{}, err
	}
	return hookmgr.MergeEventHooks(codexHome, hookmgr.HooksFile{Path: "hooks.json"}, own, install)
}

func ownGroupsFor(command func(event string) string, windows bool) ([]hookmgr.EventHook, error) {
	own := make([]hookmgr.EventHook, 0, len(codexHooks))
	for _, h := range codexHooks {
		handler := codexHookHandler{Type: "command", Command: command(h.Hook), Timeout: h.Timeout, Async: h.Async}
		if windows {
			handler.CommandWindows, _ = hookmgr.WindowsHookCommand(hookmgr.SystemCmd(), handler.Command)
		}
		entry, err := hookmgr.Group(h.Event, h.Matcher, handler)
		if err != nil {
			return nil, err
		}
		own = append(own, entry)
	}
	return own, nil
}

type Entry struct {
	Event   string
	Group   int
	Handler int
	Hash    string
}

func (e Entry) Key() string {
	var b strings.Builder
	for i, r := range e.Event {
		if r >= 'A' && r <= 'Z' {
			if i > 0 {
				b.WriteByte('_')
			}
			r += 'a' - 'A'
		}
		b.WriteRune(r)
	}
	return fmt.Sprintf("%s:%d:%d", b.String(), e.Group, e.Handler)
}

func termaEntriesIn(path string) ([]Entry, error) {
	before, err := hookmgr.ReadFile(path)
	if err != nil || before == nil {
		return nil, err
	}
	var doc struct {
		Hooks map[string][]struct {
			Matcher *string           `json:"matcher"`
			Hooks   []json.RawMessage `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(before, &doc); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	var out []Entry
	for _, h := range codexHooks {
		for g, group := range doc.Hooks[h.Event] {
			for i, handler := range group.Hooks {
				if hookmgr.CallsTerma(handler) {
					entry := Entry{Event: h.Event, Group: g, Handler: i}
					entry.Hash, err = codexEntryHash(entry, group.Matcher, handler)
					if err != nil {
						return nil, err
					}
					out = append(out, entry)
				}
			}
		}
	}
	return out, nil
}

func entriesOf(path, terma string) ([]Entry, error) {
	data, err := hookmgr.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, recorded := range hookmgr.TermaPaths(data) {
		named := strings.TrimSuffix(filepath.Base(recorded), ".exe") == "terma"
		if !named && recorded != terma && !procinfo.SameBinary(recorded, terma) {
			continue
		}
		entries, err := ownEntries(path, hookmgr.UserHookCommand(recorded))
		if err != nil {
			return nil, err
		}
		out = append(out, entries...)
	}
	return out, nil
}

func ownEntries(path string, command func(event string) string) ([]Entry, error) {
	data, err := hookmgr.ReadFile(path)
	if err != nil || data == nil {
		return nil, err
	}
	var doc struct {
		Hooks map[string][]json.RawMessage `json:"hooks"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	own, err := ownGroupsFor(command, onWindows)
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, h := range own {
		for g, raw := range doc.Hooks[h.Event] {
			if !hookmgr.SameHookEntry(raw, h.Entry) {
				continue
			}
			var group struct {
				Matcher *string           `json:"matcher"`
				Hooks   []json.RawMessage `json:"hooks"`
			}
			if err := json.Unmarshal(raw, &group); err != nil || len(group.Hooks) != 1 {
				continue
			}
			entry := Entry{Event: h.Event, Group: g}
			if entry.Hash, err = codexEntryHash(entry, group.Matcher, group.Hooks[0]); err != nil {
				return nil, err
			}
			out = append(out, entry)
		}
	}
	return out, nil
}

func codexEntryHash(entry Entry, matcher *string, raw json.RawMessage) (string, error) {
	var handler map[string]any
	if err := json.Unmarshal(raw, &handler); err != nil {
		return "", err
	}
	normalized := map[string]any{
		"type":    handler["type"],
		"command": handler["command"],
		"async":   false,
	}
	for _, key := range []string{"async", "timeout", "statusMessage", "additionalContextLimit"} {
		if v, ok := handler[key]; ok {
			normalized[key] = v
		}
	}
	if v, ok := handler["commandWindows"].(string); ok && onWindows {
		normalized["command"] = v
	}
	identity := map[string]any{"event_name": strings.SplitN(entry.Key(), ":", 2)[0], "hooks": []any{normalized}}
	if matcher != nil {
		identity["matcher"] = *matcher
	}
	b, err := hookmgr.MarshalJSON(identity, "", "")
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return fmt.Sprintf("sha256:%x", sum), nil
}

func managedRequirements(command func(event string) string) string {
	var b strings.Builder
	b.WriteString("# terma: hooks for every Codex session on this machine.\n[hooks]\n")
	for _, h := range codexHooks {
		fmt.Fprintf(&b, "\n[[hooks.%s]]\n", h.Event)
		if h.Matcher != "" {
			fmt.Fprintf(&b, "matcher = %s\n", tomlString(h.Matcher))
		}
		fmt.Fprintf(&b, "\n[[hooks.%s.hooks]]\ntype = \"command\"\ncommand = %s\ntimeout = %d\n", h.Event, tomlString(command(h.Hook)), h.Timeout)
		if h.Async {
			b.WriteString("async = true\n")
		}
	}
	return b.String()
}

func tomlString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s) + `"`
}
