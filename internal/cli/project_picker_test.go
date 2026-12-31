package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/routing"
)

func TestSendingToGroupsProjectsByOrganization(t *testing.T) {
	t.Parallel()
	got := sendingTo([]orgProject{
		{org: "Mirador Dev", project: "Engineering"},
		{personal: true, org: "Someone's Personal", project: "Default"},
		{org: "Terma Demo", project: "Demo"},
		{org: "Mirador Dev", project: "Platform"},
	})
	want := "Mirador Dev › Engineering, Platform\nTerma Demo › Demo\nyour user profile"
	if got != want {
		t.Errorf("sendingTo = %q, want %q", got, want)
	}
	if got := sendingTo([]orgProject{{personal: true}}); got != "your user profile" {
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
