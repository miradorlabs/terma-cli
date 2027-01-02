package antigravity

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/statusline"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
	"github.com/tailscale/hujson"
)

const (
	antigravityStatusLineKey    = "statusLine"
	antigravityStatusLineEvent  = "antigravity-statusline"
	antigravityStatusLineMarker = "terma hook " + antigravityStatusLineEvent
	antigravityStatusLineRecord = "antigravity-statusline.json"
)

type antigravityStatusLineRecordEntry struct {
	Previous string `json:"previous,omitempty"`
	Renderer string `json:"renderer,omitempty"`
	Before   []byte `json:"before,omitempty"`
	Existed  bool   `json:"existed"`
	After    string `json:"after"`
}

func antigravitySettingsPath() (string, error) {
	home, err := os.UserHomeDir()
	return filepath.Join(home, ".gemini", "antigravity-cli", "settings.json"), err
}

func antigravityStatusLineCommand(previous string) string {
	fallback := "exit 0"
	if strings.TrimSpace(previous) != "" {
		fallback = "exec /bin/sh -c " + statusline.Quote(previous)
	}
	return "command -v terma >/dev/null 2>&1 && exec " + antigravityStatusLineMarker + " || " + fallback
}

func isAntigravityStatusLineOurs(command string) bool {
	command = strings.TrimSpace(command)
	if strings.HasPrefix(command, "command -v terma >/dev/null 2>&1 && exec "+antigravityStatusLineMarker+" || ") {
		return true
	}
	fields := strings.Fields(command)
	if len(fields) > 0 && fields[0] == "exec" {
		fields = fields[1:]
	}
	return len(fields) >= 3 && fields[0] == "terma" && fields[1] == "hook" && fields[2] == antigravityStatusLineEvent
}

type antigravityStatusLineEntry map[string]json.RawMessage

func (s antigravityStatusLineEntry) str(key string) (string, error) {
	raw, ok := s[key]
	if !ok {
		return "", nil
	}
	var v string
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", fmt.Errorf("statusLine.%s is not a string", key)
	}
	return v, nil
}

func (s antigravityStatusLineEntry) disabled() bool {
	var on bool
	raw, ok := s["enabled"]
	return ok && json.Unmarshal(raw, &on) == nil && !on
}

func parseAntigravityStatusLine(raw string) (antigravityStatusLineEntry, error) {
	if raw == "" || raw == "null" {
		return nil, nil
	}
	std, err := hujson.Standardize([]byte(raw))
	if err != nil {
		return nil, errors.New("statusLine is not an object")
	}
	var s antigravityStatusLineEntry
	if err := json.Unmarshal(std, &s); err != nil || s == nil {
		return nil, errors.New("statusLine is not an object")
	}
	return s, nil
}

func hashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (a Agent) InstallStatusLine() (bool, error) {
	if runtime.GOOS == "windows" {
		return false, errors.New("the status line of agy is not wrapped on Windows")
	}
	path, err := antigravitySettingsPath()
	if err != nil {
		return false, err
	}
	s, err := loadAntigravitySettings(path)
	if err != nil {
		return false, err
	}
	previous := s.raw(antigravityStatusLineKey)
	prev, err := parseAntigravityStatusLine(previous)
	if err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	renderer := ""
	entry := map[string]json.RawMessage{}
	if prev != nil {
		typ, err := prev.str("type")
		if err != nil {
			return false, fmt.Errorf("%s: %w", path, err)
		}
		if typ != "" && typ != "command" {
			return false, fmt.Errorf("%s: statusLine.type %q is not one Terma can wrap", path, typ)
		}
		command, err := prev.str("command")
		if err != nil {
			return false, fmt.Errorf("%s: %w", path, err)
		}
		if isAntigravityStatusLineOurs(command) {
			if !prev.disabled() {
				return false, nil
			}
			delete(prev, "enabled")
			return a.rewriteStatusLine(path, s, prev)
		}
		maps.Copy(entry, prev)
		if !prev.disabled() {
			renderer = command
		}
	}
	if renderer == "" {
		delete(entry, "enabled")
		entry["stack_with_default"] = json.RawMessage("true")
	}
	entry["type"] = json.RawMessage(`"command"`)
	entry["command"], _ = hookmgr.MarshalJSON(antigravityStatusLineCommand(renderer), "", "")
	installed, err := hookmgr.MarshalJSON(entry, "", "")
	if err != nil {
		return false, err
	}
	if err := s.set(antigravityStatusLineKey, string(installed)); err != nil {
		return false, err
	}
	after := s.pack()
	rec := antigravityStatusLineRecordEntry{Previous: previous, Renderer: renderer, Before: s.data, Existed: s.existed, After: hashBytes(after)}
	before, err := a.statusLineRecord(path)
	if err != nil {
		return false, fmt.Errorf("%w: %w", config.ErrStateWrite, err)
	}
	if err := a.updateStatusLineRecords(func(recs map[string]*antigravityStatusLineRecordEntry) { recs[config.PathKey(recs, path)] = &rec }); err != nil {
		return false, fmt.Errorf("%w: %w", config.ErrStateWrite, err)
	}
	if err := s.write(after); err != nil {
		return false, a.restoreStatusLineRecord(path, before, err)
	}
	return true, nil
}

func (a Agent) RefreshMachine() (string, bool, error) {
	return a.refreshMachine(true)
}

func (a Agent) RefreshMachineStatic() (string, bool, error) {
	return a.refreshMachine(false)
}

