package cli

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestPersonalOrganization(t *testing.T) {
	personal := organization{ID: "o1", Name: "Personal", Type: "personal"}
	shared := organization{ID: "o2", Name: "Acme", Type: "shared"}
	untyped := organization{ID: "o3", Name: "Old"}
	twoOrgs := "this account is not compatible with this version of Terma CLI: it belongs to 2 organizations. " +
		soloOnly + " " + sharedUseOlder + " " + nothingSetUp
	for _, tc := range []struct {
		name string
		orgs []organization
		want string
	}{
		{"compatible", []organization{personal}, ""},
		{"no organizations", nil, errNoPersonalWorkspace.Error()},
		{"only a shared organization", []organization{shared}, errNoPersonalWorkspace.Error()},
		{"an organization without a type", []organization{untyped}, errNoPersonalWorkspace.Error()},
		{"two organizations", []organization{personal, shared}, twoOrgs},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := personalOrganization(tc.orgs)
			if tc.want == "" {
				if err != nil || got != personal {
					t.Fatalf("personalOrganization = %+v, %v; want %+v", got, err, personal)
				}
				return
			}
			if err == nil || err.Error() != tc.want || !errors.As(err, new(*incompatibleError)) {
				t.Fatalf("personalOrganization err = %v\nwant %s", err, tc.want)
			}
		})
	}
}

func TestDefaultProject(t *testing.T) {
	def := project{ID: "p1", Name: "Default", IsDefault: true}
	other := project{ID: "p2", Name: "Other"}
	twoProjects := "this account is not compatible with this version of Terma CLI: its personal workspace has 2 projects. " +
		soloOnly + " " + sharedUseOlder + " " + nothingSetUp
	for _, tc := range []struct {
		name     string
		projects []project
		want     string
	}{
		{"compatible", []project{def}, ""},
		{"no projects", nil, errNoDefaultProject.Error()},
		{"one project that is not the default", []project{other}, errNoDefaultProject.Error()},
		{"two projects", []project{def, other}, twoProjects},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := defaultProject(tc.projects)
			if tc.want == "" {
				if err != nil || got != def {
					t.Fatalf("defaultProject = %+v, %v; want %+v", got, err, def)
				}
				return
			}
			if err == nil || err.Error() != tc.want || !errors.As(err, new(*incompatibleError)) {
				t.Fatalf("defaultProject err = %v\nwant %s", err, tc.want)
			}
		})
	}
}

func TestProjectDecodesAMissingIsDefaultAsFalse(t *testing.T) {
	for body, want := range map[string]bool{
		`{"projects":[{"id":"p1","name":"Default","organization_id":"o1"}]}`:                    false,
		`{"projects":[{"id":"p1","name":"Default","organization_id":"o1","is_default":false}]}`: false,
		`{"projects":[{"id":"p1","name":"Default","organization_id":"o1","is_default":true}]}`:  true,
	} {
		var resp listProjectsResponse
		if err := json.Unmarshal([]byte(body), &resp); err != nil || len(resp.Projects) != 1 || resp.Projects[0].IsDefault != want {
			t.Fatalf("%s decoded to %+v, %v; want is_default %v", body, resp.Projects, err, want)
		}
		if _, err := defaultProject(resp.Projects); want != (err == nil) {
			t.Fatalf("%s: defaultProject err = %v", body, err)
		}
	}
}
