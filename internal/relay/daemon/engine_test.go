package daemon

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func TestARelayCapturesNothingBeforeTheFirstFetch(t *testing.T) {
	t.Setenv("TERMA_POLICY_STUB", "")
	configDir := t.TempDir()
	for _, pol := range []config.Policy{
		{},
		{Mode: config.ModeRepo, IncludePrompts: true, ProjectID: "t1"},
	} {
		cfg := &config.Config{Dir: configDir, OrganizationID: "org_a", AuthURL: "https://auth.example", Policy: pol}
		Prepare(cfg)
		if cfg.Policy.IncludePrompts || cfg.Policy.IncludeToolContent || !cfg.Policy.CollectsNothing || cfg.Policy.Global() {
			t.Errorf("Prepare(%+v) = %+v", pol, cfg.Policy)
		}
	}
	fetched := config.Policy{Mode: config.ModeRepo, IncludePrompts: true, ProjectID: "t1", FetchedAt: time.Now()}
	cfg := &config.Config{Dir: configDir, Policy: fetched}
	if Prepare(cfg); cfg.Policy.CollectsNothing || !cfg.Policy.IncludePrompts {
		t.Fatalf("a validated policy was replaced: %+v", cfg.Policy)
	}
}

func TestSettingsComeFromTheEnvironment(t *testing.T) {
	t.Setenv("TERMA_RELAY_HOLD", "3s")
	t.Setenv("TERMA_RELAY_HEARTBEAT", "-1s")
	t.Setenv("TERMA_RELAY_DEBUG", "1")
	if s := SettingsFromEnv(); s.Hold != 3*time.Second || s.Heartbeat != 0 || !s.Debug {
		t.Fatalf("SettingsFromEnv = %+v", s)
	}
	t.Setenv("TERMA_RELAY_HOLD", "nonsense")
	t.Setenv("TERMA_RELAY_DEBUG", "")
	if s := SettingsFromEnv(); s.Hold != relay.DefaultHold || s.Debug {
		t.Fatalf("SettingsFromEnv = %+v", s)
	}
}

func TestTheEngineStartsNothing(t *testing.T) {
	t.Parallel()
	d := Deps{
		RefreshPolicy: func(context.Context, *config.Config) error { t.Fatal("fetched while assembling"); return nil },
		HookPolicy:    func() config.Policy { return config.Policy{} },
	}
	var log bytes.Buffer
	opts := d.Engine(t.Context(), t.TempDir(), &config.Config{}, Settings{Hold: time.Second, Heartbeat: time.Minute}, &log)
	if opts.Hold != time.Second || opts.HeartbeatEvery != time.Minute || opts.Resolve != nil || opts.CatchAll != nil || opts.Logf != nil {
		t.Fatalf("Engine = %+v", opts)
	}
	if opts := d.Engine(t.Context(), t.TempDir(), &config.Config{}, Settings{Debug: true}, &log); opts.Logf == nil {
		t.Fatal("debug settings logged nothing")
	}
}

func TestTheEngineNamesTheHomeDirectory(t *testing.T) {
	target := t.TempDir()
	link := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(target, link); err != nil {
		t.Skip(err)
	}
	resolved, _ := filepath.EvalSymlinks(target)
	for home, want := range map[string]string{link: resolved, link + "/": resolved, target + "//": resolved, "relative/home": "", "/": ""} {
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		got := (Deps{HookPolicy: func() config.Policy { return config.Policy{} }}).Engine(t.Context(), t.TempDir(), &config.Config{}, Settings{}, nil).HomeDir
		if got != want {
			t.Errorf("HOME=%q: HomeDir = %q, want %q", home, got, want)
		}
	}
}

