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
	if err != nil || !strings.Contains(out, "your user profile") || !strings.Contains(out, "org-ci › Personal") || !strings.Contains(out, "SAVED DESTINATION") || strings.Count(out, "(nothing is sent now)") != 2 || strings.Contains(out, "org-mine") {
		t.Fatalf("config profiles: %v\n%s", err, out)
	}
	out, err = runTerma(t, "config", "profiles", "-o", "csv")
	if err != nil || !strings.Contains(out, ",PROFILE,ORGANIZATION\n") || !strings.Contains(out, "mine,org-mine\n") {
		t.Fatalf("config profiles -o csv: %v\n%s", err, out)
	}
}

func TestConfigShowSaysWhereDataGoes(t *testing.T) {
	useConfigDir(t, t.TempDir())
	if err := config.UpdateProfile(testApp.dir, config.DefaultProfile, func(p *config.Profile) {
		p.OrganizationName, p.Project, p.ProjectName = "Acme", "p1", config.PersonalProjectName
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, key, want, unwanted string
		args                      []string
	}{
		{"never signed in", "", "saved destination:  your user profile (nothing is sent now)", "Acme", []string{"-o", "table"}},
		{"never signed in, account", "", "not signed in", "cli token", []string{"-o", "table"}},
		{"a person's csv keeps its rows", "", "organization,Acme\nproject,Personal\nauth,cli token\n", "saved destination", []string{"-o", "csv"}},
		{"a server key in the environment", "ter_srv_x", "saved destination:  your user profile", "Acme", []string{"-o", "table"}},
		{"another project", "", "requested project:  p2", "Acme", []string{"-o", "table", "--project", "p2"}},
		{"another project keeps the saved destination", "", "saved destination:  your user profile", "Acme", []string{"-o", "table", "--project", "p2"}},
		{"the saved project named", "", "requested project:  p1", "Acme", []string{"-o", "table", "--project", "p1"}},
		{"another project's csv keeps its rows", "", "organization,Acme\nproject,Personal\n", "saved destination", []string{"-o", "csv", "--project", "p2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TERMA_API_KEY", tc.key)
			out, err := runTerma(t, append([]string{"config", "show"}, tc.args...)...)
			if err != nil || !strings.Contains(out, tc.want) || strings.Contains(out, tc.unwanted) {
				t.Fatalf("config show: %v; want %q, not %q\n%s", err, tc.want, tc.unwanted, out)
			}
		})
	}
}
