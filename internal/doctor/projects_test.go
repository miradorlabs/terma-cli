package doctor

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/ui/style"
)

const (
	testAccount     = "0123456789abcdef"
	otherAccount    = "fedcba9876543210"
	testAuthURL     = "https://auth.example.test"
	testOrgAcme     = "11111111-1111-4111-8111-111111111111"
	testOrgBeta     = "22222222-2222-4222-8222-222222222222"
	testOrgOwn      = "33333333-3333-4333-8333-333333333333"
	testProjectPlat = "platform"
	testProjectCore = "core"
	testProjectOwn  = "personal"
	testOrgGamma    = "44444444-4444-4444-8444-444444444444"
	testProjectOps  = "ops"
)

func routedFixture(t *testing.T) Routing {
	t.Helper()
	now := time.Now().UTC()
	project := func(org, id string, personal bool, repos ...string) routing.Project {
		pol := config.Policy{
			Mode: config.ModeRepo, Repositories: repos, Revision: 1, FetchedAt: now,
			OrganizationID: org, AuthURL: testAuthURL, ProjectID: id, Wildcards: true, GitHooks: true,
		}
		if personal {
			pol.Mode = config.ModeGlobal
		}
		return routing.Project{OrganizationID: org, AuthURL: testAuthURL, ProjectID: id, Personal: personal, Policy: pol}
	}
	st := routing.State{Profile: config.DefaultProfile, Account: testAccount}
	for _, tm := range []routing.Project{
		project(testOrgAcme, testProjectPlat, false, "github.com/acme/*"),
		project(testOrgOwn, testProjectOwn, true),
	} {
		if _, err := st.Select(tm); err != nil {
			t.Fatal(err)
		}
	}
	return Routing{
		State:         st,
		ActiveAccount: testAccount,
		Projects:      map[string]string{testProjectPlat: "Platform", testProjectCore: "Core", testProjectOwn: "Personal"},
		Orgs:          map[string]string{testOrgAcme: "Acme", testOrgBeta: "Beta Labs", testOrgOwn: "Personal"},
	}
}

func TestProjectsCheckFailsClosedOnUnusableState(t *testing.T) {
	t.Parallel()
	now := time.Now()
	cases := []struct {
		name   string
		mutate func(*Routing)
		want   string
		fix    string
	}{
		{
			name:   "unreadable",
			mutate: func(r *Routing) { r.Err = errors.New("corrupt json") },
			want:   "cannot be read",
			fix:    "terma setup",
		},
		{
			name:   "missing",
			mutate: func(r *Routing) { r.Missing = true },
			want:   "no routing state",
			fix:    "terma setup",
		},
		{
			name:   "signed_out",
			mutate: func(r *Routing) { r.ActiveAccount = "" },
			want:   "not signed in",
			fix:    "terma setup",
		},
		{
			name:   "account_unreadable",
			mutate: func(r *Routing) { r.ActiveAccount = sendas.AccountUnreadable },
			want:   "cannot be read or paired",
			fix:    "terma setup",
		},
		{
			name:   "wrong_account",
			mutate: func(r *Routing) { r.ActiveAccount = otherAccount },
			want:   "belongs to another account",
			fix:    "terma setup",
		},
		{
			name:   "wrong_account_server_key",
			mutate: func(r *Routing) { r.ActiveAccount = sendas.NoPersonLane; r.ServerKey = true },
			want:   "belongs to another account",
			fix:    "TERMA_API_KEY=<the project's server key> terma setup",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := routedFixture(t)
			tc.mutate(&r)
			if c := ProjectsCheck(r, now); c.Status != Fail || !strings.Contains(c.Detail, tc.want) || c.Fix != tc.fix {
				t.Errorf("ProjectsCheck = %+v, want Fail containing %q with Fix %q", c, tc.want, tc.fix)
			}
			if c, project := RoutedRepository(r, "", nil, now); c.Status != Fail || project != nil || c.Fix != tc.fix {
				t.Errorf("RoutedRepository = %+v, %v", c, project)
			}
			if rows := ProjectRows(r, now); len(rows) != 1 || !strings.Contains(rows[0].Value, tc.want) {
				t.Errorf("ProjectRows = %+v", rows)
			}
		})
	}
}

