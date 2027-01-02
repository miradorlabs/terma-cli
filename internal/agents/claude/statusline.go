package claude

import (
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
	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

const (
	claudeStatusLineKey  = "statusLine"
	statusLineMarker     = "terma hook statusline"
	statusLineRecordFile = "claude-statusline.json"
)

type statusLineRecord struct {
	Installed json.RawMessage `json:"installed"`
	Previous  json.RawMessage `json:"previous"`
}

func statusLineCommand(previous string) string {
	fallback := "exit 0"
	if strings.TrimSpace(previous) != "" {
		fallback = "exec /bin/sh -c " + statusline.Quote(previous)
	}
	return "command -v terma >/dev/null 2>&1 && exec " + statusLineMarker + " || " + fallback
}

func isStatusLineCommand(command string) bool {
	command = strings.TrimSpace(command)
	if strings.HasPrefix(command, "command -v terma >/dev/null 2>&1 && exec "+statusLineMarker+" || ") {
		return true
	}
	fields := strings.Fields(command)
	if len(fields) > 0 && fields[0] == "exec" {
		fields = fields[1:]
	}
	return len(fields) >= 3 && fields[0] == "terma" && fields[1] == "hook" && fields[2] == "statusline"
}

func isStatusLineOurs(command string) bool { return isStatusLineCommand(command) }

type statusLineEntry struct {
	Type    string
	Command string
	Options map[string]json.RawMessage
}

func parseStatusLine(raw json.RawMessage) (*statusLineEntry, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("statusLine is not an object: %w", err)
	}
	e := &statusLineEntry{Options: map[string]json.RawMessage{}}
	for k, v := range obj {
		switch k {
		case "type":
			_ = json.Unmarshal(v, &e.Type)
		case "command":
			if err := json.Unmarshal(v, &e.Command); err != nil {
				return nil, fmt.Errorf("statusLine.command is not a string")
			}
		default:
			e.Options[k] = v
		}
	}
	return e, nil
}

func (c exporter) InstallStatusLine() (bool, error) {
	if c.root != "" {
		return false, errors.New("the status line is a user setting; Terma does not write it into a repository")
	}
	path, err := c.ConfigPath()
	if err != nil {
		return false, err
	}
	s, err := loadSettings(path)
	if err != nil {
		return false, err
	}
	raw := s.root[claudeStatusLineKey]
	prev, err := parseStatusLine(raw)
	if err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	if prev != nil && prev.Type != "" && prev.Type != "command" {
		return false, fmt.Errorf("%s: statusLine.type %q is not one Terma can wrap", path, prev.Type)
	}
	if prev != nil && isStatusLineOurs(prev.Command) {
		return false, nil
	}

	entry := map[string]json.RawMessage{}
	previousCommand := ""
	if prev != nil {
		maps.Copy(entry, prev.Options)
		previousCommand = prev.Command
	}
	entry["type"] = json.RawMessage(`"command"`)
	cmdJSON, _ := hookmgr.MarshalJSON(statusLineCommand(previousCommand), "", "")
	entry["command"] = cmdJSON
	installed, err := hookmgr.MarshalJSON(entry, "", "")
	if err != nil {
		return false, err
	}

	rec := statusLineRecord{Installed: installed, Previous: raw}
	if len(raw) == 0 {
		rec.Previous = json.RawMessage("null")
	}
	before, err := loadStatusLineRecord(c.dir, path)
	if err != nil {
		return false, fmt.Errorf("%w: %w", config.ErrStateWrite, err)
	}
	if err := saveStatusLineRecord(c.dir, path, &rec); err != nil {
		return false, fmt.Errorf("%w: %w", config.ErrStateWrite, err)
	}
	s.root[claudeStatusLineKey] = installed
	if err := s.save(false); err != nil {
		return false, restoreStatusLineRecord(c.dir, path, before, err)
	}
	return true, nil
}

func (c exporter) RefreshStatusLine() (string, bool, error) {
	if c.root != "" {
		return "", false, nil
	}
	path, err := c.ConfigPath()
	if err != nil {
		return "", false, err
	}
	s, err := loadSettings(path)
	if err != nil {
		return path, false, err
	}
	cur, err := parseStatusLine(s.root[claudeStatusLineKey])
	if err != nil || cur == nil || !isStatusLineOurs(cur.Command) {
		return path, false, nil
	}
	rec, err := loadStatusLineRecord(c.dir, path)
	if err != nil || rec == nil {
		return path, false, err
	}
	prev, err := parseStatusLine(rec.Previous)
	if err != nil {
		return path, false, fmt.Errorf("%s: %w", statusLineRecordFile, err)
	}
	previousCommand := ""
	if prev != nil {
		previousCommand = prev.Command
	}
	want := statusLineCommand(previousCommand)
	if cur.Command == want {
		return path, false, nil
	}
	entry := maps.Clone(cur.Options)
	entry["type"] = json.RawMessage(`"command"`)
	entry["command"], _ = hookmgr.MarshalJSON(want, "", "")
	installed, err := hookmgr.MarshalJSON(entry, "", "")
	if err != nil {
		return path, false, err
	}
	before := *rec
	next := *rec
	next.Installed = installed
	if err := saveStatusLineRecord(c.dir, path, &next); err != nil {
		return path, false, fmt.Errorf("%w: %w", config.ErrStateWrite, err)
	}
	s.root[claudeStatusLineKey] = installed
	if err := s.save(false); err != nil {
		return path, false, restoreStatusLineRecord(c.dir, path, &before, err)
	}
	return path, true, nil
}

