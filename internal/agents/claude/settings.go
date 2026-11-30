package claude

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

const envKey = "env"

type settingsFile struct {
	path      string
	writePath string
	root      map[string]json.RawMessage
	env       map[string]string
	existed   bool
	symlinked bool
	mode      fs.FileMode
}

func loadSettings(path string) (*settingsFile, error) {
	s := &settingsFile{
		path:      path,
		writePath: path,
		root:      map[string]json.RawMessage{},
		env:       map[string]string{},
		mode:      harness.SettingsMode,
	}

	writePath, symlinked, err := config.ResolveWritePath(path)
	if err != nil {
		return nil, err
	}
	s.writePath, s.symlinked = writePath, symlinked

	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	s.existed = true

	if info, statErr := os.Stat(path); statErr == nil {
		s.mode = info.Mode().Perm()
	}

	if len(bytes.TrimSpace(data)) == 0 {
		return s, nil
	}

	if err := json.Unmarshal(data, &s.root); err != nil {
		return nil, fmt.Errorf("parse %s: %w (fix or move the file, then retry)", path, err)
	}

	if raw, ok := s.root[envKey]; ok && len(raw) > 0 {
		if err := json.Unmarshal(raw, &s.env); err != nil {
			return nil, fmt.Errorf("parse %q in %s: %w (values must be strings)", envKey, path, err)
		}
	}
	if s.env == nil {
		s.env = map[string]string{}
	}
	return s, nil
}

func (s *settingsFile) merge(env map[string]string) {
	maps.Copy(s.env, env)
}

func (s *settingsFile) remove(keys []string) int {
	removed := 0
	for _, k := range keys {
		if _, ok := s.env[k]; ok {
			delete(s.env, k)
			removed++
		}
	}
	return removed
}

func (s *settingsFile) save(tighten bool) error {
	if len(s.env) == 0 {
		delete(s.root, envKey)
	} else {
		encoded, err := hookmgr.MarshalJSON(s.env, "", "")
		if err != nil {
			return fmt.Errorf("encode %q: %w", envKey, err)
		}
		s.root[envKey] = encoded
	}

	if len(s.root) == 0 && !s.symlinked {
		if !s.existed {
			return nil
		}
		if err := os.Remove(s.writePath); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove %s: %w", s.writePath, err)
		}
		return nil
	}

	data, err := hookmgr.MarshalJSON(s.root, "", "  ")
	if err != nil {
		return fmt.Errorf("encode %s: %w", s.writePath, err)
	}
	data = append(data, '\n')

	mode := s.mode
	if tighten && mode&0o077 != 0 {
		mode = harness.SettingsMode
	}

	if err := os.MkdirAll(filepath.Dir(s.writePath), 0o700); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(s.writePath), err)
	}
	return config.WriteFileAtomic(s.writePath, data, mode)
}

func (s *settingsFile) backup(replace bool) (string, error) {
	return harness.BackupFile(s.writePath, s.existed, replace)
}