func TestProjectsCheckEnrollmentHealthAndSingleSignInRemediation(t *testing.T) {
	t.Parallel()
	now := time.Now()

	r := routedFixture(t)
	r.State.Projects[0].Refusals = 2
	r.State.Projects[0].LastError = routing.OrgAccessLost
	c := ProjectsCheck(r, now)
	if c.Status != Fail || !strings.Contains(c.Detail, "and is skipped") || strings.Contains(c.Detail, "blocks") || !strings.Contains(c.Detail, "refused (you no longer have access to its organization)") ||
		!strings.Contains(c.Fix, "terma projects --release Platform") {
		t.Fatalf("OrgAccessLost check = %+v", c)
	}

	r = routedFixture(t)
	r.State.Projects[0].Refusals = 1
	r.State.Projects[0].LastError = routing.Terminal
	c = ProjectsCheck(r, now)
	if c.Status != Fail || !strings.Contains(c.Detail, "suspended (its organization says the project is gone)") || !strings.Contains(c.Detail, "blocks what it lists") {
		t.Fatalf("Terminal suspended check = %+v", c)
	}

	r = routedFixture(t)
	r.State.Projects[0].SignInNeeded = true
	r.State.Projects[1].SignInNeeded = true
	c = ProjectsCheck(r, now)
	if c.Status != Warn || c.Fix != "terma setup" || strings.Contains(c.Detail, "--org") || strings.Contains(c.Fix, "--org") {
		t.Fatalf("SignInNeeded check = %+v, want Warn with Fix 'terma setup' and no per-org instructions", c)
	}

	r = routedFixture(t)
	r.State.Projects[0].Policy.FetchedAt = now.Add(-config.MaxPolicyAge - time.Hour)
	c = ProjectsCheck(r, now)
	if c.Status != Warn || !strings.Contains(c.Detail, "over a week") {
		t.Fatalf("Expired check = %+v", c)
	}

	for _, tc := range []struct {
		name   string
		mutate func(*Routing)
		status Status
		fix    string
	}{
		{
			name: "expired_then_signin",
			mutate: func(r *Routing) {
				r.State.Projects[0].Policy.FetchedAt = now.Add(-config.MaxPolicyAge - time.Hour)
				r.State.Projects[1].SignInNeeded = true
			},
			status: Warn,
			fix:    "terma setup",
		},
		{
			name: "refused_then_signin",
			mutate: func(r *Routing) {
				r.State.Projects[0].Refusals = 2
				r.State.Projects[0].LastError = routing.OrgAccessLost
				r.State.Projects[1].SignInNeeded = true
			},
			status: Fail,
			fix:    "terma setup",
		},
		{
			name: "signin_then_refused",
			mutate: func(r *Routing) {
				r.State.Projects[0].SignInNeeded = true
				r.State.Projects[1].Refusals = 2
				r.State.Projects[1].LastError = routing.OrgAccessLost
			},
			status: Fail,
			fix:    "terma setup",
		},
		{
			name: "expired_then_refused",
			mutate: func(r *Routing) {
				r.State.Projects[0].Policy.FetchedAt = now.Add(-config.MaxPolicyAge - time.Hour)
				r.State.Projects[1].Refusals = 2
				r.State.Projects[1].LastError = routing.OrgAccessLost
			},
			status: Fail,
			fix:    "terma projects --release Personal (or wait for its policy to come back)",
		},
		{
			name: "shell_metachars_release",
			mutate: func(r *Routing) {
				r.Projects[r.State.Projects[0].ProjectID] = "R&D"
				r.State.Projects[0].Refusals = 2
				r.State.Projects[0].LastError = routing.OrgAccessLost
			},
			status: Fail,
			fix:    "terma projects --release 'R&D' (or wait for its policy to come back)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := routedFixture(t)
			tc.mutate(&r)
			c := ProjectsCheck(r, now)
			if c.Status != tc.status || c.Fix != tc.fix {
				t.Fatalf("ProjectsCheck = %+v, want status=%v fix=%q", c, tc.status, tc.fix)
			}
		})
	}
}

