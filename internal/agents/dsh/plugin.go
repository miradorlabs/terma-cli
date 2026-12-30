package dsh

import (
	_ "embed"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/relayexport"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

// dsh's own OTLP goes to DeepSeek's collector without usage, so terma's Cordis plugin is
// its exporter, inserted into cordis.patch.yml, the home layer every dsh profile loads.

//go:embed plugin/terma.mjs
var dshPluginTemplate string

const dshConfigMarker = "const CONFIG = null /* terma:config */"

type pluginConfig struct {
	Version            int               `json:"version"`
	Endpoint           string            `json:"endpoint"`
	Headers            map[string]string `json:"headers"`
	IncludePrompts     bool              `json:"includePrompts"`
	IncludeToolContent bool              `json:"includeToolContent"`
	HookCommand        []string          `json:"hookCommand"`
}

// home is dsh's home: DSH_HOME, else ~/.dsh.
func home() (string, error) {
	if d := os.Getenv("DSH_HOME"); d != "" {
		return d, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".dsh"), nil
}

func renderPlugin(cfg pluginConfig) (string, error) {
	cfg.Version = 1
	if len(cfg.HookCommand) == 0 {
		cfg.HookCommand = []string{"terma", "hook"}
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return "", err
	}
	if !strings.Contains(dshPluginTemplate, dshConfigMarker) {
		return "", errors.New("dsh plugin template has no configuration line")
	}
	return strings.Replace(dshPluginTemplate, dshConfigMarker, "const CONFIG = "+string(data)+" /* terma:config */", 1), nil
}

// writePlugin writes terma's plugin and appends its insert to dsh's home patch, a YAML
// list of operations, unless it is already there; every other byte stays.
func writePlugin(cfg pluginConfig) (string, error) {
	home, err := home()
	if err != nil {
		return "", err
	}
	text, err := renderPlugin(cfg)
	if err != nil {
		return "", err
	}
	path := filepath.Join(home, "plugins", "terma-relay.mjs")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	// The plugin holds the relay's local token: private to this user.
	if err := config.WriteFileAtomic(path, []byte(text), 0o600); err != nil {
		return "", err
	}
	patch := filepath.Join(home, "cordis.patch.yml")
	existing, err := os.ReadFile(patch)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if strings.Contains(string(existing), path) {
		return path, nil
	}
	out := string(existing)
	if out != "" && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return path, config.WriteFileAtomic(patch, []byte(out+insertEntry(path)), 0o600)
}

// removePlugin takes terma's insert out of dsh's home patch, then deletes the plugin, when
// the plugin holds token or is gone already.
func removePlugin(token string) (agents.RelayResult, error) {
	home, err := home()
	if err != nil {
		return agents.RelayResult{}, err
	}
	path := filepath.Join(home, "plugins", "terma-relay.mjs")
	owned, err := relayexport.Holds(path, token)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return agents.RelayResult{}, err
	}
	if err == nil && !owned {
		return relayexport.Leave(path, "delete it, and its entry in "+output.TildePath(filepath.Join(home, "cordis.patch.yml"))), nil
	}
	patch := filepath.Join(home, "cordis.patch.yml")
	if note, err := relayexport.LeaveChanged(path, "delete it, and its entry in "+output.TildePath(patch)); note != "" || err != nil {
		return agents.RelayResult{Notes: []string{note}}, err
	}
	var changed []string
	existing, err := os.ReadFile(patch)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return agents.RelayResult{}, err
	}
	if out := strings.Replace(string(existing), insertEntry(path), "", 1); out != string(existing) {
		writePath, linked, err := config.ResolveWritePath(patch)
		if err != nil {
			return agents.RelayResult{}, err
		}
		// Only terma's entry was there: an empty patch is not a YAML list.
		switch empty := strings.TrimSpace(out) == ""; {
		case empty && !linked:
			err = os.Remove(patch)
		case empty:
			err = config.WriteFileAtomic(writePath, []byte("[]\n"), 0o600)
		default:
			err = config.WriteFileAtomic(writePath, []byte(out), 0o600)
		}
		if err != nil {
			return agents.RelayResult{}, err
		}
		changed = append(changed, patch)
	}
	removed, err := relayexport.RemoveOwn(path, token)
	removed.Paths = append(changed, removed.Paths...)
	return removed, err
}

// insertEntry is the patch operation that loads terma's plugin at path.
func insertEntry(path string) string {
	return "- insert:\n    - id: terma\n      name: '" + strings.ReplaceAll(path, "'", "''") + "'\n"
}