func (c exporter) RemoveStatusLine() (bool, error) {
	if c.root != "" {
		return false, nil
	}
	path, err := c.ConfigPath()
	if err != nil {
		return false, err
	}
	s, err := loadSettings(path)
	if err != nil {
		return false, err
	}
	rec, err := loadStatusLineRecord(c.dir, path)
	if err != nil {
		return false, fmt.Errorf("%w: %w", config.ErrStateWrite, err)
	}
	cur, err := parseStatusLine(s.root[claudeStatusLineKey])
	if err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	if cur == nil || !isStatusLineOurs(cur.Command) {
		return false, deleteStatusLineRecord(c.dir, path)
	}
	switch {
	case rec == nil:
		delete(s.root, claudeStatusLineKey)
	case string(rec.Previous) == "null" || len(rec.Previous) == 0:
		delete(s.root, claudeStatusLineKey)
	default:
		s.root[claudeStatusLineKey] = rec.Previous
	}
	if err := s.save(false); err != nil {
		return false, err
	}
	return true, deleteStatusLineRecord(c.dir, path)
}

func (c exporter) StatusLineState(cwd string) (agents.StatusLineState, error) {
	path, err := c.ConfigPath()
	if err != nil {
		return agents.StatusLineState{}, err
	}
	st := agents.StatusLineState{ConfigPath: path}
	s, err := loadSettings(path)
	if err != nil {
		return st, err
	}
	rec, err := loadStatusLineRecord(c.dir, path)
	if err != nil {
		return st, err
	}
	cur, err := parseStatusLine(s.root[claudeStatusLineKey])
	if err != nil {
		return st, err
	}
	if cur != nil && isStatusLineOurs(cur.Command) {
		st.Installed = true
		if rec != nil {
			if prev, err := parseStatusLine(rec.Previous); err == nil && prev != nil {
				st.Renderer = prev.Command
			}
		}
	} else if rec != nil {
		st.Replaced = true
	}
	st.Overrides = statusLineOverrides(cwd, path)
	return st, nil
}

func statusLineRenderer(dir string) (string, error) {
	path, err := exporter{}.ConfigPath()
	if err != nil {
		return "", err
	}
	rec, err := loadStatusLineRecord(dir, path)
	if err != nil || rec == nil {
		return "", err
	}
	prev, err := parseStatusLine(rec.Previous)
	if err != nil || prev == nil {
		return "", err
	}
	return prev.Command, nil
}

func statusLineOverrides(cwd, userPath string) []string {
	var candidates []string
	if cwd != "" {
		for _, p := range []string{
			filepath.Join(cwd, ".claude", "settings.local.json"),
			filepath.Join(cwd, ".claude", "settings.json"),
		} {
			if userPath != "" && sameFile(p, userPath) {
				continue
			}
			candidates = append(candidates, p)
		}
	}
	switch runtime.GOOS {
	case "darwin":
		candidates = append(candidates, "/Library/Application Support/ClaudeCode/managed-settings.json")
	case "linux":
		candidates = append(candidates, "/etc/claude-code/managed-settings.json")
	}
	var out []string
	for _, p := range candidates {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var doc map[string]json.RawMessage
		if json.Unmarshal(data, &doc) != nil {
			continue
		}
		if raw, ok := doc[claudeStatusLineKey]; ok && len(raw) > 0 && string(raw) != "null" {
			out = append(out, p)
		}
	}
	return out
}

func statusLineRecordPath(dir string) string {
	return filepath.Join(dir, config.SetupDir, statusLineRecordFile)
}

func loadStatusLineRecords(dir string) (map[string]*statusLineRecord, error) {
	path := statusLineRecordPath(dir)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]*statusLineRecord{}, nil
	}
	if err != nil {
		return nil, err
	}
	recs := map[string]*statusLineRecord{}
	if err := json.Unmarshal(data, &recs); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return recs, nil
}

func saveStatusLineRecords(dir string, recs map[string]*statusLineRecord) error {
	path := statusLineRecordPath(dir)
	if len(recs) == 0 {
		err := os.Remove(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	return config.WriteJSON(path, recs, harness.SettingsMode)
}

func loadStatusLineRecord(dir, configPath string) (*statusLineRecord, error) {
	recs, err := loadStatusLineRecords(dir)
	if err != nil {
		return nil, err
	}
	return recs[config.PathKey(recs, configPath)], nil
}

func updateStatusLineRecords(dir string, edit func(map[string]*statusLineRecord)) error {
	return flock.Locked(statusLineRecordPath(dir), harness.RecordLockWait, func() error {
		recs, err := loadStatusLineRecords(dir)
		if err != nil {
			return err
		}
		edit(recs)
		return saveStatusLineRecords(dir, recs)
	})
}

func saveStatusLineRecord(dir, configPath string, rec *statusLineRecord) error {
	return updateStatusLineRecords(dir, func(recs map[string]*statusLineRecord) { recs[config.PathKey(recs, configPath)] = rec })
}

func restoreStatusLineRecord(dir, configPath string, before *statusLineRecord, cause error) error {
	err := updateStatusLineRecords(dir, func(recs map[string]*statusLineRecord) {
		if before == nil {
			delete(recs, config.PathKey(recs, configPath))
		} else {
			recs[config.PathKey(recs, configPath)] = before
		}
	})
	if err != nil {
		return errors.Join(cause, fmt.Errorf("%w: restore %s: %w", config.ErrStateWrite, statusLineRecordFile, err))
	}
	return cause
}

func deleteStatusLineRecord(dir, configPath string) error {
	if err := updateStatusLineRecords(dir, func(recs map[string]*statusLineRecord) { delete(recs, config.PathKey(recs, configPath)) }); err != nil {
		return fmt.Errorf("%w: %w", config.ErrStateWrite, err)
	}
	return nil
}
