package cli

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

type consentRace struct {
	gateway *fakeAuth
	initial routing.State
	target  routing.Project
	second  routing.Project
}

func newConsentRace(t *testing.T) consentRace {
	t.Helper()
	gateway := grantSandbox(t)
	t.Setenv("TERMA_POLICY_STUB", "")
	projectA := projectsIn(orgA().ID)[0].ID
	projectB := projectsIn(orgB().ID)[0].ID
	gateway.policyBodies = map[string]string{
		projectA: `{"policy":{"version":"1.1","terma":{"per_repository":{"repositories":["github.com/acme/app"]},"git_hooks":false,"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":1,"updated_at":"2026-11-01T00:00:00Z"}`,
	}
	gateway.grant("consent-init", deskUser)
	if out, stderr, err := desktopSetup(t, identityLine(deskUser, orgA().ID)+`{"code":"consent-init"}`+"\n", orgA().ID, projectA); err != nil {
		t.Fatalf("initial setup: %v\n%s%s", err, out, stderr)
	}
	initial, found, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || !found || len(initial.Projects) != 1 {
		t.Fatalf("initial routing.Load: found=%v err=%v state=%+v", found, err, initial)
	}
	return consentRace{
		gateway: gateway,
		initial: initial,
		target:  initial.Projects[0],
		second: routing.Project{
			OrganizationID: orgB().ID,
			AuthURL:        gateway.srv.URL,
			ProjectID:      projectB,
			Policy: config.Policy{
				Mode: config.ModeRepo, Repositories: []string{"github.com/beta/web"},
				ProjectID: projectB, OrganizationID: orgB().ID, AuthURL: gateway.srv.URL,
				Revision: 1, FetchedAt: time.Now(),
			},
		},
	}
}

func (r consentRace) selectSecond(profile string, expect routing.Expect) error {
	_, err := routing.Update(testApp.stateDir, profile, expect, func(s *routing.State) error {
		_, err := s.Select(r.second)
		return err
	})
	return err
}

func (r consentRace) deselectTarget(profile string, expect routing.Expect) error {
	_, err := routing.Update(testApp.stateDir, profile, expect, func(s *routing.State) error {
		if !s.Deselect(r.target.EnrollmentID) {
			return errors.New("target enrollment missing")
		}
		return nil
	})
	return err
}

func (r consentRace) refreshTarget(profile string, rev int64) error {
	cur, _, err := routing.Load(testApp.stateDir, profile)
	if err != nil {
		return err
	}
	_, err = routing.Update(testApp.stateDir, profile, routing.Expect{Account: cur.Account}, func(s *routing.State) error {
		pol := r.target.Policy
		pol.Revision = rev
		pol.FetchedAt = time.Now()
		var epoch int64
		for _, p := range s.Projects {
			if p.EnrollmentID == r.target.EnrollmentID {
				epoch = p.Epoch
			}
		}
		_, err := s.ApplyRefresh(routing.Refresh{
			EnrollmentID: r.target.EnrollmentID,
			Epoch:        epoch,
			Policy:       &pol,
			At:           time.Now(),
		})
		return err
	})
	return err
}

func projectIDs(st routing.State) []string {
	ids := make([]string, 0, len(st.Projects))
	for _, p := range st.Projects {
		ids = append(ids, p.ProjectID)
	}
	return ids
}

func (r consentRace) setupDuringPolicyFetch(t *testing.T, peer func() error) (after routing.State, setupErr error) {
	t.Helper()
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	r.gateway.onPolicy = func(_ http.ResponseWriter, _ *http.Request) bool {
		once.Do(func() {
			close(entered)
			<-release
		})
		return false
	}
	app2 := cloneTestApp()
	done := make(chan error, 1)
	go func() {
		_, _, err := runDesktopSetupApp(app2, identityLine(deskUser, orgA().ID), orgA().ID, r.target.ProjectID)
		done <- err
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("setup ended before it fetched the policy: %v", err)
	}
	peerErr := peer()
	close(release)
	setupErr = <-done
	if peerErr != nil {
		t.Fatalf("concurrent writer during setup's policy fetch: %v", peerErr)
	}
	after, found, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || !found {
		t.Fatalf("routing.Load after setup: found=%v err=%v", found, err)
	}
	return after, setupErr
}

func TestSetupDoesNotUndoAConcurrentSelect(t *testing.T) {
	r := newConsentRace(t)
	after, setupErr := r.setupDuringPolicyFetch(t, func() error {
		return r.selectSecond(config.DefaultProfile, r.initial.ExpectConsent())
	})
	if !slices.Contains(projectIDs(after), r.second.ProjectID) {
		t.Fatalf("setup dropped a project selected while it fetched the policy: setup err=%v, projects=%v", setupErr, projectIDs(after))
	}
	if !errors.Is(setupErr, routing.ErrStaleGeneration) {
		t.Fatalf("setup after a concurrent select = %v, want ErrStaleGeneration", setupErr)
	}
}

