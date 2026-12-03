package cli

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/account/secret"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/remediation"
)

func (app *App) remediationNotice(ctx context.Context, cfg *config.Config, userSession func() bool) remediation.Notice {
	authURL := app.remediationAuthURL(cfg)
	if authURL == "" {
		return remediation.Notice{}
	}
	c, err := remediation.Fetch(ctx, authURL, app.version)
	if err != nil {
		if os.Getenv("TERMA_DEBUG") != "" {
			fmt.Fprintf(os.Stderr, "terma: debug: remediation campaign not read: %v\n", err)
		}
		return remediation.Notice{}
	}
	if cfg == nil {
		userSession = func() bool { return true }
	}
	n := remediation.Evaluate(c, app.version, userSession)
	n.KeyInEnv = strings.TrimSpace(os.Getenv("TERMA_API_KEY")) != ""
	return n
}

func (app *App) doctorRemediation(ctx context.Context, cfg *config.Config) remediation.Notice {
	return app.remediationNotice(ctx, cfg, func() bool { return hasUserSession(cfg) })
}

func (app *App) remediationAuthURL(cfg *config.Config) string {
	if cfg != nil {
		return cfg.AuthURL
	}
	if u := cmp.Or(app.flags.authURL, os.Getenv("TERMA_AUTH_URL")); u != "" {
		return strings.TrimRight(u, "/")
	}
	e, err := config.EndpointsFor(cmp.Or(app.flags.env, os.Getenv("TERMA_ENV")))
	if err != nil {
		return ""
	}
	return e.AuthURL
}

func hasUserSession(cfg *config.Config) bool {
	if cfg == nil || cfg.APIKey != "" || cfg.ServerKeySignIn {
		return false
	}
	ident, err := auth.LoadCredential(cfg.Dir, cfg.ProfileName)
	if secret.IsUnavailable(err) {
		ident, err = auth.LoadIdentity(cfg.Dir, cfg.ProfileName)
	}
	return err == nil && ident.CheckEnvironment(cfg.AuthURL) == nil && ident.RetiredAt.IsZero() &&
		auth.AccountKey(ident.AuthURL, ident.UserID) != ""
}

func (app *App) cautionRemediation(ctx context.Context, ui *setupUI, cfg *config.Config) {
	n := app.remediationNotice(ctx, cfg, func() bool { return cfg.APIKey == "" })
	if !n.Warn() {
		return
	}
	ui.Caution("Required", n.Summary())
	for _, line := range n.Lines() {
		ui.keep(" ", "", line)
	}
	ui.printLines()
}
