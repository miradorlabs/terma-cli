package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
)

var relayIdentity = []string{daemon.RetiredTokenFile, relay.LaneFileName}

var keptWithoutState = append(slices.Clone(relayIdentity), config.RecordsDirFile)

func (app *App) stateReady() bool {
	return app.stateDir != "" && config.StateReady(app.stateDir)
}

func (app *App) configEntries() []string {
	return []string{
		filepath.Base(config.Path(app.dir)),
		filepath.Base(config.CredentialsPath(app.dir)),
		filepath.Base(config.LegacyCredentialsPath(app.dir)),
		filepath.Base(keystore.FilePath(app.dir)),
		filepath.Base(config.InstallationIDPath(app.dir)),
		config.SetupDir,
	}
}

func (app *App) stateEntries(keep ...string) []string {
	if app.stateDir == "" {
		return nil
	}
	entries, err := os.ReadDir(app.stateDir)
	if err != nil {
		return nil
	}
	if samePath(app.dir, app.stateDir) {
		keep = append(keep, app.configEntries()...)
	}
	var names []string
	for _, e := range entries {
		if !slices.Contains(keep, strings.TrimSuffix(e.Name(), ".lock")) {
			names = append(names, e.Name())
		}
	}
	return names
}

func (app *App) oldStateLeftovers() []string {
	if app.stateReady() {
		return nil
	}
	return app.stateEntries(keptWithoutState...)
}

func (app *App) removeState(keep ...string) error {
	var errs []error
	for _, name := range app.stateEntries(keep...) {
		path := filepath.Join(app.stateDir, name)
		if name != claim.DirName {
			errs = append(errs, os.RemoveAll(path))
			continue
		}
		inner, _ := os.ReadDir(path)
		for _, e := range inner {
			if e.Name() != daemon.LockFile {
				errs = append(errs, os.RemoveAll(filepath.Join(path, e.Name())))
			}
		}
	}
	return errors.Join(errs...)
}

func (app *App) replaceOldState() error {
	if app.stateReady() {
		return nil
	}
	if err := app.removeState(keptWithoutState...); err != nil {
		return fmt.Errorf("remove the previous terma's state: %w", err)
	}
	if err := config.UpdateFile(app.dir, func(*config.File) {}); err != nil {
		return fmt.Errorf("rewrite %s: %w", config.Path(app.dir), err)
	}
	return nil
}
