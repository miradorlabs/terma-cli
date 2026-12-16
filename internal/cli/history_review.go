//go:build historyupload_qa

package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/history"
	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func (app *App) reviewOptions(opts *history.Options, args historyUploadArgs, cfg *config.Config) {
	if app.historyFixture == nil || opts.DryRun || opts.ServerKey || args.sup != nil && args.sup.job.RequestID == "" {
		return
	}
	opts.ReviewUploads = true
	opts.ReviewGeneration = app.historyFixture()
	opts.ReviewSince = strings.TrimSpace(args.since)
	opts.ReviewSources = historySources(app.agents, nil)
	env := captureDiscoveryEnv(agents.HistoryEnvKeys(app.agents.All()))
	cwd, _ := os.Getwd()
	if args.sup != nil {
		env = args.sup.job.DiscoveryEnv
		cwd = args.sup.job.DiscoveryCwd
		opts.ReviewRequest = args.sup.job.RequestID
		args.sup.independentRetry = len(opts.State.Projects) > 1
	}
	raw, _ := json.Marshal([]any{env, cwd})
	digest := sha256.Sum256(raw)
	opts.ReviewDiscovery = hex.EncodeToString(digest[:])
	job, found, err := backfillmeta.LoadJob(app.stateDir, opts.Account, opts.Profile)
	opts.ReviewAllowed = func() bool {
		if opts.ReviewGeneration == "" || app.historyFixture() != opts.ReviewGeneration || err != nil || !app.stateReady() {
			return false
		}
		if args.sup != nil && (!found || job.Generation != args.sup.job.Generation || args.sup.yielded.Load() || backfillmeta.IntentBusy(app.stateDir, opts.Account, opts.Profile)) {
			return false
		}
		current, exists, loadErr := backfillmeta.LoadJob(app.stateDir, opts.Account, opts.Profile)
		if loadErr != nil || exists != found || current.Generation != job.Generation || current.DesiredState == backfillmeta.DesiredPaused {
			return false
		}
		fresh, loadErr := app.loadProfileConfig(opts.Profile)
		return loadErr == nil && fresh.AuthURL == cfg.AuthURL && fresh.OTLPURL == cfg.OTLPURL && fresh.Environment == cfg.Environment && app.profileLane(fresh) == opts.Account
	}
}

type endSignIn struct {
	*signInSource
	held *auth.Credential
}

func (s endSignIn) Token(ctx context.Context, account string) (string, error) {
	if ctx.Err() != nil || s.held.Account() != account || s.held.Expired() || !s.held.RetiredAt.IsZero() || s.Account() != account {
		return "", auth.ErrNotLoggedIn
	}
	ident, err := auth.LoadIdentity(s.cfg.Dir, s.cfg.ProfileName)
	if err != nil || ident.SessionID != s.held.SessionID || !ident.RetiredAt.IsZero() {
		return "", auth.ErrNotLoggedIn
	}
	return s.held.AccessToken, nil
}

func (app *App) retryHistoryEnd(ctx context.Context, j backfillmeta.Job) {
	if j.ServerKey || api.RotationActive() || app.backfillJobReady(j) != nil {
		return
	}
	cfg, err := app.loadProfileConfig(j.Profile)
	if err != nil {
		return
	}
	rates, err := resolveHistoryRates(j.MaxRate, *cfg, true)
	if err != nil {
		return
	}
	held, err := auth.LoadCredential(cfg.Dir, j.Profile)
	if err != nil || held.Expired() || held.Account() != j.Account || held.CheckEnvironment(cfg.AuthURL) != nil {
		return
	}
	generation := app.historyFixture()
	allowed := func() bool {
		if generation == "" || app.historyFixture() != generation || ctx.Err() != nil || api.RotationActive() || backfillmeta.IntentBusy(app.stateDir, j.Account, j.Profile) || !app.stateReady() {
			return false
		}
		cur, found, err := backfillmeta.LoadJob(app.stateDir, j.Account, j.Profile)
		if err != nil || !found || cur.Generation != j.Generation || cur.DesiredState != backfillmeta.DesiredRunning && cur.DesiredState != backfillmeta.DesiredIdle {
			return false
		}
		fresh, err := app.loadProfileConfig(j.Profile)
		return err == nil && fresh.Environment == j.Environment && fresh.AuthURL == cfg.AuthURL && fresh.OTLPURL == cfg.OTLPURL && app.profileLane(fresh) == j.Account
	}
	if !allowed() {
		return
	}
	release, err := backfillmeta.AcquireBackground(app.stateDir, j.Account, j.Profile)
	if err != nil {
		return
	}
	defer release()
	attempt, cancel := context.WithTimeout(ctx, 5*time.Second)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(yieldPoll)
		defer tick.Stop()
		for {
			select {
			case <-attempt.Done():
				return
			case <-tick.C:
				if !allowed() {
					cancel()
					return
				}
			}
		}
	}()
	defer func() { cancel(); <-done }()
	transport := &history.Transport{Version: app.version, SignIn: endSignIn{app.signInSource(cfg), held}}
	transport.SetRates(rates)
	deliv := app.delivery()
	_ = history.RetryHistoryEnd(attempt, history.Options{
		ReviewUploads: true, ReviewGeneration: generation, ReviewAllowed: allowed, StateDir: app.stateDir, Account: j.Account, Profile: j.Profile, AuthURL: cfg.AuthURL,
		Sources: historySources(app.agents, nil), ConsentFor: historyConsent(app.dir, j.Profile), Transport: transport,
		EndpointFor: func(project string) string { return deliv.Endpoint(cfg, project) },
		UserIDFor: func(t routing.Project, endpoint string) string {
			user := app.selectedProjectUser(cfg, t, endpoint)
			if user != held.UserID {
				return ""
			}
			return user
		},
		ReloadState: func() (routing.State, error) {
			st, found, err := routing.Load(app.stateDir, j.Profile)
			if err != nil || !found || st.Account != j.Account {
				return routing.State{}, auth.ErrNotLoggedIn
			}
			return st, nil
		},
	})
}
