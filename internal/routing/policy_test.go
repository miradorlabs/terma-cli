package routing

import (
	"bytes"
	"os"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
)

func TestEffectivePolicyIsolatesProjectsAndExpires(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	a := config.DefaultPolicy()
	a.ProjectID, a.OrganizationID, a.AuthURL, a.FetchedAt, a.IncludePrompts = "project-a", "org", "https://dev.example", time.Now(), false
	b := a
	b.ProjectID, b.IncludePrompts = "project-b", true
	for _, p := range []config.Policy{a, b} {
		if err := config.WritePolicy(dir, p); err != nil {
			t.Fatal(err)
		}
	}
	if EffectivePolicy(dir, b, "project-a").IncludePrompts || !EffectivePolicy(dir, a, "project-b").IncludePrompts {
		t.Fatal("borrowed another project's capture policy")
	}
	if !EffectivePolicy(dir, b, "unknown").CollectsNothing {
		t.Fatal("an unknown project borrowed the selected project's grant")
	}
	other := b
	other.OrganizationID = "other"
	if !EffectivePolicy(dir, other, "project-b").CollectsNothing {
		t.Fatal("a policy crossed organizations")
	}
	a.FetchedAt = time.Now().Add(-config.MaxPolicyAge - time.Hour)
	if err := config.WritePolicy(dir, a); err != nil {
		t.Fatal(err)
	}
	if got := EffectivePolicy(dir, b, "project-a"); !got.CollectsNothing || got.IncludePrompts {
		t.Fatalf("an expired policy granted %+v", got)
	}
}

func TestStorePolicyRefusesAnotherLoginsOrAnOlderPolicy(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := &config.Config{Dir: dir, StateDir: dir, ProfileName: "default", OrganizationID: "org_a", AuthURL: "https://auth.example"}
	for _, pol := range []config.Policy{
		{Mode: config.ModeRepo, ProjectID: "t1", OrganizationID: "org_b", AuthURL: "https://auth.example", FetchedAt: time.Now()},
		{Mode: config.ModeRepo, ProjectID: "t1", OrganizationID: "org_a", AuthURL: "https://auth.other", FetchedAt: time.Now()},
	} {
		if err := StorePolicy(cfg, &pol); err == nil {
			t.Errorf("stored %+v under %s/%s", pol, cfg.OrganizationID, cfg.AuthURL)
		}
	}
	if _, ok, err := config.ReadPolicy(dir, "t1"); err != nil || ok {
		t.Fatalf("a refused policy was stored: %v", err)
	}

	pol := config.Policy{Mode: config.ModeRepo, ProjectID: "t1", OrganizationID: "org_a", AuthURL: "https://auth.example", Revision: 9, FetchedAt: time.Now()}
	if err := StorePolicy(cfg, &pol); err != nil {
		t.Fatal(err)
	}
	older := pol
	older.Revision = 8
	if err := StorePolicy(cfg, &older); err == nil {
		t.Fatal("accepted an older revision")
	}
}

func TestEachProjectKeepsItsPolicyAndEachProfileItsProject(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	scoped := func(profile string, project string) *config.Config {
		return &config.Config{Dir: dir, StateDir: dir, ProfileName: profile, OrganizationID: "org_a", AuthURL: "https://auth.example",
			Policy: config.Policy{ProjectID: project}}
	}
	policy := func(project string) *config.Policy {
		return &config.Policy{Mode: config.ModeRepo, ProjectID: project, OrganizationID: "org_a", AuthURL: "https://auth.example", Revision: 1, FetchedAt: time.Now()}
	}
	if err := StorePolicy(scoped("default", "live"), policy("live")); err != nil {
		t.Fatal(err)
	}
	if err := StorePolicy(scoped("other", "other"), policy("other")); err != nil {
		t.Fatal(err)
	}
	settings, err := os.ReadFile(config.Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	for _, project := range []string{"live", "other"} {
		if err := StorePolicy(scoped("default", "live"), policy(project)); err != nil {
			t.Fatal(err)
		}
	}
	for profile, project := range map[string]string{"default": "live", "other": "other"} {
		got, err := config.Load(dir, dir, config.Overrides{Profile: profile, AuthURL: "https://auth.example"})
		if err != nil || got.Policy.ProjectID != project || !got.Policy.Validated() {
			t.Fatalf("profile %s applies %+v, %v; want project %s", profile, got.Policy, err, project)
		}
	}
	if after, err := os.ReadFile(config.Path(dir)); err != nil || !bytes.Equal(after, settings) {
		t.Fatalf("a refresh rewrote config.json:\n%s", after)
	}
}

func TestStorePolicyClearsTheNameOfAProjectItReplaces(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := config.UpdateProfile(dir, "default", func(p *config.Profile) {
		p.OrganizationID, p.Project, p.ProjectName = "org_a", "live", "Live"
	}); err != nil {
		t.Fatal(err)
	}
	store := func(selected, project string) {
		t.Helper()
		cfg := &config.Config{Dir: dir, StateDir: dir, ProfileName: "default", OrganizationID: "org_a", AuthURL: "https://auth.example",
			Policy: config.Policy{ProjectID: selected}}
		pol := &config.Policy{Mode: config.ModeRepo, ProjectID: project, OrganizationID: "org_a", AuthURL: "https://auth.example", Revision: 1, FetchedAt: time.Now()}
		if err := StorePolicy(cfg, pol); err != nil {
			t.Fatal(err)
		}
	}
	name := func() string {
		t.Helper()
		file, err := config.LoadFile(dir)
		if err != nil {
			t.Fatal(err)
		}
		return file.Profiles["default"].ProjectName
	}
	if store("live", "live"); name() != "Live" {
		t.Fatalf("a refresh dropped the project's name: %q", name())
	}
	if store("other", "other"); name() != "" {
		t.Fatalf("another project kept the name %q", name())
	}
}
