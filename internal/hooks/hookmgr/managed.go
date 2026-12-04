package hookmgr

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"

	toml "github.com/pelletier/go-toml/v2"
	"github.com/tailscale/hujson"
)

type ManagedHooksState int

const (
	ManagedHooksNone ManagedHooksState = iota
	ManagedHooksActive
	ManagedHooksDisabled
)

var (
	directHookShape = regexp.MustCompile(`^([^\s'";&|]+|'(?:[^']|'\\'')+'|"(?:[^"\\]|\\.)+") hook --user ([a-z0-9-]+)$`)
	hookEventName   = regexp.MustCompile(`^[a-z0-9-]+$`)
)

type managedHookHandler struct {
	Type    string   `json:"type" toml:"type"`
	Command string   `json:"command" toml:"command"`
	Args    []string `json:"args" toml:"args"`
	Enabled *bool    `json:"enabled" toml:"enabled"`
}

type managedHookGroup struct {
	Enabled *bool                `json:"enabled" toml:"enabled"`
	Hooks   []managedHookHandler `json:"hooks" toml:"hooks"`
}

type managedHooksDoc struct {
	DisableAllHooks bool                          `json:"disableAllHooks" toml:"disableAllHooks"`
	Hooks           map[string][]managedHookGroup `json:"hooks" toml:"hooks"`
}

func InspectManagedHooks(path string, data []byte) ManagedHooksState {
	var doc managedHooksDoc
	switch strings.ToLower(filepath.Ext(path)) {
	case ".toml":
		if err := toml.Unmarshal(data, &doc); err != nil {
			return ManagedHooksNone
		}
	case ".json":
		std, err := hujson.Standardize(data)
		if err != nil {
			return ManagedHooksNone
		}
		if err := json.Unmarshal(std, &doc); err != nil {
			return ManagedHooksNone
		}
	default:
		return ManagedHooksNone
	}
	if doc.DisableAllHooks {
		return ManagedHooksDisabled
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
				if h.Type == "command" && isManagedHookHandler(h.Command, h.Args) {
					return ManagedHooksActive
				}
			}
		}
	}
	return ManagedHooksNone
}

func isManagedHookHandler(command string, args []string) bool {
	if args != nil {
		return isLiteralTermaBinary(command) && len(args) == 3 && args[0] == "hook" && args[1] == "--user" && hookEventName.MatchString(args[2])
	}
	command = strings.TrimSpace(command)
	if strings.HasPrefix(command, "#") {
		return false
	}
	if m := userHookShape.FindStringSubmatch(command); m != nil {
		return m[1] == m[3] && isTermaBinary(m[3])
	}
	if m := bareHookParts.FindStringSubmatch(command); m != nil {
		return m[1] == m[3] && isTermaBinary(m[3])
	}
	if m := directHookShape.FindStringSubmatch(command); m != nil {
		return isTermaBinary(m[1])
	}
	return false
}

func isLiteralTermaBinary(p string) bool {
	if p == "" {
		return false
	}
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		p = p[i+1:]
	}
	base := strings.TrimSuffix(strings.ToLower(p), ".exe")
	return base == "terma"
}

func isTermaBinary(raw string) bool {
	return isLiteralTermaBinary(unquoteHookToken(strings.TrimSpace(raw)))
}

func unquoteHookToken(s string) string {
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return strings.ReplaceAll(s[1:len(s)-1], `'\''`, "'")
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		var b strings.Builder
		b.Grow(len(s) - 2)
		for i := 1; i < len(s)-1; i++ {
			if s[i] == '\\' && i+1 < len(s)-1 {
				if next := s[i+1]; next == '"' || next == '\\' || next == '`' {
					i++
				}
			}
			b.WriteByte(s[i])
		}
		return b.String()
	}
	return s
}
