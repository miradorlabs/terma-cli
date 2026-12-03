package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/ui/prompt"
)

func TestSetupProjectPickerDescriptionsAndPersonal(t *testing.T) {
	gateway := newFakeAuth(t)
	gateway.orgs = []organization{orgA(), orgPersonal()}
	gateway.projects = map[string][]project{
		orgA().ID: {
			{ID: projectsAcmeWeb, Name: "Acme Web", Description: "The web\n  front end", OrganizationID: orgA().ID},
			{ID: acmeAPI, Name: "Acme API", OrganizationID: orgA().ID},
		},
		projectsPersonalOrg: {{ID: projectsPersonalProject, Name: "Default", OrganizationID: projectsPersonalOrg}},
	}
	gateway.policyBodies = map[string]string{
		projectsAcmeWeb:         policyBody("github.com/acme/web"),
		acmeAPI:                 policyBody("github.com/acme/api"),
		projectsPersonalProject: globalBody,
	}
	setupMachine(t, gateway)

	prevAsk, prevForm := testApp.canAsk, testApp.runForm
	t.Cleanup(func() { testApp.canAsk, testApp.runForm = prevAsk, prevForm })
	testApp.canAsk = func() bool { return true }
	var projects []prompt.Item
	testApp.runForm = func(form *prompt.Form) ([]prompt.Item, error) {
		if form.Title == projectPickerTitle {
			projects = form.Items
		}
		return form.Items, nil
	}
	if out, err := runTerma(t, "setup"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	want := []prompt.Item{
		{Label: "Personal", Detail: personalDetail, Kind: prompt.Check, Selected: true, Heading: personalHeading},
		{Label: "Acme Web", Detail: "The web front end", Kind: prompt.Check, Selected: true, Heading: orgA().Name},
		{Label: "Acme API", Kind: prompt.Check, Selected: true},
	}
	if len(projects) != len(want) {
		t.Fatalf("project picker items = %+v, want %+v", projects, want)
	}
	for i := range want {
		if projects[i] != want[i] {
			t.Errorf("item %d = %+v, want %+v", i, projects[i], want[i])
		}
	}
}

func TestProjectsFormDescriptionsAndPersonal(t *testing.T) {
	v := projectsView{Organizations: []orgRow{
		{ID: "o1", Name: "Acme", Projects: []projectRow{
			{ID: "t1", Name: "Acme Web", Description: "The web front end", Collects: "github.com/acme/web", Selected: true},
			{ID: "t2", Name: "Acme API", Collects: "github.com/acme/api", Selected: true, State: routing.Suspended},
			{ID: "t3", Name: "Acme Docs", Collects: "github.com/acme/docs"},
		}},
		{ID: "p1", Name: "Someone's Personal", Type: "personal", Projects: []projectRow{{ID: "pt", Name: "Default", Collects: personalCollects, Selected: true}}},
	}}
	form, slots := projectsForm(v)
	if len(form.Items) != 4 {
		t.Fatalf("items = %+v", form.Items)
	}
	if got := form.Items[0]; got.Label != "Personal" || got.Heading != personalHeading || got.Detail != personalDetail || slots[0] != (checklistSlot{1, 0}) {
		t.Errorf("personal item = %+v at slot %+v, want it first", got, slots[0])
	}
	form.Items, slots = form.Items[1:], slots[1:]
	if got := form.Items[0]; got.Detail != "The web front end" || got.Heading != "Acme" {
		t.Errorf("described project = %+v", got)
	}
	if got := form.Items[1].Detail; !strings.HasPrefix(got, "— suspended") || strings.Contains(got, "acme/api") {
		t.Errorf("suspended project detail = %q, want its state note alone", got)
	}
	if got := form.Items[2].Detail; got != "" {
		t.Errorf("undescribed project detail = %q, want none", got)
	}
	if slots[0] != (checklistSlot{0, 0}) {
		t.Errorf("first organization project at slot %+v", slots[0])
	}

	v.Changes = []string{"ticked Acme Web"}
	v.state = routing.State{Projects: []routing.Project{{ProjectID: "t1", OrganizationID: "o1"}, {ProjectID: "pt", OrganizationID: "p1", Personal: true}}}
	var out bytes.Buffer
	renderProjects(&out, v)
	if text := flat(out.String()); !strings.HasPrefix(text, "! Changes applied. Some projects need you. ✓ Sending to Acme › Acme Web You › Personal") || strings.Contains(text, "Default") || strings.Contains(text, "conflict") {
		t.Errorf("projects text is not the short summary:\n%s", out.String())
	}
}

func TestSendingToGroupsProjectsByOrganization(t *testing.T) {
	t.Parallel()
	got := sendingTo([]orgProject{
		{org: "Mirador Dev", project: "Engineering"},
		{personal: true, org: "Someone's Personal", project: "Default"},
		{org: "Terma Demo", project: "Demo"},
		{org: "Mirador Dev", project: "Platform"},
	})
	want := "Mirador Dev › Engineering, Platform\nTerma Demo › Demo\nYou › Personal"
	if got != want {
		t.Errorf("sendingTo = %q, want %q", got, want)
	}
	if got := sendingTo([]orgProject{{personal: true}}); got != "You › Personal" {
		t.Errorf("personal only = %q", got)
	}
}

func TestRenderProjectsLeavesOutRefusedProjects(t *testing.T) {
	t.Parallel()
	v := projectsView{Organizations: []orgRow{{ID: "o1", Name: "Acme", Projects: []projectRow{{ID: "t1", Name: "Web"}}}}}
	v.state = routing.State{Projects: []routing.Project{{ProjectID: "t1", OrganizationID: "o1", Refusals: 2}}}
	var out bytes.Buffer
	renderProjects(&out, v)
	if text := flat(out.String()); !strings.HasPrefix(text, "! Nothing is sent from this machine.") || !strings.Contains(text, "Sending to Nowhere.") || strings.Contains(text, "Acme › Web") {
		t.Errorf("refused project listed as a destination:\n%s", out.String())
	}
}
