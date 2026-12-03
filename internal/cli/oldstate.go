package cli

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/history"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

var retiredStatePaths = []string{
	"team-names",
	"pushes-v2",
	"routing-v2",
	"policies-v2",
	filepath.Join(claim.DirName, "outbox-v2"),
}

var sharedStatePaths = []string{
	routing.StatesDir,
	config.PoliciesDir,
	hookrun.PushesDir,
	spool.Dir,
	history.Dir,
	filepath.Join(claim.DirName, relay.OutboxDir),
}

func (app *App) oldStateLeftovers() []string {
	if app.stateDir == "" {
		return nil
	}
	paths := retiredStatePaths
	if !config.StateCurrent(app.stateDir) {
		paths = append(paths[:len(paths):len(paths)], sharedStatePaths...)
	}
	var found []string
	for _, rel := range paths {
		if _, err := os.Lstat(filepath.Join(app.stateDir, rel)); err == nil {
			found = append(found, rel)
		}
	}
	return found
}

func (app *App) clearOldState() error {
	var errs []error
	for _, rel := range app.oldStateLeftovers() {
		errs = append(errs, os.RemoveAll(filepath.Join(app.stateDir, rel)))
	}
	return errors.Join(errs...)
}
