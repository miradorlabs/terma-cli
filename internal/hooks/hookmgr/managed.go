package hookmgr

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"

	toml "github.com/pelletier/go-toml/v2"
	"github.com/tailscale/hujson"
)

var directHookShape = regexp.MustCompile(`^([^\s'";&|]+|'(?:[^']|'\\'')+'|"(?:[^"\\]|\\.)+") hook --user [a-z0-9-]+$`)

type managedHookHandler struct {
	Type    string `json:"type" toml:"type"`
	Command string `json:"command" toml:"command"`
	Enabled *bool  `json:"enabled" toml:"enabled"`
}

type managedHookGroup struct {
	Enabled *bool                `json:"enabled" toml:"enabled"`
	Hooks   []managedHookHandler `json:"hooks" toml:"hooks"`
}

type managedHooksDoc struct {
	DisableAllHooks bool                          `json:"disableAllHooks" toml:"disableAllHooks"`
	Hooks           map[string][]managedHookGroup `json:"hooks" toml:"hooks"`
}

func HasActiveManagedHooks(path string, data []byte) bool {
	var doc managedHooksDoc
	switch strings.ToLower(filepath.Ext(path)) {
	case ".toml":
		if err := toml.Unmarshal(data, &doc); err != nil {
			return false
		}
	case ".json":
		std, err := hujson.Standardize(data)
		if err != nil {
			return false
		}
		if err := json.Unmarshal(std, &doc); err != nil {
			return false
		}
	default:
		return false
	}
	if doc.DisableAllHooks {
		return false
	}
	for _, groups := range doc.Hooks {
		for _, g := range groups {
			if g.Enabled != nil && !*g.Enabled {
				continue
			}
			for _, h := range g.Hooks {
				if h.Enabled != nil && !*h.Enabled {
					continue
				}
				if h.Type == "command" && isManagedHookCommand(h.Command) {
					return true
				}
			}
		}
	}
	return false
}

func isManagedHookCommand(command string) bool {
	command = strings.TrimSpace(command)
	return ownedHookCommand(command) || directHookShape.MatchString(command)
}
