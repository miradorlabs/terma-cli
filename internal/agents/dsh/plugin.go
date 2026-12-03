package dsh

import (
	_ "embed"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/relayexport"
	"github.com/miradorlabs/terma-cli/internal/config"
)

//go:embed plugin/terma.mjs
var dshPluginTemplate string

const (
	dshConfigPrefix = "const CONFIG = "
	dshConfigSuffix = " /* terma:config */"
	dshConfigMarker = dshConfigPrefix + "null" + dshConfigSuffix
)

type pluginConfig struct {
	Version            int               `json:"version"`
	Endpoint           string            `json:"endpoint"`
	Headers            map[string]string `json:"headers"`
	IncludePrompts     bool              `json:"includePrompts"`
	IncludeToolContent bool              `json:"includeToolContent"`
	HookCommand        []string          `json:"hookCommand"`
}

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
	return strings.Replace(dshPluginTemplate, dshConfigMarker, dshConfigPrefix+string(data)+dshConfigSuffix, 1), nil
}

func refreshPlugin() (string, bool, error) {
	dir, err := home()
	if err != nil {
		return "", false, err
	}
	return relayexport.RefreshTemplate(filepath.Join(dir, "plugins", "terma-relay.mjs"), func(data []byte) ([]byte, bool, error) {
		_, rest, ok := strings.Cut(string(data), dshConfigPrefix)
		if !ok {
			return nil, false, nil
		}
		literal, _, ok := strings.Cut(rest, dshConfigSuffix)
		var cfg pluginConfig
		if !ok || json.Unmarshal([]byte(literal), &cfg) != nil || cfg.Version != 1 || cfg.Endpoint == "" {
			return nil, false, nil
		}
		text, err := renderPlugin(cfg)
		return []byte(text), err == nil, err
	})
}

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
	patch := filepath.Join(home, "cordis.patch.yml")
	err = relayexport.WithTemplateLock(path, func() error {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		if err := config.WriteFileAtomic(path, []byte(text), 0o600); err != nil {
			return err
		}
		existing, err := os.ReadFile(patch)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if strings.Contains(string(existing), path) {
			return nil
		}
		out := string(existing)
		if out != "" && !strings.HasSuffix(out, "\n") {
			out += "\n"
		}
		return config.WriteFileAtomic(patch, []byte(out+insertEntry(path)), 0o600)
	})
	return path, err
}

func removePlugin() ([]string, error) {
	home, err := home()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(home, "plugins", "terma-relay.mjs")
	patch := filepath.Join(home, "cordis.patch.yml")
	_, pathErr := os.Lstat(path)
	_, patchErr := os.Lstat(patch)
	if errors.Is(pathErr, os.ErrNotExist) && errors.Is(patchErr, os.ErrNotExist) {
		return nil, nil
	}
	var changed []string
	err = relayexport.WithTemplateLock(path, func() error {
		existing, err := os.ReadFile(patch)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if out := strings.Replace(string(existing), insertEntry(path), "", 1); out != string(existing) {
			if strings.TrimSpace(out) == "" {
				err = os.Remove(patch)
			} else {
				err = config.WriteFileAtomic(patch, []byte(out), 0o600)
			}
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			changed = append(changed, patch)
		}
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !strings.HasPrefix(string(data), "// Terma ") {
			return nil
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		changed = append(changed, path)
		return nil
	})
	return changed, err
}

func insertEntry(path string) string {
	return "- insert:\n    - id: terma\n      name: '" + strings.ReplaceAll(path, "'", "''") + "'\n"
}