func (a Agent) refreshMachine(includeBare bool) (string, bool, error) {
	var changed []string
	hooks, updated, hookErr := a.refreshHooks(includeBare)
	if updated && hooks != "" {
		changed = append(changed, hooks)
	}
	status, updated, statusErr := a.refreshStatusLine()
	if updated && status != "" {
		changed = append(changed, status)
	}
	return strings.Join(changed, ", "), len(changed) > 0, errors.Join(hookErr, statusErr)
}

func (a Agent) refreshStatusLine() (string, bool, error) {
	path, err := antigravitySettingsPath()
	if err != nil || runtime.GOOS == "windows" {
		return path, false, err
	}
	rec, err := a.statusLineRecord(path)
	if err != nil || rec == nil {
		return path, false, err
	}
	s, err := loadAntigravitySettings(path)
	if err != nil {
		return path, false, err
	}
	cur, err := parseAntigravityStatusLine(s.raw(antigravityStatusLineKey))
	if err != nil || cur == nil {
		return path, false, nil
	}
	command, _ := cur.str("command")
	want := antigravityStatusLineCommand(rec.Renderer)
	if !isAntigravityStatusLineOurs(command) || command == want {
		return path, false, nil
	}
	cur["command"], _ = hookmgr.MarshalJSON(want, "", "")
	changed, err := a.rewriteStatusLine(path, s, cur)
	return path, changed, err
}

func (a Agent) rewriteStatusLine(path string, s *antigravitySettings, entry antigravityStatusLineEntry) (bool, error) {
	installed, err := hookmgr.MarshalJSON(map[string]json.RawMessage(entry), "", "")
	if err != nil {
		return false, err
	}
	if err := s.set(antigravityStatusLineKey, string(installed)); err != nil {
		return false, err
	}
	after := s.pack()
	rec, err := a.statusLineRecord(path)
	if err != nil {
		return false, fmt.Errorf("%w: %w", config.ErrStateWrite, err)
	}
	if rec == nil {
		if err := s.write(after); err != nil {
			return false, err
		}
		return true, nil
	}
	before := *rec
	next := *rec
	if hashBytes(s.data) == next.After {
		next.After = hashBytes(after)
	} else {
		next.After, next.Before = "", nil
	}
	if err := a.updateStatusLineRecords(func(recs map[string]*antigravityStatusLineRecordEntry) { recs[config.PathKey(recs, path)] = &next }); err != nil {
		return false, fmt.Errorf("%w: %w", config.ErrStateWrite, err)
	}
	if err := s.write(after); err != nil {
		return false, a.restoreStatusLineRecord(path, &before, err)
	}
	return true, nil
}

func (a Agent) RemoveStatusLine() (bool, error) {
	path, err := antigravitySettingsPath()
	if err != nil {
		return false, err
	}
	rec, err := a.statusLineRecord(path)
	if err != nil {
		return false, fmt.Errorf("%w: %w", config.ErrStateWrite, err)
	}
	s, err := loadAntigravitySettings(path)
	var cur antigravityStatusLineEntry
	if err == nil {
		if cur, err = parseAntigravityStatusLine(s.raw(antigravityStatusLineKey)); err != nil {
			err = fmt.Errorf("%s: %w", path, err)
		}
	}
	if err != nil {
		if rec == nil {
			return false, nil
		}
		data, readErr := os.ReadFile(path)
		if errors.Is(readErr, fs.ErrNotExist) || readErr == nil && !bytes.Contains(data, []byte(antigravityStatusLineMarker)) {
			return false, a.deleteStatusLineRecord(path)
		}
		return false, err
	}
	command, _ := cur.str("command")
	if cur == nil || !isAntigravityStatusLineOurs(command) {
		return false, a.deleteStatusLineRecord(path)
	}
	switch {
	case rec != nil && s.existed && hashBytes(s.data) == rec.After && !rec.Existed:
		if err := config.RemoveExternalFile(path); err != nil {
			return false, err
		}
	case rec != nil && s.existed && hashBytes(s.data) == rec.After:
		if err := s.write(rec.Before); err != nil {
			return false, err
		}
	default:
		if rec == nil || rec.Previous == "" {
			s.remove(antigravityStatusLineKey)
		} else if err := s.set(antigravityStatusLineKey, rec.Previous); err != nil {
			return false, err
		}
		if err := s.write(s.pack()); err != nil {
			return false, err
		}
	}
	return true, a.deleteStatusLineRecord(path)
}

func (a Agent) StatusLineState(string) (agents.StatusLineState, error) {
	path, err := antigravitySettingsPath()
	st := agents.StatusLineState{ConfigPath: path}
	if err != nil {
		return st, err
	}
	s, err := loadAntigravitySettings(path)
	if err != nil {
		return st, err
	}
	rec, err := a.statusLineRecord(path)
	if err != nil {
		return st, err
	}
	cur, err := parseAntigravityStatusLine(s.raw(antigravityStatusLineKey))
	if err != nil {
		return st, err
	}
	command, _ := cur.str("command")
	switch {
	case cur != nil && isAntigravityStatusLineOurs(command) && !cur.disabled():
		st.Installed = true
		if rec != nil {
			st.Renderer, st.Stacked = rec.Renderer, rec.Renderer == ""
		}
	case cur != nil && isAntigravityStatusLineOurs(command):
		st.Disabled = true
	case rec != nil:
		st.Replaced = true
	}
	return st, nil
}

func statusLineRenderer(dir string) (string, error) {
	path, err := antigravitySettingsPath()
	if err != nil {
		return "", err
	}
	rec, err := Agent{ConfigDir: dir}.statusLineRecord(path)
	if err != nil || rec == nil {
		return "", err
	}
	return rec.Renderer, nil
}
