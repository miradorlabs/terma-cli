package cli

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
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
		return r.refreshTarget(config.DefaultProfile, 1)
	})
	if setupErr != nil {
		t.Fatalf("setup after a daemon refresh: %v", setupErr)
	}
	if after.StateID != r.initial.StateID || after.ConsentGeneration != r.initial.ConsentGeneration || after.Generation <= r.initial.Generation {
		t.Fatalf("setup across a daemon refresh: state %s gen %d consent %d, want state %s gen > %d consent %d",
			after.StateID, after.Generation, after.ConsentGeneration, r.initial.StateID, r.initial.Generation, r.initial.ConsentGeneration)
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
