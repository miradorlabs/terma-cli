package cli

import (
	"slices"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/ui/prompt"
)

func setupMachine(t *testing.T, gateway *fakeAuth) {
	t.Helper()
	authSandbox(t, gateway)
	sandboxMachine(t)
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("TERMA_POLICY_STUB", "")
	if err := saveSignIn(testApp.dir, storedSession(gateway)); err != nil {
		t.Fatal(err)
	}
}

func enrolledProjects(t *testing.T) []string {
	t.Helper()
	st, found, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || !found {
		t.Fatalf("routing.Load = %v, found=%v", err, found)
	}
	var ids []string
	for _, tm := range st.Projects {
		ids = append(ids, tm.ProjectID)
	}
	return ids
}

func TestSetupPersonalOnlyAsksNoProjects(t *testing.T) {
	gateway := newFakeAuth(t)
	gateway.orgs = []organization{orgPersonal()}
	gateway.projects = map[string][]project{projectsPersonalOrg: {{ID: projectsPersonalProject, Name: "Personal", OrganizationID: projectsPersonalOrg, IsDefault: true}}}
	gateway.policyBodies = map[string]string{projectsPersonalProject: globalBody}
	setupMachine(t, gateway)

	prevAsk, prevForm := testApp.canAsk, testApp.runForm
	t.Cleanup(func() { testApp.canAsk, testApp.runForm = prevAsk, prevForm })
	testApp.canAsk = func() bool { return true }
	var titles []string
	testApp.runForm = func(form *prompt.Form) ([]prompt.Item, error) {
		titles = append(titles, form.Title)
		return form.Items, nil
	}
	out, err := runTerma(t, "setup")
	if err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	if len(titles) != 1 || !strings.HasPrefix(titles[0], "Which coding agents") {
		t.Fatalf("forms = %v, want only the agent picker", titles)
	}
	if got := enrolledProjects(t); !slices.Equal(got, []string{projectsPersonalProject}) {
		t.Fatalf("enrolled %v, want personal alone", got)
	}
}

func TestSetupCancelAtProjectPickerCommitsNothing(t *testing.T) {
	gateway := newFakeAuth(t)
	setupMachine(t, gateway)
	prevAsk, prevForm := testApp.canAsk, testApp.runForm
	t.Cleanup(func() { testApp.canAsk, testApp.runForm = prevAsk, prevForm })
	testApp.canAsk = func() bool { return true }
	testApp.runForm = func(*prompt.Form) ([]prompt.Item, error) { return nil, prompt.ErrCancelled }

	out, err := runTerma(t, "setup")
	if err != nil {
		t.Fatalf("cancelled setup returned error: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Cancelled. Nothing was recorded.") {
		t.Fatalf("unexpected cancellation output:\n%s", out)
	}
	if _, found, err := routing.Load(testApp.stateDir, config.DefaultProfile); err != nil || found {
		t.Fatalf("routing state written after cancelling (found=%v, err=%v)", found, err)
	}
}