func collectsFixture(t *testing.T, now time.Time) Routing {
	t.Helper()
	r := routedFixture(t)
	r.Projects[testProjectOps], r.Orgs[testOrgGamma] = "Ops", "Gamma"
	r.State.Projects[0].Policy.Repositories = []string{"github.com/acme/one", "github.com/shared/tool"}
	r.State.Projects[0].Policy.UpdatedAt = now
	project := func(org, id string, age time.Duration, repos ...string) routing.Project {
		return routing.Project{OrganizationID: org, AuthURL: testAuthURL, ProjectID: id, Policy: config.Policy{
			Mode: config.ModeRepo, Repositories: repos, Revision: 1, FetchedAt: now, UpdatedAt: now.Add(-age), Wildcards: true,
			OrganizationID: org, AuthURL: testAuthURL, ProjectID: id,
		}}
	}
	for _, tm := range []routing.Project{
		project(testOrgBeta, testProjectCore, time.Hour, "github.com/acme/*", "github.com/shared/tool", "github.com/beta/core"),
		project(testOrgGamma, testProjectOps, 0, "github.com/gamma/*", "github.com/beta/core"),
	} {
		if _, err := r.State.Select(tm); err != nil {
			t.Fatal(err)
		}
	}
	ops := &r.State.Projects[slices.IndexFunc(r.State.Projects, func(t routing.Project) bool { return t.ProjectID == testProjectOps })]
	ops.Refusals, ops.LastError = 2, routing.OrgAccessLost
	return r
}

func render(ss []Section, cols int) string {
	var b strings.Builder
	(&Printer{W: &b, P: style.Plain(), Cols: cols}).Sections(ss)
	return b.String()
}

func TestProjectSectionsShowWhatEachProjectCollects(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 26, 9, 30, 0, 0, time.Local)
	r := collectsFixture(t, now)
	want := `Where your data goes
  ✓ 1. Acme › Platform  updated 26 Nov 09:30
       github.com/acme/one
       github.com/shared/tool
  ✓ 2. Beta Labs › Core  updated 26 Nov 08:30
     ! github.com/acme/*  partly collected by Platform
     ! github.com/shared/tool  collected by Platform
       github.com/beta/core
  ✓ 3. Personal  always last
       everything else
  ✗ Gamma › Ops  no access to this organization, skipped
    Projects are tried in order. The newest policy wins a shared repository.
`
	if got := render(r.projectSections(now), 80); got != want {
		t.Errorf("sections =\n%s\nwant\n%s", got, want)
	}

	r.State.Projects[0].SignInNeeded = true
	if got := render(r.projectSections(now), 80); !strings.Contains(got, "  ! 1. Acme › Platform  sign in again to send\n       github.com/acme/one\n") {
		t.Errorf("held winner:\n%s", got)
	}

	r.State.Projects[0].SignInNeeded = false
	own := &r.State.Projects[len(r.State.Projects)-1]
	own.Policy.Mode, own.Policy.Repositories = config.ModeRepo, []string{"github.com/me/dotfiles", "github.com/acme/one"}
	got := render(r.projectSections(now), 80)
	for _, w := range []string{
		"  ✓ 3. Personal  always last\n       github.com/me/dotfiles\n     ! github.com/acme/one  collected by Platform\n  ✗ Gamma",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("sections lack %q:\n%s", w, got)
		}
	}
	if strings.Contains(got, "everything else") || strings.Contains(got, "gamma") {
		t.Errorf("sections collect everything else or a refused project's list:\n%s", got)
	}

	r.State.Projects[0].Policy.Repositories = nil
	if got := render(r.projectSections(now), 80); !strings.Contains(got, "  ✓ 1. Acme › Platform  no repositories yet\n  ✓ 2.") {
		t.Errorf("empty list:\n%s", got)
	}
}

