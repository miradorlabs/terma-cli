package harness

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/config"
)

type Journal struct {
	Harness    string `json:"harness"`
	ConfigPath string `json:"config_path"`

	Installed         map[string]string  `json:"installed"`
	Previous          map[string]*string `json:"previous"`
	Cleared           map[string]string  `json:"cleared,omitempty"`
	ClearedSettings   map[string]string  `json:"cleared_settings,omitempty"`
	InstalledSettings map[string]string  `json:"installed_settings,omitempty"`
	PreviousSettings  map[string]*string `json:"previous_settings,omitempty"`
	ProjectID         string             `json:"project_id,omitempty"`
	ConfigMode        *fs.FileMode       `json:"config_mode,omitempty"`
}

func JournalPath(dir, harness, configPath string) string {
	sum := sha256.Sum256([]byte(configPath))
	name := fmt.Sprintf("%s-%s.json", harness, hex.EncodeToString(sum[:])[:12])
	path := filepath.Join(dir, config.SetupDir, name)
	if _, err := os.Lstat(path); err == nil {
		return path
	}
	for other, recorded := range journals(dir, harness) {
		if config.SamePath(recorded, configPath) {
			return other
		}
	}
	return path
}

func journals(dir, harness string) map[string]string {
	records, _ := filepath.Glob(filepath.Join(dir, config.SetupDir, harness+"-*.json"))
	configs := map[string]string{}
	for _, record := range records {
		var j Journal
		if data, err := os.ReadFile(record); err == nil && json.Unmarshal(data, &j) == nil && j.Harness == harness && j.ConfigPath != "" {
			configs[record] = j.ConfigPath
		}
	}
	return configs
}

func LoadJournal(dir, harness, configPath string) (*Journal, error) {
	path := JournalPath(dir, harness, configPath)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	var j Journal
	if err := json.Unmarshal(data, &j); err != nil {
		return nil, fmt.Errorf("parse %s: %w (repair or remove it explicitly, then retry)", path, err)
	}
	if !config.SamePath(j.ConfigPath, configPath) {
		return nil, nil
	}
	if j.Harness != harness || j.ConfigPath == "" || j.Installed == nil || j.Previous == nil {
		return nil, fmt.Errorf("parse %s: incomplete telemetry journal (repair or remove it explicitly, then retry)", path)
	}
	for key := range j.Installed {
		if _, ok := j.Previous[key]; !ok {
			return nil, fmt.Errorf("parse %s: missing previous value for %s (repair or remove it explicitly, then retry)", path, key)
		}
	}
	if j.InstalledSettings == nil {
		j.InstalledSettings = map[string]string{}
	}
	if j.PreviousSettings == nil {
		j.PreviousSettings = map[string]*string{}
	}
	for key := range j.InstalledSettings {
		if _, ok := j.PreviousSettings[key]; !ok {
			return nil, fmt.Errorf("parse %s: missing previous value for setting %s (repair or remove it explicitly, then retry)", path, key)
		}
	}
	j.separate()
	return &j, nil
}

func (j *Journal) Save(dir string) error {
	j.separate()
	return config.WriteJSON(JournalPath(dir, j.Harness, j.ConfigPath), j, SettingsMode)
}

func (j *Journal) separate() {
	foldCleared(j.Installed, j.Previous, j.Cleared)
	foldCleared(j.InstalledSettings, j.PreviousSettings, j.ClearedSettings)
}

func foldCleared(installed map[string]string, previous map[string]*string, cleared map[string]string) {
	for key, value := range cleared {
		if _, owned := installed[key]; !owned {
			continue
		}
		if previous[key] == nil {
			previous[key] = &value
		}
		delete(cleared, key)
	}
}

func clearOver(installed map[string]string, previous map[string]*string, cleared, clearing map[string]string) {
	for key, value := range clearing {
		prior, owned := installed[key]
		owner := previous[key]
		delete(installed, key)
		delete(previous, key)
		switch {
		case !owned || value != prior:
			cleared[key] = value
		case owner != nil:
			cleared[key] = *owner
		default:
			delete(cleared, key)
		}
	}
}

