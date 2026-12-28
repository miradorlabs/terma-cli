package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/globalmode"
	"github.com/miradorlabs/terma-cli/internal/policy"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

func (app *App) relayDeps() daemon.Deps {
	pols := app.policies()
	return daemon.Deps{
		Version:              app.version,
		Correlators:          app.agents.With[shape.Correlator](),
		Capturers:            app.agents.With[shape.Capturer](),
		AgentName:            app.agents.NameForTool,
		RelayTargets:         app.agents.RelayTargets,
		Endpoint:             app.delivery().Endpoint,
		User:                 app.relayUser,
		HookPolicy:           app.hookPolicy,
		LoadConfig:           app.loadConfig,
		RefreshPolicy:        pols.Refresh,
		RefreshProject:       pols.RefreshProject,
		PendingNotifications: pols.PendingNotifications,
		ProjectUser:          app.selectedProjectUser,
		ActiveProfile:        app.activeProfileName,
		LoadProfile:          app.loadProfileConfig,
		Bind:                 app.bindRelay,
		SyncCoachGuide: func(ctx context.Context, cfg *config.Config) error {
			return pols.SyncCoachGuide(ctx, cfg, app.stateDir)
		},
	}
}

func (app *App) policies() policy.Source {
	return policy.Source{Version: app.version}
}

func (app *App) globalMode() globalmode.Machine {
	return globalmode.Machine{
		ConfigDir: app.dir, StateDir: app.stateDir, Getenv: os.Getenv, Agents: app.agents,
		Terma: app.hookExecutable, ManagedRoot: app.managedRoot,
		CoachGuide: func() { app.syncCoachGuide(context.Background()) },
	}
}

func (app *App) relayHeartbeat(src *signInSource) func(context.Context, *logspb.LogsData) error {
	return func(ctx context.Context, beat *logspb.LogsData) error {
		return app.relayHeartbeatSend(ctx, src, beat)
	}
}

func (app *App) relayHeartbeatSend(ctx context.Context, src *signInSource, beat *logspb.LogsData) error {
	overrides := app.configOverrides()
	if src != nil && src.cfg != nil && src.cfg.ProfileName != "" {
		overrides.Profile = src.cfg.ProfileName
	}
	var cfg *config.Config
	var loadErr error
	lane, _ := readLaneAsOne(app.dir, maxLaneReads, func() (lane string, settled bool) {
		cfg, loadErr = config.Load(app.dir, app.stateDir, overrides)
		if loadErr != nil {
			return sendas.AccountUnreadable, true
		}
		return app.profileLane(cfg), true
	})
	if loadErr != nil {
		return loadErr
	}
	return app.projectHeartbeatSend(ctx, src, cfg, lane, beat)
}

func (app *App) relayUser(relay *config.Config, projectID, endpoint string) string {
	cfg, err := config.Load(app.dir, app.stateDir, config.Overrides{Profile: relay.ProfileName})
	if err != nil {
		return ""
	}
	return app.projectUser(cfg, projectID, endpoint)
}

func (app *App) projectUser(cfg *config.Config, projectID, endpoint string) string {
	if projectID != cfg.Policy.Project() || !cfg.Policy.Validated() || !sameHost(endpoint, cfg.OTLPURL) {
		return ""
	}
	if h, ok := keystore.HostsFor(app.dir, projectID); ok && h.API != "" && !sameHost(h.API, cfg.APIURL) {
		return ""
	}
	return signedInUser(cfg)
}

func (app *App) accountUser(cfg *config.Config, projectID, endpoint, account string) string {
	user := app.projectUser(cfg, projectID, endpoint)
	if auth.AccountKey(cfg.AuthURL, user) != account {
		return ""
	}
	return user
}

func sameHost(a, b string) bool { return strings.TrimRight(a, "/") == strings.TrimRight(b, "/") }

func signedInUser(cfg *config.Config) string {
	if cfg.ServerKeySignIn {
		return ""
	}
	cred, err := auth.LoadIdentity(cfg.Dir, cfg.ProfileName)
	if err != nil || cred.CheckEnvironment(cfg.AuthURL) != nil {
		return ""
	}
	return cred.UserID
}

type heartbeatError struct {
	status int
	reason string
}

func (e *heartbeatError) Error() string { return fmt.Sprintf("the ingest answered HTTP %d", e.status) }

func sendHeartbeat(ctx context.Context, endpoint, bearer, project string, beat *logspb.LogsData) error {
	body, err := proto.Marshal(beat)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/v1/logs", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-protobuf")
	req.Header.Set("Authorization", "Bearer "+bearer)
	if project != "" {
		req.Header.Set(relay.ProjectHeader, project)
	}
	resp, err := heartbeatClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if sendas.IsWebPage(resp.Header.Get("Content-Type"), answer) {
		return fmt.Errorf("HTTP %d: %w", resp.StatusCode, sendas.ErrWebPage)
	}
	if resp.StatusCode/100 != 2 {
		return &heartbeatError{status: resp.StatusCode, reason: sendas.Reason(answer)}
	}
	return nil
}

var heartbeatClient = &http.Client{
	Timeout: 15 * time.Second,
	CheckRedirect: func(req *http.Request, _ []*http.Request) error {
		return fmt.Errorf("refusing to follow redirect to %s: the OTLP endpoint does not redirect heartbeats", req.URL.Redacted())
	},
}