func TestProjectName(t *testing.T) {
	t.Parallel()
	for _, tc := range [][3]string{
		{"Mirador Dev", "Engineering", "Mirador Dev › Engineering"},
		{"Terma Demo", "Demo", "Terma Demo"},
		{"Acme", "Default", "Acme"},
		{"Acme", "Acme Web", "Acme Web"},
		{"Beta Labs", "Beta Core", "Beta Core"},
		{"", "Core", "Core"},
	} {
		if got := ProjectName(tc[0], tc[1]); got != tc[2] {
			t.Errorf("ProjectName(%q, %q) = %q, want %q", tc[0], tc[1], got, tc[2])
		}
	}
	r := routedFixture(t)
	if got := r.label(r.State.Projects[1]); got != "Personal" {
		t.Errorf("personal label = %q", got)
	}
}

func TestRoutedRepositoryAndDoctorWithOutboxLosses(t *testing.T) {
	t.Parallel()
	_, gitDir := listed(t)
	now := time.Now()
	r := routedFixture(t)

	c, project := RoutedRepository(r, gitDir, nil, now)
	if c.Status != Pass || project == nil || project.ProjectID != testProjectPlat ||
		!strings.Contains(c.Detail, "github.com/acme/one goes to Acme › Platform (github.com/acme/*)") {
		t.Fatalf("RoutedRepository = %+v, %v", c, project)
	}

	e := env(t, Probes{
		Credential: signedIn,
		Keys:       keyed,
		Spool:      func() SpoolState { return SpoolState{Open: true} },
		Relay: func() Relay {
			return Relay{
				OutboxLosses: map[string]int{"outbox_full": 2, "signed_out": 3, "no_destination": 5},
				OutboxLossAt: now,
			}
		},
	})
	e.Config.Policy = config.Policy{}
	e.Routing = &r

	rep := Run(t.Context(), e, Progress{})
	if tc := check(rep, KeyProjects); tc.Status != Pass {
		t.Errorf("KeyProjects = %+v", tc)
	}
	if pc := check(rep, KeyProject); pc.Status != Pass || !strings.Contains(pc.Detail, "goes to Acme › Platform") {
		t.Errorf("KeyProject = %+v", pc)
	}
	if hc := check(rep, KeyHooks); !strings.Contains(hc.Detail, "installed the first time an agent session is claimed here") {
		t.Errorf("KeyHooks = %+v", hc)
	}
	if oc := check(rep, KeyOutbox); oc.Status != Warn ||
		!strings.Contains(oc.Detail, "2 because the outbox was full") ||
		!strings.Contains(oc.Detail, "3 collected while signed out") ||
		!strings.Contains(oc.Detail, "5 with no routed destination") {
		t.Errorf("KeyOutbox = %+v", oc)
	}

	local, err := Local(t.Context(), e)
	if err != nil {
		t.Fatal(err)
	}
	var rowText []string
	for _, row := range local.Rows {
		rowText = append(rowText, row.Label+"|"+row.Value)
	}
	joined := strings.Join(rowText, "\n")
	for _, want := range []string{
		"Where your data goes|1. Acme › Platform (",
		"Repository|github.com/acme/one goes to Acme › Platform",
		"Records lost|terma dropped records it could not send",
		"5 with no routed destination",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("Local rows lack %q:\n%s", want, joined)
		}
	}
	if !strings.Contains(joined, "outbox was full") {
		t.Errorf("Local rows dropped #152 outbox_full loss:\n%s", joined)
	}
}

func TestProjectSectionsCapLongLists(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 26, 9, 30, 0, 0, time.Local)
	r := collectsFixture(t, now)
	many := make([]string, 50)
	for i := range many {
		many[i] = fmt.Sprintf("github.com/beta/repo%02d", i)
	}
	core := &r.State.Projects[1]
	core.Policy.Repositories = append(many, "github.com/shared/tool")
	got := render(r.projectSections(now), 80)
	if !strings.Contains(got, "       github.com/beta/repo04\n     ! + 46 more\n  ✓ 3.") || strings.Contains(got, "repo05") {
		t.Errorf("long list not capped at five with its hidden conflict marked:\n%s", got)
	}
	core.Policy.Repositories = many
	if got := render(r.projectSections(now), 80); !strings.Contains(got, "       github.com/beta/repo04\n       + 45 more\n") {
		t.Errorf("overflow without a conflict is marked:\n%s", got)
	}
}
