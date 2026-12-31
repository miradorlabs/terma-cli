package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"

	"github.com/miradorlabs/terma-cli/internal/config"
)

const setupDirsFile = "setup-dirs.json"

type setupDirs struct {
	Dirs []string `json:"dirs"`
}

func (app *App) setupDirsPath() string { return filepath.Join(app.stateDir, setupDirsFile) }

func (app *App) recordedSetupDirs() []string {
	var rec setupDirs
	if data, err := os.ReadFile(app.setupDirsPath()); err != nil || json.Unmarshal(data, &rec) != nil {
		return nil
	}
	return rec.Dirs
}

func (app *App) recordSetupDir() error {
	before := app.recordedSetupDirs()
	dirs := append(slices.DeleteFunc(slices.Clone(before), func(dir string) bool { return dir == app.dir }), app.dir)
	if slices.Equal(dirs, before) {
		return nil
	}
	return config.WriteJSON(app.setupDirsPath(), setupDirs{Dirs: dirs}, 0o600)
}

func (app *App) setupsNewestFirst() []*App {
	dirs := slices.DeleteFunc(app.recordedSetupDirs(), func(dir string) bool {
		_, err := os.Stat(filepath.Join(dir, config.SetupDir))
		return dir != app.dir && err != nil
	})
	if !slices.Contains(dirs, app.dir) {
		dirs = append([]string{app.dir}, dirs...)
	}
	slices.Reverse(dirs)
	apps := make([]*App, len(dirs))
	for i, dir := range dirs {
		at := *app
		at.configure(dir, app.stateDir)
		apps[i] = &at
	}
	return apps
}
