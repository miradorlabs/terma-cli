package cli

import (
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/ui/prompt"
)

type recordingSpinner struct {
	mu     sync.Mutex
	events *[]string
	active bool
}

func (s *recordingSpinner) Start(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active {
		*s.events = append(*s.events, "spinner:update:"+text)
	} else {
		s.active = true
		*s.events = append(*s.events, "spinner:start:"+text)
	}
}

func (s *recordingSpinner) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.active {
		return
	}
	s.active = false
	*s.events = append(*s.events, "spinner:stop")
}

func policyAt(updated string, repos ...string) string {
	quoted := make([]string, len(repos))
	for i, r := range repos {
		quoted[i] = fmt.Sprintf("%q", r)
	}
	return fmt.Sprintf(`{"policy":{"version":"2.0","terma":{"per_repository":{"repositories":[%s]},"git_hooks":true,"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":1,"updated_at":%q}`,
		strings.Join(quoted, ","), updated)
}

const defaultGlobalBody = `{"is_default":true,"policy":{"version":"1.1","terma":{"capture":{"exclude_prompts":false,"exclude_tool_content":false},"git_hooks":true,"global":{}}},"revision":2,"updated_at":"2026-11-01T00:00:00Z"}`

func defaultProject() project {
	return project{ID: teamsPersonalTeam, Name: "Default", OrganizationID: orgA().ID, IsDefault: true}
}

func workspace(extra ...project) map[string][]project {
	in := append(projectsIn(orgA().ID), project{ID: betaCore, Name: "Beta Core", OrganizationID: orgA().ID})
	for _, p := range extra {
		if !slices.ContainsFunc(in, func(have project) bool { return have.ID == p.ID }) {
			in = append(in, p)
		}
	}
	return map[string][]project{orgA().ID: in}
}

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

func enrolledTeams(t *testing.T) []string {
	t.Helper()
	st, found, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || !found {
		t.Fatalf("routing.Load = %v, found=%v", err, found)
	}
	var ids []string
	for _, tm := range st.Teams {
		ids = append(ids, tm.TeamID)
	}
	return ids
}

func TestSetupOrderSpinnerAndTeamPicker(t *testing.T) {
	gateway := newFakeAuth(t)
	gateway.projects = workspace()
	acmeWeb, acmeAPI, betaTeam := projectsIn(orgA().ID)[0].ID, projectsIn(orgA().ID)[1].ID, betaCore
	gateway.policyBodies = map[string]string{
		acmeWeb:  policyAt("2026-11-01T00:00:00Z", "github.com/acme/web"),
		acmeAPI:  policyAt("2026-10-01T00:00:00Z", "github.com/shared/web"),
		betaTeam: policyAt("2026-11-01T00:00:00Z", "github.com/beta/core"),
	}
	setupMachine(t, gateway)

	var mu sync.Mutex
	var events []string
	prevSpin, prevAsk, prevForm, prevPick := testApp.newSpinner, testApp.canAsk, testApp.runForm, testApp.pickOne
	t.Cleanup(func() {
		testApp.newSpinner, testApp.canAsk, testApp.runForm, testApp.pickOne = prevSpin, prevAsk, prevForm, prevPick
	})
	testApp.newSpinner = func(io.Writer) progressSpinner { return &recordingSpinner{events: &events} }
	testApp.canAsk = func() bool { return true }
	testApp.pickOne = func(*cobra.Command, string, []pickRow, func(string) (int, error)) (int, error) {
		t.Fatal("setup must not open a one-of picker")
		return 0, nil
	}
	testApp.runForm = func(form *prompt.Form) ([]prompt.Item, error) {
		mu.Lock()
		events = append(events, "form:"+form.Title)
		mu.Unlock()
		items := slices.Clone(form.Items)
		for i := range items {
			items[i].Selected = items[i].Label == "Acme Web" || items[i].Label == "Beta Core" || strings.Contains(items[i].Label, "Codex")
		}
		return items, nil
	}

	out, err := runTerma(t, "setup")
	if err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	want := []string{
		"spinner:start:Fetching projects…",
		"spinner:stop",
		"form:" + teamPickerTitle,
		"form:Which coding agents do you use?",
		"spinner:start:Applying project policies…",
		"spinner:update:Starting the relay…",
		"spinner:update:Writing agent hooks…",
		"spinner:update:Checking in…",
		"spinner:stop",
	}
	if !slices.Equal(events, want) {
		t.Fatalf("events = %v\nwant   = %v", events, want)
	}
	if got := enrolledTeams(t); !slices.Equal(got, []string{acmeWeb, betaTeam, teamsPersonalTeam}) {
		t.Fatalf("enrolled %v, want Acme Web and Beta Core, with the default kept", got)
	}
	if strings.Contains(out, "Conflict") || strings.Contains(out, "Routing order") {
		t.Errorf("unexpected conflict for disjoint policies:\n%s", out)
	}

	events = nil
	if out, err := runTerma(t, "setup", "--verbose", "--harness", "codex"); err != nil {
		t.Fatalf("setup --verbose: %v\n%s", err, out)
	}
	if slices.ContainsFunc(events, func(e string) bool { return strings.Contains(e, "Applying project policies") }) {
		t.Fatalf("--verbose ran the progress spinner: %v", events)
	}
}

