package cli

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestPersonalOrganization(t *testing.T) {
	personal := organization{ID: "o1", Name: "Personal", Type: "personal"}
	shared := organization{ID: "o2", Name: "Acme", Type: "shared"}
	untyped := organization{ID: "o3", Name: "Old"}
	secondPersonal := organization{ID: "o4", Name: "Personal 2", Type: "PERSONAL"}
	for _, tc := range []struct {
		name    string
		orgs    []organization
		wantErr error
	}{
		{"only the personal organization", []organization{personal}, nil},
		{"personal and shared", []organization{personal, shared}, nil},
		{"personal listed after others", []organization{shared, untyped, personal}, nil},
		{"no organizations", nil, errNoPersonalWorkspace},
		{"only a shared organization", []organization{shared}, errNoPersonalWorkspace},
		{"an organization without a type", []organization{untyped}, errNoPersonalWorkspace},
		{"two personal organizations", []organization{personal, shared, secondPersonal}, errManyPersonal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := personalOrganization(tc.orgs)
			if tc.wantErr == nil {
				if err != nil || got != personal {
					t.Fatalf("personalOrganization = %+v, %v; want %+v", got, err, personal)
				}
				return
			}
			if err != tc.wantErr || !errors.As(err, new(*incompatibleError)) {
				t.Fatalf("personalOrganization err = %v\nwant %v", err, tc.wantErr)
			}
		})
	}
}

func TestDefaultProject(t *testing.T) {
	def := project{ID: "p1", Name: "Default", IsDefault: true}
	other := project{ID: "p2", Name: "Other"}
	another := project{ID: "p3", Name: "Another"}
	secondDefault := project{ID: "p4", Name: "Default 2", IsDefault: true}
	for _, tc := range []struct {
		name     string
		projects []project
		wantErr  error
	}{
		{"only the default", []project{def}, nil},
		{"default and others", []project{def, other}, nil},
		{"default listed after others", []project{other, another, def}, nil},
		{"no projects", nil, errNoDefaultProject},
		{"one project that is not the default", []project{other}, errNoDefaultProject},
		{"many projects, none the default", []project{other, another}, errNoDefaultProject},
		{"two defaults", []project{def, other, secondDefault}, errManyDefaultProjects},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := defaultProject(tc.projects)
			if tc.wantErr == nil {
				if err != nil || got != def {
					t.Fatalf("defaultProject = %+v, %v; want %+v", got, err, def)
				}
				return
			}
			if err != tc.wantErr || !errors.As(err, new(*incompatibleError)) {
				t.Fatalf("defaultProject err = %v\nwant %v", err, tc.wantErr)
			}
		})
	}
}

func TestRefusalsKeepThePrefixesTermaDesktopMatches(t *testing.T) {
	for _, tc := range []struct {
		err    error
		prefix string
	}{
		{errNoPersonalWorkspace, "this account has no personal workspace yet:"},
		{errNoDefaultProject, "your personal workspace has no default project yet:"},
		{errManyPersonal, "this account is not compatible with this version of Terma CLI:"},
		{errManyDefaultProjects, "this account is not compatible with this version of Terma CLI:"},
	} {
		if !strings.HasPrefix(tc.err.Error(), tc.prefix) {
			t.Errorf("%q does not start with %q", tc.err, tc.prefix)
		}
	}
}

func TestRoutingNotice(t *testing.T) {
	tail := " This version of Terma CLI sends session data to your personal project only. To keep recording for your other organizations, use the latest Terma CLI 0.3 release."
	for _, tc := range []struct {
		name string
		ws   workspace
		want string
	}{
		{"single personal workspace", workspace{}, ""},
		{"one other organization", workspace{otherOrgs: 1}, "you also belong to 1 other organization." + tail},
		{"other organizations", workspace{otherOrgs: 4}, "you also belong to 4 other organizations." + tail},
		{"other personal projects", workspace{otherProjects: 2}, "you also have 2 other projects in your personal workspace." + tail},
		{"both", workspace{otherOrgs: 2, otherProjects: 1}, "you also belong to 2 other organizations and have 1 other project in your personal workspace." + tail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.ws.routingNotice(); got != tc.want {
				t.Fatalf("routingNotice = %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestRoutingWarningIsABannerNamingTheNotice(t *testing.T) {
	var b strings.Builder
	writeRoutingWarning(&b, "you also belong to 4 other organizations. This version of Terma CLI sends session data to your personal project only. To keep recording for your other organizations, use the latest Terma CLI 0.3 release.")
	got := strings.Join(strings.Fields(b.String()), " ")
	if want := "! Warning: you also belong to 4 other organizations. This version of Terma CLI sends session data to your personal project only. To keep recording for your other organizations, use the latest Terma CLI 0.3 release."; got != want {
		t.Fatalf("banner = %q\nwant %q", got, want)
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