func TestSetupDoesNotUndoAConcurrentDeselect(t *testing.T) {
	r := newConsentRace(t)
	after, setupErr := r.setupDuringPolicyFetch(t, func() error {
		return r.deselectTarget(config.DefaultProfile, r.initial.ExpectConsent())
	})
	if len(after.Projects) != 0 {
		t.Fatalf("setup re-selected a project deselected while it fetched the policy: setup err=%v, projects=%v", setupErr, projectIDs(after))
	}
	if !errors.Is(setupErr, routing.ErrStaleGeneration) {
		t.Fatalf("setup after a concurrent deselect = %v, want ErrStaleGeneration", setupErr)
	}
}

func TestSetupSucceedsAcrossAConcurrentDaemonRefresh(t *testing.T) {
	r := newConsentRace(t)
	after, setupErr := r.setupDuringPolicyFetch(t, func() error {
		return r.refreshTarget(config.DefaultProfile, 2)
	})
	if setupErr != nil {
		t.Fatalf("setup after a daemon refresh: %v", setupErr)
	}
	if after.StateID != r.initial.StateID || after.ConsentGeneration != r.initial.ConsentGeneration || len(after.Projects) != 1 {
		t.Fatalf("setup across a daemon refresh: state %s consent %d projects %v, want state %s consent %d and one project",
			after.StateID, after.ConsentGeneration, projectIDs(after), r.initial.StateID, r.initial.ConsentGeneration)
	}
	if rev := after.Projects[0].Policy.Revision; rev != 2 {
		t.Fatalf("setup overwrote the refreshed policy: revision %d, want 2", rev)
	}
}

func TestSetupSucceedsAcrossADaemonRefreshOfAMultiProjectState(t *testing.T) {
	r := newConsentRace(t)
	if err := r.selectSecond(config.DefaultProfile, r.initial.ExpectConsent()); err != nil {
		t.Fatal(err)
	}
	two, _, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || len(two.Projects) != 2 {
		t.Fatalf("two-project state: %v %+v", err, two)
	}
	after, setupErr := r.setupDuringPolicyFetch(t, func() error {
		return r.refreshTarget(config.DefaultProfile, 1)
	})
	if setupErr != nil {
		t.Fatalf("setup after a daemon refresh of a two-project state: %v", setupErr)
	}
	if got := projectIDs(after); len(got) != 1 || got[0] != r.target.ProjectID {
		t.Fatalf("setup left projects %v, want only %s", got, r.target.ProjectID)
	}
}

