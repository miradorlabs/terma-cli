package hookmgr

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	toml "github.com/pelletier/go-toml/v2"
	"github.com/tailscale/hujson"

	"github.com/miradorlabs/terma-cli/internal/procinfo"
)

type ManagedHooksState int

const (
	ManagedHooksNone ManagedHooksState = iota
	ManagedHooksActive
	ManagedHooksDisabled
)

var (
	directHookShape = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^([^\s'";&|]+|'(?:[^']|'\\'')+'|"(?:[^"\\]|\\.)+") hook --user ([a-z0-9-]+)$`)
	})
	hookEventName    = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z0-9-]+$`) })
	termaBinaryToken = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`(?:^|[^a-z])terma(?:$|[^a-z])`) })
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
	DisableAllHooks       bool                          `json:"disableAllHooks" toml:"disableAllHooks"`
	AllowManagedHooksOnly bool                          `json:"allowManagedHooksOnly" toml:"allowManagedHooksOnly"`
	Hooks                 map[string][]managedHookGroup `json:"hooks" toml:"hooks"`
}

func InspectManagedHooks(path string, data []byte) ManagedHooksState {
	active, disableAll, managedOnly := inspectManagedDoc(path, data)
	if disableAll {
		return ManagedHooksDisabled
	}
	if active {
		return ManagedHooksActive
	}
	if managedOnly {
		return ManagedHooksDisabled
	}
	return ManagedHooksNone
}

func InspectManagedHookFiles(paths []string) ManagedHooksState {
	var anyActive, anyManagedOnly bool
	for _, f := range paths {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		active, disableAll, managedOnly := inspectManagedDoc(f, data)
		if disableAll {
			return ManagedHooksDisabled
		}
		if active {
			anyActive = true
		}
		if managedOnly {
			anyManagedOnly = true
		}
	}
	if anyActive {
		return ManagedHooksActive
	}
	if anyManagedOnly {
		return ManagedHooksDisabled
	}
	return ManagedHooksNone
}

func inspectManagedDoc(path string, data []byte) (active, disableAll, managedOnly bool) {
	var doc managedHooksDoc
	switch strings.ToLower(filepath.Ext(path)) {
	case ".toml":
		if err := toml.Unmarshal(data, &doc); err != nil {
			return false, false, false
		}
	case ".json":
		std, err := hujson.Standardize(data)
		if err != nil {
			return false, false, false
		}
		if err := json.Unmarshal(std, &doc); err != nil {
			return false, false, false
		}
	default:
		return false, false, false
	}
	if doc.DisableAllHooks {
		return false, true, doc.AllowManagedHooksOnly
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
					return true, false, doc.AllowManagedHooksOnly
				}
			}
		}
	}
	return false, false, doc.AllowManagedHooksOnly
}

func isManagedHookHandler(command string, args []string) bool {
	if args != nil {
		return isLiteralTermaBinary(command) && runnableTermaBinary(command) &&
			len(args) == 3 && args[0] == "hook" && args[1] == "--user" && hookEventName().MatchString(args[2])
	}
	command = strings.TrimSpace(command)
	if strings.HasPrefix(command, "#") {
		return false
	}
	if m := userHookShape().FindStringSubmatch(command); m != nil {
		return m[1] == m[3] && isTermaBinary(m[3])
	}
	if m := bareHookParts().FindStringSubmatch(command); m != nil {
		return m[1] == m[3] && isTermaBinary(m[3])
	}
	if m := directHookShape().FindStringSubmatch(command); m != nil {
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
	if strings.ContainsAny(p, "\"'") {
		return false
	}
	base := strings.TrimSuffix(strings.ToLower(p), ".exe")
	return termaBinaryToken().MatchString(base)
}

func isTermaBinary(raw string) bool {
	raw = strings.TrimSpace(raw)
	singleQuoted := len(raw) >= 2 && raw[0] == '\'' && raw[len(raw)-1] == '\''
	p := unquoteHookToken(raw)
	if !singleQuoted {
		p = expandHomePrefix(p)
	}
	return isLiteralTermaBinary(p) && runnableTermaBinary(p)
}

func expandHomePrefix(p string) string {
	for _, prefix := range []string{"$HOME/", "${HOME}/"} {
		if rest, ok := strings.CutPrefix(p, prefix); ok {
			home, err := os.UserHomeDir()
			if err != nil || home == "" {
				return p
			}
			return filepath.Join(home, filepath.FromSlash(rest))
		}
	}
	return p
}

func runnableTermaBinary(p string) bool {
	return !procinfo.IsNixStorePath(p) && procinfo.Runnable(p)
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
