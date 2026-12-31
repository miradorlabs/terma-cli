package destination

import (
	"testing"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

const (
	id    = "aaaaaaaa-0000-4000-8000-000000000001"
	other = "aaaaaaaa-0000-4000-8000-000000000002"
)

func TestResolved(t *testing.T) {
	t.Parallel()
	person := config.Config{Project: id, ProjectName: config.PersonalProjectName, OrganizationName: "Acme"}
	key := config.Config{Project: id, ProjectName: "Web", OrganizationName: "Acme", Environment: config.EnvProd, ServerKeySignIn: true}
	named := key
	named.ProjectName = config.PersonalProjectName
	dev := key
	dev.OrganizationName, dev.OrganizationID, dev.Environment = "", "org-1", "dev"
	overridden := person
	overridden.ProjectID = other
	for _, tc := range []struct {
		name         string
		cfg          config.Config
		project      string
		want, detail string
	}{
		{"a person", person, id, UserProfile, UserProfile},
		{"a person, under --project", overridden, id, UserProfile, UserProfile},
		{"a person, for the overriding project", overridden, other, "Acme › " + other, "project " + other + " in Acme"},
		{"a server key", key, id, "Acme › Web", `project "Web" (aaaaaaaa) in Acme`},
		{"a server key's project named Personal", named, id, "Acme › Personal", `project "Personal" (aaaaaaaa) in Acme`},
		{"a server key off production", dev, id, "Web", `project "Web" (aaaaaaaa) in org-1 (dev)`},
		{"the name is another project's", key, other, "Acme › " + other, "project " + other + " in Acme"},
		{"nothing saved", config.Config{}, "", unnamed, unnamed},
	} {
		d := Resolved(&tc.cfg, tc.project)
		if d.Name() != tc.want || d.Detail() != tc.detail {
			t.Errorf("%s: %q, %q; want %q, %q", tc.name, d.Name(), d.Detail(), tc.want, tc.detail)
		}
	}
}

func TestSavedAs(t *testing.T) {
	t.Parallel()
	person := Saved(&config.Profile{Project: id, ProjectName: config.PersonalProjectName, OrganizationName: "Acme"})
	for want, got := range map[string]string{
		UserProfile:                            person.SavedAs(true),
		UserProfile + " (nothing is sent now)": person.SavedAs(false),
		"none":                                 Saved(&config.Profile{}).SavedAs(false),
		"Acme › Web":                           Saved(&config.Profile{Project: id, ProjectName: "Web", OrganizationName: "Acme", ServerKeySignIn: true}).SavedAs(true),
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestRoutedNamesAndList(t *testing.T) {
	t.Parallel()
	for _, tc := range [][3]string{
		{"Mirador Dev", "Engineering", "Mirador Dev › Engineering"},
		{"Terma Demo", "Demo", "Terma Demo"},
		{"Acme", "Default", "Acme"},
		{"Acme", "Acme Web", "Acme Web"},
		{"Beta Labs", "Beta Core", "Beta Core"},
		{"", "Core", "Core"},
		{"", "", id},
	} {
		if got := Routed(routing.Project{ProjectID: id}, tc[0], tc[1]).Name(); got != tc[2] {
			t.Errorf("Name(%q, %q) = %q, want %q", tc[0], tc[1], got, tc[2])
		}
	}
	got := List([]Destination{
		{Organization: "Mirador Dev", Project: "Engineering"},
		Routed(routing.Project{Personal: true}, "Someone's Personal", "Default"),
		{Organization: "Terma Demo", Project: "Demo"},
		{Organization: "Mirador Dev", Project: "Platform"},
	})
	if want := "Mirador Dev › Engineering, Platform\nTerma Demo › Demo\n" + UserProfile; got != want {
		t.Errorf("List = %q, want %q", got, want)
	}
}

func TestProblem(t *testing.T) {
	t.Parallel()
	for class, want := range map[routing.ErrorClass]string{
		routing.OrgAccessLost: "your account no longer has access to it",
		routing.Terminal:      "Terma could not find it",
		"":                    "its refreshes were refused",
	} {
		if got := Problem(class); got != want {
			t.Errorf("%q: %q, want %q", class, got, want)
		}
	}
}
