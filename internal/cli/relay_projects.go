package cli

import (
	"context"
	"errors"
	"net/http"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

const heartbeatOrgNotAccessible = "ORG_NOT_ACCESSIBLE"

func (app *App) selectedProjectUser(cfg *config.Config, project routing.Project, endpoint string) string {
	if cfg.ServerKeySignIn || project.AuthURL != cfg.AuthURL || !sameHost(endpoint, cfg.OTLPURL) {
		return ""
	}
	cred, err := auth.LoadIdentity(cfg.Dir, cfg.ProfileName)
	if err != nil || cred.CheckEnvironment(project.AuthURL) != nil {
		return ""
	}
	return cred.UserID
}

func (app *App) activeProfileName() string {
	f, err := config.LoadFile(app.dir)
	if err != nil {
		return ""
	}
	return f.ActiveProfile
}

func (app *App) loadProfileConfig(name string) (*config.Config, error) {
	overrides := app.configOverrides()
	overrides.Profile = name
	return config.Load(app.dir, app.stateDir, overrides)
}

func (app *App) projectHeartbeatSend(ctx context.Context, src *signInSource, cfg *config.Config, lane string, beat *logspb.LogsData) error {
	if app.stateDir == "" || cfg.ProfileName == "" {
		return relay.ErrNoKey
	}
	st, found, err := routing.Load(app.stateDir, cfg.ProfileName)
	if err != nil {
		return err
	}
	if !found || lane == "" || lane == sendas.AccountUnreadable || st.Account != lane {
		return relay.ErrNoKey
	}
	order := make([]routing.Project, 0, len(st.Projects))
	if n := len(st.Projects); n > 0 && st.Projects[n-1].Personal {
		order = append(order, st.Projects[n-1])
		order = append(order, st.Projects[:n-1]...)
	} else {
		order = append(order, st.Projects...)
	}
	var token string
	var tokenLoaded bool
	var lastErr error
	now := time.Now()
	for _, t := range order {
		if t.StateAt(now) != routing.Active || t.AuthURL != cfg.AuthURL {
			continue
		}
		endpoint := app.delivery().Endpoint(cfg, t.ProjectID)
		b := proto.CloneOf(beat)
		if lane == sendas.NoPersonLane {
			if !cfg.ServerKeySignIn || t.ProjectID != cfg.Project || cfg.AuthURL != cfg.ServerKeyAuthURL {
				continue
			}
			key, kerr := keystore.Get(app.dir, t.ProjectID)
			if kerr != nil {
				return kerr
			}
			if key == "" {
				continue
			}
			return sendHeartbeat(ctx, endpoint, key, "", b)
		}
		if !auth.ValidAccountKey(lane) || lane != cfg.Account || src == nil || src.cfg == nil || !sameHost(cfg.AuthURL, src.cfg.AuthURL) {
			return relay.ErrNoKey
		}
		if !tokenLoaded {
			tok, terr := src.Token(ctx, lane)
			if terr != nil {
				return terr
			}
			if tok == "" {
				return relay.ErrNoKey
			}
			token, tokenLoaded = tok, true
		}
		if u := app.selectedProjectUser(cfg, t, endpoint); u != "" && auth.AccountKey(cfg.AuthURL, u) == lane {
			relay.NameHeartbeatUser(b, u)
		}
		serr := sendHeartbeat(ctx, endpoint, token, t.ProjectID, b)
		if serr == nil {
			return nil
		}
		if refusal, ok := errors.AsType[*heartbeatError](serr); ok {
			switch {
			case refusal.reason == sendas.ReasonSignInRetired:
				src.Retired(token)
				return serr
			case refusal.status == http.StatusUnauthorized:
				src.Refused(ctx, token)
				return serr
			case refusal.status == http.StatusForbidden && refusal.reason == heartbeatOrgNotAccessible:
				lastErr = serr
				continue
			}
		}
		return serr
	}
	if lastErr != nil {
		return lastErr
	}
	return relay.ErrNoKey
}