func TestSetupCommitNeverLosesARacingConsentChange(t *testing.T) {
	r := newConsentRace(t)
	for i := range 40 {
		profile := fmt.Sprintf("race%d", i)
		if _, err := routing.Create(testApp.stateDir, profile, r.initial.Account, func(s *routing.State) error {
			_, err := s.Select(r.target)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		app := cloneTestApp()
		baseline := app.loadSetupBaseline(profile, r.initial.Account)
		if baseline.expectPrev == nil {
			t.Fatalf("no baseline for %s", profile)
		}
		var setupErr, peerErr error
		var wg sync.WaitGroup
		wg.Go(func() {
			peerErr = r.selectSecond(profile, baseline.state.ExpectConsent())
		})
		wg.Go(func() {
			_, _, setupErr = app.commitRoutingStateLocked(profile, r.initial.Account, baseline, r.target)
		})
		wg.Wait()
		after, _, err := routing.Load(testApp.stateDir, profile)
		if err != nil {
			t.Fatal(err)
		}
		if setupErr != nil && !errors.Is(setupErr, routing.ErrStaleGeneration) {
			t.Fatalf("%s: setup = %v", profile, setupErr)
		}
		if peerErr != nil && !errors.Is(peerErr, routing.ErrStaleGeneration) {
			t.Fatalf("%s: peer select = %v", profile, peerErr)
		}
		if peerErr == nil && !slices.Contains(projectIDs(after), r.second.ProjectID) {
			t.Fatalf("%s: setup (err=%v) overwrote a select that committed after its baseline: projects=%v", profile, setupErr, projectIDs(after))
		}
	}
}

func TestSetupCommitFromTwoProjectsNeverLosesARacingDeselect(t *testing.T) {
	r := newConsentRace(t)
	for i := range 40 {
		profile := fmt.Sprintf("pair%d", i)
		if _, err := routing.Create(testApp.stateDir, profile, r.initial.Account, func(s *routing.State) error {
			if _, err := s.Select(r.second); err != nil {
				return err
			}
			_, err := s.Select(r.target)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		app := cloneTestApp()
		baseline := app.loadSetupBaseline(profile, r.initial.Account)
		if len(baseline.state.Projects) != 2 {
			t.Fatalf("%s: baseline projects %v, want 2", profile, projectIDs(baseline.state))
		}
		var setupErr, peerErr error
		var wg sync.WaitGroup
		wg.Go(func() {
			_, peerErr = routing.Update(testApp.stateDir, profile, baseline.state.ExpectConsent(), func(s *routing.State) error {
				for _, p := range s.Projects {
					if p.ProjectID == r.target.ProjectID {
						s.Deselect(p.EnrollmentID)
					}
				}
				return nil
			})
		})
		wg.Go(func() {
			_, _, setupErr = app.commitRoutingStateLocked(profile, r.initial.Account, baseline, r.target)
		})
		wg.Wait()
		after, _, err := routing.Load(testApp.stateDir, profile)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range []error{setupErr, peerErr} {
			if e != nil && !errors.Is(e, routing.ErrStaleGeneration) {
				t.Fatalf("%s: setup = %v, peer deselect = %v", profile, setupErr, peerErr)
			}
		}
		if (setupErr == nil) == (peerErr == nil) {
			t.Fatalf("%s: setup = %v and peer deselect = %v, want exactly one to commit", profile, setupErr, peerErr)
		}
		want := []string{r.target.ProjectID}
		if peerErr == nil {
			want = []string{r.second.ProjectID}
		}
		if got := projectIDs(after); !slices.Equal(got, want) {
			t.Fatalf("%s: setup = %v, peer deselect = %v, projects %v, want %v", profile, setupErr, peerErr, got, want)
		}
	}
}

func TestSetupBaselineCheckRejectsAConsentChangeButNotARefresh(t *testing.T) {
	r := newConsentRace(t)
	app := cloneTestApp()
	baseline := app.loadSetupBaseline(config.DefaultProfile, r.initial.Account)
	if err := r.refreshTarget(config.DefaultProfile, 2); err != nil {
		t.Fatal(err)
	}
	if err := app.checkSetupBaseline(config.DefaultProfile, r.initial.Account, baseline); err != nil {
		t.Fatalf("baseline check after a daemon refresh = %v, want nil", err)
	}
	cur, _, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.selectSecond(config.DefaultProfile, cur.ExpectConsent()); err != nil {
		t.Fatal(err)
	}
	if err := app.checkSetupBaseline(config.DefaultProfile, r.initial.Account, baseline); !errors.Is(err, routing.ErrStaleGeneration) {
		t.Fatalf("baseline check after a concurrent select = %v, want ErrStaleGeneration", err)
	}
}

func TestServerKeySetupKeepsItsOldKeyWhenTheSelectionChangesMidSetup(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	sandboxMachine(t)
	t.Setenv("TERMA_POLICY_STUB", "")
	projectA := projectsIn(orgA().ID)[0].ID
	projectB := projectsIn(orgB().ID)[0].ID
	keyOld := "ter" + "_srv_1111aaaa2222bbbb3333cccc"
	keyNew := "ter" + "_srv_7777aaaa8888bbbb9999cccc"
	f.serverKeys = map[string]string{keyOld: projectA, keyNew: projectA}
	f.policyBody = `{"policy":{"version":"1.1","terma":{"per_repository":{"repositories":["github.com/acme/app"]},"git_hooks":false,"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":1,"updated_at":"2026-11-01T00:00:00Z"}`

	t.Setenv("TERMA_API_KEY", keyOld)
	if out, err := runTerma(t, "setup", "-y", "--relay-service", "off"); err != nil {
		t.Fatalf("initial server-key setup: %v\n%s", err, out)
	}
	if got, err := keystore.Get(testApp.dir, projectA); err != nil || got != keyOld {
		t.Fatalf("stored key after the first setup = %q, %v", got, err)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	f.onPolicy = func(_ http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") == "Bearer "+keyNew {
			close(entered)
			<-release
		}
		return false
	}
	t.Setenv("TERMA_API_KEY", keyNew)
	app := cloneTestApp()
	done := make(chan error, 1)
	go func() {
		cmd := app.NewRootCommand()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs([]string{"setup", "-y", "--relay-service", "off"})
		done <- cmd.Execute()
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("server-key setup ended before it fetched the policy: %v", err)
	}
	st, found, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || !found || st.Account != sendas.NoPersonLane {
		close(release)
		t.Fatalf("server-key routing state: found=%v err=%v account=%s", found, err, st.Account)
	}
	if _, err := routing.Update(testApp.stateDir, config.DefaultProfile, st.ExpectConsent(), func(s *routing.State) error {
		_, err := s.Select(routing.Project{OrganizationID: orgB().ID, AuthURL: f.srv.URL, ProjectID: projectB, Policy: config.Policy{
			Mode: config.ModeRepo, Repositories: []string{"github.com/beta/web"},
			ProjectID: projectB, OrganizationID: orgB().ID, AuthURL: f.srv.URL, Revision: 1, FetchedAt: time.Now(),
		}})
		return err
	}); err != nil {
		close(release)
		t.Fatalf("concurrent select: %v", err)
	}
	close(release)
	if err := <-done; !errors.Is(err, routing.ErrStaleGeneration) {
		t.Fatalf("server-key setup after a concurrent select = %v, want ErrStaleGeneration", err)
	}
	if got, err := keystore.Get(testApp.dir, projectA); err != nil || got != keyOld {
		t.Fatalf("stored key after the stale setup = %q, %v; want the old key kept", got, err)
	}
	after, _, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || !slices.Contains(projectIDs(after), projectB) {
		t.Fatalf("concurrent select lost: %v %v", err, projectIDs(after))
	}
}
