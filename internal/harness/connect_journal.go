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

// Journal records what a connect changed, so a disconnect restores exactly that: a key is
// Terma's only while it holds what Terma wrote. It can hold a previous credential (0600).
type Journal struct {
	Harness    string `json:"harness"`
	ConfigPath string `json:"config_path"`

	Installed map[string]string `json:"installed"`
	// Previous is what each key held before; nil means absent, which restores differently from empty.
	Previous map[string]*string `json:"previous"`
	// Cleared holds conflicting settings --force removed, so disconnect can put them back.
	Cleared map[string]string `json:"cleared,omitempty"`
	// ClearedSettings is Cleared for top-level settings, which restored inside env would be invalid.
	ClearedSettings map[string]string `json:"cleared_settings,omitempty"`
	// InstalledSettings and PreviousSettings mirror Installed and Previous for top-level settings.
	InstalledSettings map[string]string  `json:"installed_settings,omitempty"`
	PreviousSettings  map[string]*string `json:"previous_settings,omitempty"`
	ProjectID         string             `json:"project_id,omitempty"`
	// ConfigMode is the config file's mode before the first connect, for a harness whose
	// teardown puts the file back as it was; nil when the connect created the file.
	ConfigMode *fs.FileMode `json:"config_mode,omitempty"`
}

// JournalPath is the record under the config directory dir, keyed by a hash of the config
// path so a sandboxed config and the real one beside it never overwrite each other's record.
func JournalPath(dir, harness, configPath string) string {
	sum := sha256.Sum256([]byte(configPath))
	name := fmt.Sprintf("%s-%s.json", harness, hex.EncodeToString(sum[:])[:12])
	return filepath.Join(dir, config.SetupDir, name)
}

// LoadJournal returns nil, not an error, when there is no record.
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
		// Corruption is not absence: treating it as absent would let disconnect delete a user's edits.
		return nil, fmt.Errorf("parse %s: %w (repair or remove it explicitly, then retry)", path, err)
	}
	if j.ConfigPath != configPath {
		// A hash collision or a file moved by hand: not this config's record.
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
	return &j, nil
}

// JournaledPaths are the config paths that harness's journals under dir name.
func JournaledPaths(dir, harness string) []string {
	var paths []string
	entries, _ := os.ReadDir(filepath.Join(dir, config.SetupDir))
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(dir, config.SetupDir, entry.Name()))
		var j struct {
			Harness    string `json:"harness"`
			ConfigPath string `json:"config_path"`
		}
		if err == nil && json.Unmarshal(data, &j) == nil && j.Harness == harness && j.ConfigPath != "" {
			paths = append(paths, j.ConfigPath)
		}
	}
	return paths
}

// SameFile reports whether a and b are paths to one file, such as through a link.
func SameFile(a, b string) bool {
	if a == b {
		return true
	}
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	return err == nil && os.SameFile(ai, bi)
}

// SamePaths are the keys of records that name the file at path, path itself first. It looks at
// the disk, which can be slow for another's path, so call it before taking the records' lock.
func SamePaths[V any](records map[string]V, path string) []string {
	var same []string
	info, err := os.Stat(path)
	for recorded := range records {
		if recorded == path {
			same = slices.Insert(same, 0, recorded)
		} else if err == nil {
			if other, err := os.Stat(recorded); err == nil && os.SameFile(info, other) {
				same = append(same, recorded)
			}
		}
	}
	return same
}

// Save writes the journal under dir, private to this user: it can hold a previous credential.
func (j *Journal) Save(dir string) error {
	return config.WriteJSON(JournalPath(dir, j.Harness, j.ConfigPath), j, SettingsMode)
}

// DeleteJournal removes the journal of the config at configPath.
func DeleteJournal(dir, harness, configPath string) error {
	path := JournalPath(dir, harness, configPath)
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	_ = os.Remove(filepath.Dir(path)) // once the last journal is gone
	return nil
}

// NewJournal captures the state before a connect; on a reconnect, unchanged keys keep
// their pre-Terma value and keys edited since become the value to restore.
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

	// A conditional key this connect omits is still owned while it stays unchanged.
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

	for key, value := range installing {
		j.Installed[key] = value
		if previous != nil {
			if priorInstalled, owned := previous.Installed[key]; owned {
				current, present := existing[key]
				if present && current == priorInstalled {
					j.Previous[key] = CloneString(previous.Previous[key])
					continue
				}
				// Edited since the earlier connect: restore the edit, not stale pre-history.
				if present {
					current := current
					j.Previous[key] = &current
				} else {
					j.Previous[key] = nil
				}
				continue
			}
		}
		if prior, ok := existing[key]; ok {
			prior := prior
			j.Previous[key] = &prior
		} else {
			j.Previous[key] = nil
		}
	}
	maps.Copy(j.Cleared, cleared)
	maps.Copy(j.ClearedSettings, clearedSettings)
	return j
}

// CloneString copies what value points at; nil stays nil.
func CloneString(value *string) *string {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

const otlpPrefix = "OTEL_EXPORTER_OTLP_"

// isCredential reports whether key holds headers, which authenticate to the endpoint beside them.
func isCredential(key string) bool {
	return strings.HasPrefix(key, otlpPrefix) && strings.HasSuffix(key, "HEADERS")
}

// Moved reports whether env sends anywhere but where the connect pointed it, for all signals or
// for one: a credential from before the connect belongs to the destination of that time.
func (j *Journal) Moved(env map[string]string) bool {
	isDestination := func(key string) bool {
		return strings.HasPrefix(key, otlpPrefix) && strings.HasSuffix(key, "ENDPOINT")
	}
	for key, installed := range j.Installed {
		if isDestination(key) && env[key] != installed {
			return true
		}
	}
	for key := range env {
		if _, installed := j.Installed[key]; isDestination(key) && !installed {
			return true
		}
	}
	return false
}

// Apply undoes the connect against env, touching only keys that still hold what Terma installed.
// Once the export moved, a credential from before is withheld: it stays in the journal.
func (j *Journal) Apply(env map[string]string) (DisconnectResult, *Journal) {
	var result DisconnectResult
	moved := j.Moved(env)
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

		prior := j.Previous[key]
		if prior != nil && moved && isCredential(key) {
			delete(env, key)
			result.Removed++
			result.Withheld = append(result.Withheld, key)
			remaining.Installed[key] = installed
			remaining.Previous[key] = CloneString(prior)
			continue
		}
		if prior != nil {
			env[key] = *prior
			result.Restored++
		} else {
			delete(env, key)
			result.Removed++
		}
	}

	// Conflicts --force took away go back only if nothing has claimed the key since.
	for key, value := range j.Cleared {
		if moved && isCredential(key) {
			result.Withheld = append(result.Withheld, key)
			remaining.Cleared[key] = value
			continue
		}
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

// Empty reports whether the journal records nothing terma owns.
func (j *Journal) Empty() bool {
	return len(j.Installed) == 0 && len(j.Cleared) == 0 && len(j.ClearedSettings) == 0 &&
		len(j.InstalledSettings) == 0
}

// PruneJournals removes, best-effort, records whose config file no longer exists.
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
			// Deleting what cannot be read could lose a live config's ownership record.
			continue
		}
		if _, err := os.Stat(record.ConfigPath); errors.Is(err, fs.ErrNotExist) {
			_ = os.Remove(path)
		}
	}
}
