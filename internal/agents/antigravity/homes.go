package antigravity

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

const t3AppDataDir = "antigravity-acp"

type antigravityClient struct {
	HomeEnv, Home, Providers, AppData string
}

var antigravityClients = []antigravityClient{
	{HomeEnv: "T3CODE_HOME", Home: ".t3", Providers: filepath.Join("userdata", "providers"), AppData: t3AppDataDir},
}

func homes() ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	clients, err := clientHomes()
	return append([]string{filepath.Join(home, ".gemini")}, clients...), err
}

func clientHomes() ([]string, error) {
	var out []string
	for _, c := range antigravityClients {
		root := os.Getenv(c.HomeEnv)
		if !filepath.IsAbs(root) {
			home, err := os.UserHomeDir()
			if err != nil {
				return nil, err
			}
			root = filepath.Join(home, c.Home)
		}
		providers := filepath.Join(root, c.Providers)
		instances, _ := os.ReadDir(providers)
		for _, instance := range instances {
			ids, _ := os.ReadDir(filepath.Join(providers, instance.Name()))
			for _, id := range ids {
				home := filepath.Join(providers, instance.Name(), id.Name())
				if isDir(filepath.Join(home, c.AppData)) {
					out = append(out, home)
				}
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

func (Agent) UserHooksPaths() ([]string, error) {
	all, err := homes()
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(all))
	for _, h := range all {
		out = append(out, filepath.Join(h, "config", "hooks.json"))
	}
	return out, nil
}

func (a Agent) StaticUserHooksPaths() ([]string, error) {
	paths, err := a.UserHooksPaths()
	if err != nil || len(paths) <= 1 {
		return paths, err
	}
	data, err := hookmgr.ReadFile(paths[0])
	if err == nil && (data == nil || namesNoTermaHook(data)) {
		return paths[1:], nil
	}
	return paths, nil
}

func defaultHooksDir() (string, error) {
	path, err := Agent{}.UserHooksPath()
	return filepath.Dir(path), err
}

func isDefaultHooksDir(dir string) bool {
	def, err := defaultHooksDir()
	return err == nil && filepath.Clean(dir) == filepath.Clean(def)
}

func tooOldFor(dir string) (string, bool) {
	if !isDefaultHooksDir(dir) {
		return "", false
	}
	return tooOld(context.Background())
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

type hooksFiles struct {
	carry, bare []string
	on          bool
	errs        []error
}

func readHooksFiles(paths []string, includeBare bool) hooksFiles {
	var f hooksFiles
	for _, path := range paths {
		data, err := hookmgr.ReadFile(path)
		switch {
		case err != nil:
			f.errs = append(f.errs, err)
		case bytes.Contains(data, []byte(" hook --user antigravity-")):
			f.carry = append(f.carry, path)
			f.on = f.on || termaHookOn(data)
		case includeBare && namesNoTermaHook(data) && isDir(filepath.Dir(filepath.Dir(path))):
			if _, old := tooOldFor(filepath.Dir(path)); !old {
				f.bare = append(f.bare, path)
			}
		}
	}
	return f
}

func termaHookOn(data []byte) bool {
	_, top, err := parseHooks(data)
	if err != nil {
		return false
	}
	var member map[string]json.RawMessage
	if json.Unmarshal(top[antigravityHookName], &member) != nil {
		return false
	}
	if raw, ok := member["enabled"]; ok && string(bytes.TrimSpace(raw)) == "false" {
		return false
	}
	return hookmgr.CallsTerma(top[antigravityHookName])
}