func DeleteJournal(dir, harness, configPath string) error {
	path := JournalPath(dir, harness, configPath)
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	_ = os.Remove(filepath.Dir(path))
	return nil
}

func NewJournal(
	harnessName, configPath string,
	existing, installing map[string]string,
	cleared, clearedSettings map[string]string,
	previous *Journal,
) *Journal {
	j := &Journal{
		Harness:           harnessName,
		ConfigPath:        configPath,
		Installed:         make(map[string]string, len(installing)),
		Previous:          make(map[string]*string, len(installing)),
		Cleared:           map[string]string{},
		ClearedSettings:   map[string]string{},
		InstalledSettings: map[string]string{},
		PreviousSettings:  map[string]*string{},
	}

	if previous != nil {
		for key, installed := range previous.Installed {
			if _, overwritten := installing[key]; overwritten {
				continue
			}
			j.Installed[key] = installed
			j.Previous[key] = CloneString(previous.Previous[key])
		}
		maps.Copy(j.Cleared, previous.Cleared)
		maps.Copy(j.ClearedSettings, previous.ClearedSettings)
		for key, installed := range previous.InstalledSettings {
			j.InstalledSettings[key] = installed
			j.PreviousSettings[key] = CloneString(previous.PreviousSettings[key])
		}
	}

	clearOver(j.Installed, j.Previous, j.Cleared, cleared)
	clearOver(j.InstalledSettings, j.PreviousSettings, j.ClearedSettings, clearedSettings)

	for key, value := range installing {
		j.Installed[key] = value
		current, present := existing[key]
		if !present {
			current, present = j.Cleared[key]
		}
		delete(j.Cleared, key)
		if previous != nil {
			if priorInstalled, owned := previous.Installed[key]; owned && present && current == priorInstalled {
				j.Previous[key] = CloneString(previous.Previous[key])
				continue
			}
		}
		if present {
			j.Previous[key] = &current
		} else {
			j.Previous[key] = nil
		}
	}
	return j
}

func CloneString(value *string) *string {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

func (j *Journal) Apply(env map[string]string) (DisconnectResult, *Journal) {
	var result DisconnectResult
	remaining := &Journal{
		Harness:           j.Harness,
		ConfigPath:        j.ConfigPath,
		ConfigMode:        j.ConfigMode,
		Installed:         map[string]string{},
		Previous:          map[string]*string{},
		Cleared:           map[string]string{},
		ClearedSettings:   map[string]string{},
		InstalledSettings: map[string]string{},
		PreviousSettings:  map[string]*string{},
	}

	for key, installed := range j.Installed {
		current, present := env[key]
		if !present || current != installed {
			result.Skipped = append(result.Skipped, key)
			remaining.Installed[key] = installed
			remaining.Previous[key] = CloneString(j.Previous[key])
			continue
		}

		if prior := j.Previous[key]; prior != nil {
			env[key] = *prior
			result.Restored++
		} else {
			delete(env, key)
			result.Removed++
		}
	}

	for key, value := range j.Cleared {
		if _, taken := env[key]; !taken {
			env[key] = value
			result.Restored++
		} else {
			result.Skipped = append(result.Skipped, key)
			remaining.Cleared[key] = value
		}
	}
	return result, remaining
}

func (j *Journal) Empty() bool {
	return len(j.Installed) == 0 && len(j.Cleared) == 0 && len(j.ClearedSettings) == 0 &&
		len(j.InstalledSettings) == 0
}

func JournaledConfigs(dir, harness string) []string {
	var paths []string
	for _, path := range journals(dir, harness) {
		if _, err := os.Stat(path); err == nil {
			paths = append(paths, path)
		}
	}
	slices.Sort(paths)
	return paths
}

func PruneJournals(dir string) {
	entries, err := os.ReadDir(filepath.Join(dir, config.SetupDir))
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, config.SetupDir, entry.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var record struct {
			ConfigPath string `json:"config_path"`
		}
		if json.Unmarshal(data, &record) != nil || record.ConfigPath == "" {
			continue
		}
		if _, err := os.Stat(record.ConfigPath); errors.Is(err, fs.ErrNotExist) {
			_ = os.Remove(path)
		}
	}
}
