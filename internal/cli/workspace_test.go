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
			if !errors.Is(err, tc.wantErr) || !errors.As(err, new(*incompatibleError)) {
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
			if !errors.Is(err, tc.wantErr) || !errors.As(err, new(*incompatibleError)) {
				t.Fatalf("defaultProject err = %v\nwant %v", err, tc.wantErr)
			}
		})
	}
}

// Terma Desktop recognizes a refusal by how it starts, so a grant's refusals keep that text.
func TestDesktopRefusalsKeepThePrefixTermaDesktopMatches(t *testing.T) {
	const prefix = "this account is not compatible with this version of Terma CLI: "
	for _, err := range []*incompatibleError{errNoPersonalWorkspace, errNoDefaultProject, errManyPersonal, errManyDefaultProjects} {
		got := err.forDesktop()
		if !strings.HasPrefix(got, prefix) || strings.Count(got, prefix) != 1 {
			t.Errorf("%q does not start once with %q", got, prefix)
		}
		if found := accountModelPattern.FindString(got); found != "" {
			t.Errorf("%q mentions %q", got, found)
		}
	}
}

func TestRoutingNotice(t *testing.T) {
	const notice = "this version of Terma CLI sends session data to your user profile only."
	for _, tc := range []struct {
		name string
		ws   workspace
		want string
	}{
		{"nothing else", workspace{}, ""},
		{"other organizations", workspace{otherOrgs: 4}, notice},
		{"other projects", workspace{otherProjects: 2}, notice},
		{"both", workspace{otherOrgs: 2, otherProjects: 1}, notice},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.ws.routingNotice(); got != tc.want {
				t.Fatalf("routingNotice = %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestRoutingWarningIsABanner(t *testing.T) {
	var b strings.Builder
	writeRoutingWarning(&b, workspace{otherOrgs: 4}.routingNotice())
	if want := "\n! Warning: this version of Terma CLI sends session data to your user profile only.\n"; b.String() != want {
		t.Fatalf("banner = %q\nwant %q", b.String(), want)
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
