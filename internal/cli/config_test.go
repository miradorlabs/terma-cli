package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/config"
)

func TestConfigProfilesAreListedByName(t *testing.T) {
	useConfigDir(t, t.TempDir())
	names := []string{"staging", "alpha", "work", "default", "beta", "personal", "zeta", "client"}
	for _, name := range names {
		if err := config.UpdateProfile(testApp.dir, name, func(p *config.Profile) { p.OrganizationName = "org-" + name }); err != nil {
			t.Fatal(err)
		}
	}

	out, err := runTerma(t, "config", "profiles")
	if err != nil {
		t.Fatalf("config profiles: %v\n%s", err, out)
	}
	last := -1
	for _, name := range []string{"alpha", "beta", "client", "default", "personal", "staging", "work", "zeta"} {
		at := strings.Index(out, "org-"+name)
		if at < 0 {
			t.Fatalf("profile %s is missing:\n%s", name, out)
		}
		if at < last {
			t.Fatalf("profile %s is listed out of order:\n%s", name, out)
		}
		last = at
	}
}

func TestConfig_APIKeyIsNotSerializable(t *testing.T) {
	encoded, err := json.Marshal(&config.Config{
		ProfileName: "default",
		APIKey:      "ter_srv_secret",
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(encoded), "ter_srv_secret") {
		t.Fatalf("config.Config serialized the API key: %s", encoded)
	}
}

func TestConfigProfilesNameAPersonsDestination(t *testing.T) {
	useConfigDir(t, t.TempDir())
	for name, serverKey := range map[string]bool{"mine": false, "ci": true} {
		if err := config.UpdateProfile(testApp.dir, name, func(p *config.Profile) {
			p.OrganizationName, p.Project, p.ProjectName, p.ServerKeySignIn = "org-"+name, "p1", config.PersonalProjectName, serverKey
		}); err != nil {
			t.Fatal(err)
		}
	}
	out, err := runTerma(t, "config", "profiles", "-o", "table")
	if err != nil || !strings.Contains(out, "your user profile") || !strings.Contains(out, "org-ci") || strings.Contains(out, "org-mine") {
		t.Fatalf("config profiles: %v\n%s", err, out)
	}
}
