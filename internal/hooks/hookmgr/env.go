package hookmgr

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/tailscale/hujson"
)

const (
	envConfigDir = "TERMA_CONFIG_DIR"
	envStateDir  = "TERMA_STATE_DIR"
	envDataHome  = "XDG_DATA_HOME"
	envTermaEnv  = "TERMA_ENV"
)

var hookEnvKeys = []string{envConfigDir, envStateDir, envDataHome, envTermaEnv}

var hookEnvAssignment = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`([A-Z_][A-Z0-9_]*)='((?:[^']|'\\'')*)' `)
})

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func UserHookCommandIn(terma string, env map[string]string) func(event string) string {
	assign := hookEnvPrefix(env)
	if assign == "" {
		return UserHookCommand(terma)
	}
	q := shellQuote(terma)
	if !strings.ContainsAny(terma, `/\`) {
		return func(event string) string {
			return "command -v " + q + " >/dev/null 2>&1 && " + assign + q + " hook --user " + event + " || true"
		}
	}
	return func(event string) string {
		return "[ -x " + q + " ] && " + assign + q + " hook --user " + event + " || true"
	}
}

func hookEnvPrefix(env map[string]string) string {
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(env)) {
		if env[k] != "" && slices.Contains(hookEnvKeys, k) {
			b.WriteString(k + "=" + shellQuote(env[k]) + " ")
		}
	}
	return b.String()
}

func parseHookEnv(prefix string) (map[string]string, bool) {
	if prefix == "" {
		return nil, true
	}
	env := map[string]string{}
	rest := prefix
	for rest != "" {
		m := hookEnvAssignment().FindStringSubmatchIndex(rest)
		if m == nil || m[0] != 0 {
			return nil, false
		}
		key, value := rest[m[2]:m[3]], strings.ReplaceAll(rest[m[4]:m[5]], `'\''`, "'")
		if !slices.Contains(hookEnvKeys, key) {
			return nil, false
		}
		env[key] = value
		rest = rest[m[1]:]
	}
	return env, true
}

func HookEnv(configDir, stateDir string, getenv func(string) string) map[string]string {
	env := map[string]string{}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return env
	}
	if configDir != "" && !samePath(configDir, filepath.Join(home, ".config", "terma")) {
		env[envConfigDir] = configDir
	}
	if stateDir != "" && (!samePath(stateDir, filepath.Join(home, ".local", "state", "terma")) ||
		env[envConfigDir] != "" && !samePath(stateDir, configDir)) {
		env[envStateDir] = stateDir
	}
	if getenv == nil {
		return env
	}
	if data := getenv(envDataHome); data != "" && !samePath(data, filepath.Join(home, ".local", "share")) {
		env[envDataHome] = data
	}
	if v := getenv(envTermaEnv); v != "" {
		env[envTermaEnv] = v
	}
	return env
}

func samePath(a, b string) bool { return filepath.Clean(a) == filepath.Clean(b) }

func TermaHookEnv(data []byte) map[string]string {
	std, err := hujson.Standardize(data)
	if err != nil {
		return nil
	}
	var doc any
	if json.Unmarshal(std, &doc) != nil {
		return nil
	}
	var found map[string]string
	var walk func(v any) bool
	walk = func(v any) bool {
		switch t := v.(type) {
		case string:
			if _, env, _, _, ok := parseUserHook(strings.TrimSpace(t)); ok {
				found = env
				return true
			}
		case []any:
			return slices.ContainsFunc(t, walk)
		case map[string]any:
			for _, k := range slices.Sorted(maps.Keys(t)) {
				if walk(t[k]) {
					return true
				}
			}
		}
		return false
	}
	walk(doc)
	return found
}

func PreservedHookEnv(installed, current map[string]string) map[string]string {
	out := maps.Clone(current)
	if out == nil {
		out = map[string]string{}
	}
	for _, k := range []string{envDataHome, envTermaEnv} {
		if _, set := out[k]; !set && installed[k] != "" {
			out[k] = installed[k]
		}
	}
	return out
}
