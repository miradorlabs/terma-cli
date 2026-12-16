package cli

import (
	"errors"
	"fmt"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
	"github.com/miradorlabs/terma-cli/internal/procinfo"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

func (app *App) relayBackfill(engine *relay.Options, logf func(string, ...any)) *daemon.Backfill {
	exe, err := procinfo.AbsExecutable()
	if err != nil {
		return nil
	}
	cfg := daemon.BackfillConfig{StateDir: app.stateDir, Exe: exe, Check: app.backfillJobReady, Logf: logf}
	if app.historyFixture != nil {
		cfg.RetryEnd = app.retryHistoryEnd
	}
	b := daemon.NewBackfill(cfg)
	engine.HistoryBackfill = b.Stats
	engine.HistoryNudge = b.Nudge
	return b
}

func (app *App) backfillJobReady(job backfillmeta.Job) error {
	if app.historyFixture != nil && (job.Profile != config.DefaultProfile || app.checkHistoryFixture() != nil) {
		return errors.New("invalid history fixture profile")
	}
	if !app.stateReady() {
		return errTornDown
	}
	o := app.configOverrides()
	o.Profile = job.Profile
	cfg, err := config.Load(app.dir, app.stateDir, o)
	if err != nil {
		return err
	}
	if cfg.ProfileName != job.Profile {
		return errors.New("the profile the background upload was queued for is gone")
	}
	if cfg.Environment != job.Environment {
		return fmt.Errorf("the background upload was queued for the %s environment", job.Environment)
	}
	lane := app.profileLane(cfg)
	if lane != job.Account {
		return errors.New("this profile is signed in as another account than the one the background upload was queued for")
	}
	serverKey := cfg.ServerKeySignIn || lane == sendas.NoPersonLane
	if serverKey != job.ServerKey || serverKey && (cfg.Project != job.ServerKeyProject || cfg.ServerKeyAuthURL != job.ServerKeyAuthURL) {
		return errors.New("this profile's server key or project changed after the background upload was queued")
	}
	if !serverKey {
		if err := checkStreamSignIn(cfg.Dir, cfg.ProfileName); err != nil {
			return err
		}
	}
	return nil
}
