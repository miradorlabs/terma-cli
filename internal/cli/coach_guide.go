package cli

import (
	"context"
	"os"
	"time"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

func (app *App) syncCoachGuide(ctx context.Context) {
	if !app.stateReady() || coach.EnvOff(os.Getenv) {
		return
	}
	_ = notifications.DefaultOn(app.stateDir, time.Now())
	if _, active := notifications.Active(app.stateDir, time.Now()); !active {
		return
	}
	cfg, err := app.loadConfig()
	if err != nil || cfg.ServerKeySignIn || cfg.APIKey != "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_ = app.policies().SyncCoachGuide(ctx, cfg, app.stateDir)
}

func (app *App) coachAccount() string {
	cfg, err := app.loadConfig()
	if err != nil {
		return ""
	}
	account, active := app.profileIdentity(cfg)
	if !active {
		return ""
	}
	return account
}
