package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/ui/prompt"
)

func TestSetupTeamPickerDescriptionsAndDefault(t *testing.T) {
	gateway := newFakeAuth(t)
	gateway.projects = map[string][]project{
		orgA().ID: {
			{ID: teamsAcmeWeb, Name: "Acme Web", Description: "The web\n  front end", OrganizationID: orgA().ID},
			{ID: acmeAPI, Name: "Acme API", OrganizationID: orgA().ID},
			{ID: teamsPersonalTeam, Name: "Default", OrganizationID: orgA().ID, IsDefault: true},
		},
	}
	gateway.policyBodies = map[string]string{
		teamsAcmeWeb:      policyBody("github.com/acme/web"),
		acmeAPI:           policyBody("github.com/acme/api"),
		teamsPersonalTeam: globalBody,
	}
	setupMachine(t, gateway)

	prevAsk, prevForm := testApp.canAsk, testApp.runForm
	t.Cleanup(func() { testApp.canAsk, testApp.runForm = prevAsk, prevForm })
	testApp.canAsk = func() bool { return true }
	var teams []prompt.Item
	testApp.runForm = func(form *prompt.Form) ([]prompt.Item, error) {
		if form.Title == teamPickerTitle {
			teams = form.Items
		}
		return form.Items, nil
	}
	if out, err := runTerma(t, "setup"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	want := []prompt.Item{
		{Label: "Default", Detail: defaultDetail, Kind: prompt.Check, Selected: true, Disabled: true, Reason: defaultAlwaysOn},
		{Label: "Acme Web", Detail: "The web front end", Kind: prompt.Check, Selected: true},
		{Label: "Acme API", Kind: prompt.Check, Selected: true},
	}
	if len(teams) != len(want) {
		t.Fatalf("project picker items = %+v, want %+v", teams, want)
	}
	for i := range want {
		if teams[i] != want[i] {
			t.Errorf("item %d = %+v, want %+v", i, teams[i], want[i])
		}
	}
	st := loadState(t)
	if n := len(st.Teams); n != 3 || !st.Teams[n-1].Personal || st.Teams[n-1].TeamID != teamsPersonalTeam {
		t.Fatalf("routing state = %+v, want three projects with the default last", st.Teams)
	}
}

func TestTeamsFormDescriptionsAndDefault(t *testing.T) {
	v := teamsView{Projects: []teamRow{
		{ID: "pt", Name: "Default", Default: true, Collects: personalCollects, Selected: true},
		{ID: "t1", Name: "Acme Web", Description: "The web front end", Collects: "github.com/acme/web", Selected: true},
		{ID: "t2", Name: "Acme API", Collects: "github.com/acme/api", Selected: true, State: routing.Suspended},
		{ID: "t3", Name: "Acme Docs", Collects: "github.com/acme/docs"},
	}}
	form, slots := teamsForm(v)
	if len(form.Items) != 4 {
		t.Fatalf("items = %+v", form.Items)
	}
	if got := form.Items[0]; got.Label != "Default" || got.Heading != "" || got.Detail != defaultDetail || slots[0] != 0 {
		t.Errorf("default item = %+v at slot %+v, want it first", got, slots[0])
	}
	if got := form.Items[1]; got.Detail != "The web front end" || got.Heading != "" {
		t.Errorf("described project = %+v", got)
	}
	if got := form.Items[2].Detail; !strings.HasPrefix(got, "— suspended") || strings.Contains(got, "acme/api") {
		t.Errorf("suspended project detail = %q, want its state note alone", got)
	}
	if got := form.Items[3].Detail; got != "" {
		t.Errorf("undescribed project detail = %q, want none", got)
	}

	v.Changes = []string{"ticked Acme Web"}
	v.state = routing.State{Teams: []routing.Team{{TeamID: "t1", OrganizationID: "o1"}, {TeamID: "pt", OrganizationID: "o1", Personal: true}}}
	var out bytes.Buffer
	renderTeams(&out, v)
	if text := flat(out.String()); !strings.HasPrefix(text, "! Changes applied. Some projects need you. ✓ Sending to Acme Web, Default") || strings.Contains(text, "›") || strings.Contains(text, "conflict") {
		t.Errorf("projects text is not the short summary:\n%s", out.String())
	}
}

func TestRenderTeamsLeavesOutRefusedTeams(t *testing.T) {
	t.Parallel()
	v := teamsView{Projects: []teamRow{{ID: "t1", Name: "Web"}}}
	v.state = routing.State{Teams: []routing.Team{{TeamID: "t1", OrganizationID: "o1", Refusals: 2}}}
	var out bytes.Buffer
	renderTeams(&out, v)
	if text := flat(out.String()); !strings.HasPrefix(text, "! Nothing is sent from this machine.") || !strings.Contains(text, "Sending to Nowhere.") || strings.Contains(text, "✓ Sending to Web") {
		t.Errorf("refused project listed as a destination:\n%s", out.String())
	}
}
