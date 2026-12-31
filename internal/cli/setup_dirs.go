package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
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

func (app *App) recordedSetupDirs() ([]string, error) {
	data, err := os.ReadFile(app.setupDirsPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rec setupDirs
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, fmt.Errorf("parse %s: %w", app.setupDirsPath(), err)
	}
	return rec.Dirs, nil
}

func (app *App) recordSetupDir() error {
	before, err := app.recordedSetupDirs()
	if err != nil {
		return err
	}
	dirs := append(slices.DeleteFunc(slices.Clone(before), func(dir string) bool { return dir == app.dir }), app.dir)
	if slices.Equal(dirs, before) {
		return nil
	}
	return config.WriteJSON(app.setupDirsPath(), setupDirs{Dirs: dirs}, 0o600)
}

func (app *App) setupsNewestFirst() (apps []*App, unread error) {
	dirs, unread := app.recordedSetupDirs()
	dirs = slices.DeleteFunc(dirs, func(dir string) bool {
		_, err := os.Stat(filepath.Join(dir, config.SetupDir))
		if dir == app.dir || err == nil {
			return false
		}
		if !errors.Is(err, fs.ErrNotExist) {
			unread = errors.Join(unread, err)
		}
		return true
	})
	if !slices.Contains(dirs, app.dir) {
		dirs = append([]string{app.dir}, dirs...)
	}
	slices.Reverse(dirs)
	for _, dir := range dirs {
		at := *app
		at.configure(dir, app.stateDir)
		apps = append(apps, &at)
	}
	return apps, unread
}
