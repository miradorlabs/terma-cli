package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

const agentHomesFile = "agent-homes.json"

type agentHomes struct {
	Homes []map[string]string `json:"homes"`
}

func (app *App) agentHomesPath() string {
	return filepath.Join(app.recordsDir, config.SetupDir, agentHomesFile)
}

func (app *App) agentHome() (home map[string]string, keys []string) {
	home = map[string]string{}
	for _, a := range app.agents.With[agents.HomeEnv]() {
		for key, dir := range a.HomeEnv() {
			keys = append(keys, key)
			if dir != "" {
				home[key] = dir
			}
		}
	}
	slices.Sort(keys)
	return home, slices.Compact(keys)
}

func (app *App) recordedAgentHomes() ([]map[string]string, error) {
	path := app.agentHomesPath()
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		if _, marked := os.Lstat(filepath.Join(app.stateDir, config.RecordsDirFile)); app.stateDir != "" && marked == nil {
			return nil, err
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rec agentHomes
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if len(rec.Homes) == 0 {
		return nil, fmt.Errorf("parse %s: it names no folders", path)
	}
	return rec.Homes, nil
}

func (app *App) recordSetup(homes []map[string]string) error {
	home, _ := app.agentHome()
	if !slices.ContainsFunc(homes, func(h map[string]string) bool { return maps.Equal(h, home) }) {
		if err := config.WriteJSON(app.agentHomesPath(), agentHomes{Homes: append(homes, home)}, 0o600); err != nil {
			return err
		}
	}
	return config.SaveRecordsDir(app.recordsDir, app.stateDir)
}

func (app *App) resolveRecords() {
	app.recordsDir, app.recordsErr = config.RecordsDir(app.dir, app.stateDir)
	app.agents = app.agentsFor(app.recordsDir)
}

func (app *App) readSetupRecords() ([]map[string]string, error) {
	app.resolveRecords()
	homes, err := app.recordedAgentHomes()
	if err = errors.Join(app.recordsErr, err); err != nil {
		marker := filepath.Join(app.stateDir, config.RecordsDirFile)
		return nil, fmt.Errorf("the record of what setup changed in your agents cannot be read: %w; put it back, then run this again (to go on without it, move %s and %s aside: agents set up in another folder then keep terma's settings)",
			err, output.TildePath(marker), output.TildePath(app.agentHomesPath()))
	}
	return homes, nil
}

func (app *App) inEveryAgentHome(homes []map[string]string, undo func() error) error {
	current, keys := app.agentHome()
	for _, home := range homes {
		if err := underEnv(home, keys, undo); err != nil {
			return err
		}
	}
	if slices.ContainsFunc(homes, func(h map[string]string) bool { return maps.Equal(h, current) }) {
		return nil
	}
	return undo()
}

func otherAgentHomes(homes []map[string]string, current map[string]string, keys []string) []string {
	var others []string
	for _, home := range homes {
		var differs []string
		for _, key := range keys {
			dir, now := home[key], current[key]
			switch {
			case dir == now || dir != "" && now != "" && config.SamePath(dir, now):
			case dir == "":
				differs = append(differs, "no "+key)
			default:
				if _, err := os.Stat(dir); err == nil {
					differs = append(differs, key+"="+output.TildePath(dir))
				}
			}
		}
		if len(differs) > 0 {
			others = append(others, strings.Join(differs, " and "))
		}
	}
	return others
}

func underEnv(env map[string]string, keys []string, fn func() error) error {
	for _, key := range keys {
		before, set := os.LookupEnv(key)
		defer func() {
			if set {
				_ = os.Setenv(key, before)
			} else {
				_ = os.Unsetenv(key)
			}
		}()
		if value := env[key]; value != "" {
			if err := os.Setenv(key, value); err != nil {
				return err
			}
		} else if err := os.Unsetenv(key); err != nil {
			return err
		}
	}
	return fn()
}

func (app *App) nameUnvisitedConfigs(out io.Writer, visited map[string]bool) {
	for _, a := range app.agents.With[agents.Exporting]() {
		for _, path := range harness.JournaledConfigs(app.recordsDir, a.Harness().Name()) {
			if visited[path] {
				continue
			}
			var keys []string
			if h, ok := a.(agents.HomeEnv); ok {
				keys = slices.Sorted(maps.Keys(h.HomeEnv()))
			}
			fmt.Fprintf(out, "! %s: %s still has terma's settings, written by a setup that used another folder: run `terma teardown` again with %s set as it was then\n",
				a.DisplayName(), output.TildePath(path), strings.Join(keys, " and "))
		}
	}
}

func (app *App) removeSetupRecords() error {
	for _, path := range []string{filepath.Join(app.stateDir, config.RecordsDirFile), app.agentHomesPath()} {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove the record of what setup changed: %w", err)
		}
	}
	_ = os.Remove(filepath.Join(app.recordsDir, config.SetupDir))
	return nil
}