func TestSetupPersonalOnlyAsksNoTeams(t *testing.T) {
	gateway := newFakeAuth(t)
	gateway.projects = map[string][]project{orgA().ID: {defaultProject()}}
	gateway.policyBodies = map[string]string{teamsPersonalTeam: defaultGlobalBody}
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
	if got := enrolledTeams(t); !slices.Equal(got, []string{teamsPersonalTeam}) {
		t.Fatalf("enrolled %v, want the default project alone", got)
	}
	if st := loadState(t); !st.Teams[0].Personal || !st.Teams[0].Policy.Global() {
		t.Fatalf("the default project is not Personal with its global policy: %+v", st.Teams[0])
	}
}

func TestSetupCancelAtTeamPickerCommitsNothing(t *testing.T) {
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

func TestSetupReportsPolicyConflicts(t *testing.T) {
	gateway := newFakeAuth(t)
	gateway.projects = workspace()
	acmeWeb, acmeAPI, betaTeam := projectsIn(orgA().ID)[0].ID, projectsIn(orgA().ID)[1].ID, betaCore
	gateway.policyBodies = map[string]string{
		acmeWeb:  policyAt("2026-11-01T00:00:00Z", "github.com/shared/*"),
		acmeAPI:  policyAt("2026-10-01T00:00:00Z", "github.com/shared/web"),
		betaTeam: policyAt("2026-11-10T00:00:00Z", "github.com/shared/api", "github.com/beta/core"),
	}
	setupMachine(t, gateway)

	out, err := runTerma(t, "setup", "--harness", "codex", "--yes")
	if err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	for _, want := range []string{
		"! Conflict 'Acme Web', 'Acme API' and 'Beta Core' list the same repositories.",
		doctorStep,
	} {
		if !strings.Contains(flat(out), want) {
			t.Errorf("setup output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Routing order") {
		t.Errorf("setup printed the routing order:\n%s", out)
	}
	st, _, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil {
		t.Fatal(err)
	}
	d := routing.NewRouter(st).Route(routing.Location{Kind: routing.Repository, Repository: "github.com/shared/api"}, time.Now())
	if tm, _ := st.Team(d.EnrollmentID); d.Outcome != routing.Send || tm.TeamID != betaTeam {
		t.Fatalf("shared/api routed to %+v, want Beta Core", d)
	}
	d = routing.NewRouter(st).Route(routing.Location{Kind: routing.Repository, Repository: "github.com/shared/web"}, time.Now())
	if tm, _ := st.Team(d.EnrollmentID); d.Outcome != routing.Send || tm.TeamID != acmeWeb {
		t.Fatalf("shared/web routed to %+v, want Acme Web", d)
	}
}

func TestSetupRerunSummaryKeepsATeamWhosePolicyFailed(t *testing.T) {
	gateway := newFakeAuth(t)
	gateway.projects = workspace()
	acmeWeb, betaTeam := projectsIn(orgA().ID)[0].ID, betaCore
	gateway.policyBodies = map[string]string{
		acmeWeb:  policyAt("2026-11-01T00:00:00Z", "github.com/acme/web"),
		betaTeam: policyAt("2026-11-10T00:00:00Z", "github.com/beta/core"),
	}
	setupMachine(t, gateway)
	if out, err := runTerma(t, "setup", "--harness", "codex", "--yes"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	gateway.forbiddenTeams = map[string]bool{betaTeam: true}
	out, err := runTerma(t, "setup", "--harness", "codex", "--yes")
	if err != nil {
		t.Fatalf("re-run: %v\n%s", err, out)
	}
	if !slices.Contains(enrolledTeams(t), betaTeam) {
		t.Fatalf("re-run dropped Beta Core: %v", enrolledTeams(t))
	}
	if got := flat(out); !strings.Contains(got, "Beta Core: policy could not be read") || !regexp.MustCompile(`Sending to [^!]*Beta Core`).MatchString(got) {
		t.Fatalf("re-run summary leaves out Beta Core:\n%s", out)
	}
}

func TestSetupRerunKeepsTeamChoices(t *testing.T) {
	gateway := newFakeAuth(t)
	gateway.projects = workspace(defaultProject())
	acmeWeb, betaTeam := projectsIn(orgA().ID)[0].ID, betaCore
	gateway.policyBodies = map[string]string{teamsPersonalTeam: defaultGlobalBody}
	setupMachine(t, gateway)
	prevAsk, prevForm := testApp.canAsk, testApp.runForm
	t.Cleanup(func() { testApp.canAsk, testApp.runForm = prevAsk, prevForm })
	testApp.canAsk = func() bool { return true }
	testApp.runForm = func(form *prompt.Form) ([]prompt.Item, error) {
		items := slices.Clone(form.Items)
		for i := range items {
			items[i].Selected = items[i].Label == "Default"
		}
		return items, nil
	}
	if out, err := runTerma(t, "setup", "--harness", "codex"); err != nil {
		t.Fatalf("setup unticking every other project: %v\n%s", err, out)
	}
	if got := enrolledTeams(t); !slices.Equal(got, []string{teamsPersonalTeam}) {
		t.Fatalf("enrolled %v, want personal alone", got)
	}
	if out, err := runTerma(t, "setup", "--harness", "codex", "--yes"); err != nil {
		t.Fatalf("setup --yes: %v\n%s", err, out)
	}
	if got := enrolledTeams(t); !slices.Equal(got, []string{teamsPersonalTeam}) {
		t.Fatalf("--yes enrolled %v, want personal alone still", got)
	}
	if out, err := runTerma(t, "setup", "--harness", "codex", "--yes", "--project", betaTeam); err != nil {
		t.Fatalf("setup --project: %v\n%s", err, out)
	}
	if got := enrolledTeams(t); !slices.Contains(got, betaTeam) || slices.Contains(got, acmeWeb) {
		t.Fatalf("--project enrolled %v, want Beta Core added and Acme Web still unticked", got)
	}
}

func TestSetupPickerKeepsTheDefaultProjectSelected(t *testing.T) {
	gateway := newFakeAuth(t)
	gateway.projects = map[string][]project{orgA().ID: {projectsIn(orgA().ID)[0], defaultProject()}}
	acmeWeb := projectsIn(orgA().ID)[0].ID
	gateway.policyBodies = map[string]string{teamsPersonalTeam: defaultGlobalBody}
	setupMachine(t, gateway)
	prevAsk, prevForm := testApp.canAsk, testApp.runForm
	t.Cleanup(func() { testApp.canAsk, testApp.runForm = prevAsk, prevForm })
	testApp.canAsk = func() bool { return true }
	var offered []prompt.Item
	testApp.runForm = func(form *prompt.Form) ([]prompt.Item, error) {
		items := slices.Clone(form.Items)
		if form.Title == teamPickerTitle {
			offered = slices.Clone(form.Items)
			for i := range items {
				items[i].Selected = items[i].Label != "Default"
			}
		}
		return items, nil
	}
	if out, err := runTerma(t, "setup", "--harness", "codex"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	if !slices.ContainsFunc(offered, func(it prompt.Item) bool { return it.Label == "Default" && it.Selected && it.Disabled }) {
		t.Fatalf("first setup offered %+v, want the default project ticked and fixed", offered)
	}
	if got := enrolledTeams(t); !slices.Equal(got, []string{acmeWeb, teamsPersonalTeam}) {
		t.Fatalf("enrolled %v, want Acme Web and the default, which cannot be unticked", got)
	}
	testApp.runForm = func(form *prompt.Form) ([]prompt.Item, error) {
		if form.Title == teamPickerTitle {
			offered = slices.Clone(form.Items)
		}
		return form.Items, nil
	}
	if out, err := runTerma(t, "setup", "--harness", "codex"); err != nil {
		t.Fatalf("re-run: %v\n%s", err, out)
	}
	if !slices.ContainsFunc(offered, func(it prompt.Item) bool { return it.Label == "Default" && it.Selected && it.Disabled }) {
		t.Fatalf("re-run offered %+v, want the default project ticked and fixed", offered)
	}
	if got := enrolledTeams(t); !slices.Equal(got, []string{acmeWeb, teamsPersonalTeam}) {
		t.Fatalf("re-run enrolled %v, want Acme Web and the default", got)
	}
}

func TestSetupSummaryNamesTheDefaultProjectAndListsNoRepositories(t *testing.T) {
	team := func(org, id string, personal bool, pol config.Policy) routing.Team {
		return routing.Team{OrganizationID: org, TeamID: id, Personal: personal, Policy: pol}
	}
	repos := config.Policy{Mode: config.ModeRepo, Repositories: []string{"github.com/acme/web"}, TeamID: "w", FetchedAt: time.Now()}
	global := config.Policy{Mode: config.ModeGlobal, TeamID: "p", FetchedAt: time.Now()}
	var b strings.Builder
	u := newSetupUI(&b, false)
	names := teamNames{Teams: map[string]string{"w": "Acme Web", "p": "Default"}}
	u.teamsConfigured(routing.State{Teams: []routing.Team{team("a", "w", false, repos), team("a", "p", true, global)}}, names)
	u.printLines()
	out := b.String()
	if !strings.Contains(flat(out), "Sending to Acme Web, Default") || strings.Contains(out, "›") || strings.Contains(out, "Collects") || strings.Contains(out, "github.com") {
		t.Fatalf("summary:\n%s", out)
	}
}
