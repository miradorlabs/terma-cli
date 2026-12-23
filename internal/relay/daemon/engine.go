package daemon

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/notifications"
	"github.com/miradorlabs/terma-cli/internal/procinfo"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

const PolicyRefreshInterval = time.Minute

type Deps struct {
	Version              string
	Correlators          []shape.Correlator
	Capturers            []shape.Capturer
	AgentName            func(tool string) string
	RelayTargets         func(selected []string) []string
	Endpoint             func(cfg *config.Config, projectID string) string
	User                 func(cfg *config.Config, projectID, endpoint string) string
	HookPolicy           func() config.Policy
	LoadConfig           func() (*config.Config, error)
	RefreshPolicy        func(ctx context.Context, cfg *config.Config) error
	RefreshProject       func(ctx context.Context, cfg *config.Config, account string, t routing.Project) (routing.Refresh, error)
	SyncCoachGuide       func(ctx context.Context, cfg *config.Config) error
	PendingNotifications func(ctx context.Context, cfg *config.Config, account string, t routing.Project, req notifications.Request) (notifications.Response, error)
	ProjectUser          func(cfg *config.Config, project routing.Project, endpoint string) string
	ActiveProfile        func() string
	LoadProfile          func(name string) (*config.Config, error)
	Bind                 func(opts *relay.Options, cfg *config.Config)
}

type Settings struct {
	Hold, Heartbeat time.Duration
	Debug           bool
}

func SettingsFromEnv() Settings {
	s := Settings{Hold: relay.DefaultHold, Debug: os.Getenv("TERMA_RELAY_DEBUG") == "1"}
	if v, err := time.ParseDuration(os.Getenv("TERMA_RELAY_HOLD")); err == nil && v > 0 {
		s.Hold = v
	}
	if v, err := time.ParseDuration(os.Getenv("TERMA_RELAY_HEARTBEAT")); err == nil && v > 0 {
		s.Heartbeat = v
	}
	return s
}

func Prepare(cfg *config.Config) {
	if !cfg.Policy.Validated() {
		cfg.Policy = config.NoPolicy(cfg.OrganizationID, cfg.AuthURL)
	}
}

func (d Deps) Engine(ctx context.Context, stateDir string, cfg *config.Config, s Settings, logw io.Writer) relay.Options {
	opts := relay.Options{Correlators: d.Correlators, Capturers: d.Capturers,
		Hold: s.Hold, Dir: filepath.Join(claim.Dir(stateDir), relay.OutboxDir), Version: d.Version,
		Lookup:         func(sessionID string, now time.Time) (claim.Claim, bool) { return claim.Read(stateDir, sessionID, now) },
		Guide:          func(account, sessionID string) (relay.Guide, bool) { return sessionGuide(stateDir, account, sessionID) },
		HeartbeatEvery: s.Heartbeat,
		PeerPID:        procinfo.FindSender, ProcessAlive: procinfo.Alive, ClaimCacheTTL: time.Second, PolicyCacheTTL: time.Second,
		HomeDir: homeDir()}
	if cfg != nil {
		opts.Profile = cfg.ProfileName
	}
	if stateDir != "" {
		opts.LaneFile, opts.TokenFile = filepath.Join(stateDir, relay.LaneFileName), claim.TokenPath(stateDir)
	}
	if d.Bind != nil {
		d.Bind(&opts, cfg)
	}
	if s.Debug && logw != nil {
		opts.Logf = func(f string, a ...any) { fmt.Fprintf(logw, time.Now().Format("15:04:05.000 ")+f+"\n", a...) }
	}
	return opts
}

func homeDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		home = resolved
	}
	if home = filepath.Clean(home); !filepath.IsAbs(home) || home == filepath.VolumeName(home)+string(filepath.Separator) {
		return ""
	}
	return home
}

func (d Deps) Projects(cfg *config.Config) *Projects {
	return NewProjects(cfg, ProjectsDeps{
		AgentName: d.AgentName, RelayTargets: d.RelayTargets, Endpoint: d.Endpoint,
		User: d.ProjectUser, Active: d.ActiveProfile, Profile: d.LoadProfile,
	})
}

func (d Deps) Resolver(cfg *config.Config) func(claim.Claim) (relay.Policy, error) {
	return Resolver(cfg, ResolverDeps{AgentName: d.AgentName, RelayTargets: d.RelayTargets,
		Endpoint: func(projectID string, serverKey bool) string {
			live := *cfg
			live.ServerKeySignIn = serverKey
			return d.Endpoint(&live, projectID)
		},
		User: func(projectID, endpoint string) string { return d.User(cfg, projectID, endpoint) }})
}

func (d Deps) CatchAll() func() (claim.Claim, bool) { return CatchAll(d.HookPolicy) }

func (d Deps) Refresher() *PolicyRefresher {
	return &PolicyRefresher{
		Interval: PolicyRefreshInterval,
		Discover: 5 * time.Second,
		Projects: func() []string {
			cfg, err := d.LoadConfig()
			if err != nil {
				return nil
			}
			if cfg.StateDir != "" && cfg.ProfileName != "" {
				if _, found, rerr := routing.Load(cfg.StateDir, cfg.ProfileName); found || rerr != nil {
					return nil
				}
			}
			projects := keystore.CollectionProjects(cfg.Dir)
			selected := cmp.Or(cfg.Policy.Project(), cfg.Project)
			if selected != "" && !slices.Contains(projects, selected) {
				projects = append(projects, selected)
			}
			return projects
		},
		Fetched: func(project string) time.Time {
			cfg, err := d.LoadConfig()
			if err != nil {
				return time.Time{}
			}
			if cached, ok := routing.ValidatedPolicy(cfg, project); ok {
				return cached.FetchedAt
			}
			return time.Time{}
		},
		Refresh: func(ctx context.Context, project string) error {
			cfg, err := d.LoadConfig()
			if err != nil {
				return err
			}
			scoped := *cfg
			scoped.ProjectID = project
			return d.RefreshPolicy(ctx, &scoped)
		},
	}
}