func TestTheRefresherKeepsTheSelectedProjectFresh(t *testing.T) {
	t.Parallel()
	configDir := t.TempDir()
	var refreshed []string
	d := Deps{
		LoadConfig: func() (*config.Config, error) {
			return &config.Config{Dir: configDir, Policy: config.Policy{Mode: config.ModeGlobal, DefaultProjectID: "t1"}}, nil
		},
		RefreshPolicy: func(_ context.Context, cfg *config.Config) error {
			refreshed = append(refreshed, cfg.ProjectID)
			return nil
		},
	}
	r := d.Refresher()
	if projects := r.Projects(); !slices.Equal(projects, []string{"t1"}) {
		t.Fatalf("Projects = %v", projects)
	}
	if !r.Fetched("t1").IsZero() {
		t.Fatal("a project never fetched has a fetch time")
	}
	if err := r.Refresh(t.Context(), "t1"); err != nil || !slices.Equal(refreshed, []string{"t1"}) {
		t.Fatalf("Refresh = %v, refreshed %v", err, refreshed)
	}
}

func TestTheRefresherFindsASelectedProjectWithNoPolicyStored(t *testing.T) {
	t.Parallel()
	configDir := t.TempDir()
	d := Deps{LoadConfig: func() (*config.Config, error) {
		return &config.Config{Dir: configDir, Project: "t1", Policy: config.NoPolicy("", "")}, nil
	}}
	if projects := d.Refresher().Projects(); !slices.Equal(projects, []string{"t1"}) {
		t.Fatalf("Projects = %v; want the profile's selected project", projects)
	}
}

func TestAFreshBindingIsHeldUntilTheRelayFetchesItsPolicy(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("TERMA_POLICY_STUB", "")
	const org, auth = "org_a", "https://auth.example"
	t.Setenv("TERMA_AUTH_URL", auth)
	cfg := &config.Config{Dir: configDir, StateDir: configDir, ProfileName: "default", OrganizationID: org, AuthURL: auth}
	if err := config.UpdateProfile(configDir, cfg.ProfileName, func(p *config.Profile) { p.OrganizationID, p.Harnesses = org, []string{"claude"} }); err != nil {
		t.Fatal(err)
	}
	if err := keystore.Set(configDir, "p1", mintedKey, keystore.HostsOf(cfg)); err != nil {
		t.Fatal(err)
	}
	resolve := Resolver(cfg, ResolverDeps{AgentName: func(string) string { return "claude" }, Endpoint: func(string, bool) string { return "https://otel.example" },
		RelayTargets: func(s []string) []string { return s }})
	c := claim.Claim{ProjectID: "p1", Tool: "claude"}
	if pol, err := resolve(c); err == nil {
		t.Fatalf("a project with no policy fetched was granted %+v", pol)
	}

	var fetched []string
	d := Deps{
		LoadConfig: func() (*config.Config, error) { return config.Load(configDir, configDir, config.Overrides{}) },
		RefreshPolicy: func(_ context.Context, scoped *config.Config) error {
			fetched = append(fetched, scoped.ProjectID)
			pol := config.Policy{Mode: config.ModeRepo, IncludePrompts: true, OrganizationID: org, AuthURL: auth,
				ProjectID: scoped.ProjectID, Revision: 1, FetchedAt: time.Now()}
			return routing.StorePolicy(scoped, &pol)
		},
	}
	r := d.Refresher()
	if !slices.Contains(r.Projects(), "p1") || !r.Fetched("p1").IsZero() {
		t.Fatalf("the fresh project was not due at once: projects %v", r.Projects())
	}
	if err := r.Refresh(t.Context(), "p1"); err != nil || !slices.Equal(fetched, []string{"p1"}) {
		t.Fatalf("Refresh = %v, fetched %v", err, fetched)
	}
	pol, err := resolve(c)
	if err != nil || !pol.IncludePrompts || pol.IncludeToolContent || pol.Signals != nil {
		t.Fatalf("after the fetch: %+v, %v; want the project's prompts-only policy", pol, err)
	}
}

func TestARunningRelayKeepsThePolicyFresh(t *testing.T) {
	t.Parallel()
	r := Deps{}.Refresher()
	if r.Interval+r.Discover >= config.PolicyStaleAfter {
		t.Fatalf("refresh every %v, discover every %v: a running relay's policy looks stale after %v", r.Interval, r.Discover, config.PolicyStaleAfter)
	}
}
