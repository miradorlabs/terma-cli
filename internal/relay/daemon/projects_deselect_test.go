package daemon

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type siblingState int

const (
	siblingNoState siblingState = iota
	siblingValid
	siblingCorrupt
)

type sibling struct {
	configAccount string
	stateAccount  string
	state         siblingState
	unloadable    bool
	holdsWork     bool
}

func writeProfileConfig(t *testing.T, cfgDir, name, account, otlp string) {
	t.Helper()
	if err := config.UpdateProfile(cfgDir, name, func(p *config.Profile) {
		p.Account = account
		p.AuthURL = testAuthURL
		p.OTLPURL = otlp
		p.Harnesses = []string{"claude"}
	}); err != nil {
		t.Fatalf("UpdateProfile(%s): %v", name, err)
	}
}

func writeCorruptRoutingState(t *testing.T, stateDir, profile string) {
	t.Helper()
	path, err := routing.StatePath(stateDir, profile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func deselectProject(t *testing.T, stateDir, profile, account, enrollment string) {
	t.Helper()
	if _, err := routing.Update(stateDir, profile, routing.Expect{Account: account}, func(s *routing.State) error {
		if !s.Deselect(enrollment) {
			return errors.New("enrollment not selected")
		}
		return nil
	}); err != nil {
		t.Fatalf("deselect %s: %v", enrollment, err)
	}
}

func multiProfileProjects(t *testing.T, home *sibling, otlp string, now time.Time) (*Projects, string, string) {
	t.Helper()
	stateDir, cfgDir := t.TempDir(), t.TempDir()
	alice := testAccount("alice")
	writeProfileConfig(t, cfgDir, "work", alice, otlp)
	writeRoutingState(t, stateDir, routing.State{Profile: "work", Account: alice, Projects: []routing.Project{
		activeProject("e-work", "project-work", testOrgA, false, now, "github.com/a/r1"),
	}})
	if home != nil {
		writeProfileConfig(t, cfgDir, "home", home.configAccount, otlp)
		switch home.state {
		case siblingValid:
			var projects []routing.Project
			if home.holdsWork {
				projects = append(projects, activeProject("e-work", "project-work", testOrgA, false, now, "github.com/a/r1"))
			} else {
				projects = append(projects, activeProject("e-home", "project-home", testOrgB, false, now, "github.com/b/r1"))
			}
			writeRoutingState(t, stateDir, routing.State{Profile: "home", Account: home.stateAccount, Projects: projects})
		case siblingCorrupt:
			writeCorruptRoutingState(t, stateDir, "home")
		}
	}
	cfg := &config.Config{Dir: cfgDir, StateDir: stateDir, ProfileName: "work", AuthURL: testAuthURL, OTLPURL: otlp, Account: alice}
	projects := NewProjects(cfg, ProjectsDeps{
		Now:    func() time.Time { return now },
		Active: func() string { return "work" },
		Profile: func(name string) (*config.Config, error) {
			if home != nil && home.unloadable && name == "home" {
				return nil, errors.New("profile config unreadable")
			}
			return config.Load(cfgDir, stateDir, config.Overrides{Profile: name})
		},
	})
	return projects, stateDir, alice
}

func TestProjectsDeselectWithOtherProfilesDiscardsOrWaits(t *testing.T) {
	t.Parallel()
	alice, bob := testAccount("alice"), testAccount("bob")
	cases := []struct {
		name    string
		home    *sibling
		discard bool
	}{
		{name: "single profile", home: nil, discard: true},
		{name: "other account with routing state", home: &sibling{configAccount: bob, stateAccount: bob, state: siblingValid}, discard: true},
		{name: "other account without routing state", home: &sibling{configAccount: bob, state: siblingNoState}, discard: true},
		{name: "signed-out profile without routing state", home: &sibling{configAccount: "", state: siblingNoState}, discard: true},
		{name: "same account without the project", home: &sibling{configAccount: alice, stateAccount: alice, state: siblingValid}, discard: true},
		{name: "same account without routing state", home: &sibling{configAccount: alice, state: siblingNoState}, discard: false},
		{name: "same account with unreadable routing state", home: &sibling{configAccount: alice, state: siblingCorrupt}, discard: false},
		{name: "other account with unreadable routing state", home: &sibling{configAccount: bob, state: siblingCorrupt}, discard: false},
		{name: "other account config over this account's routing state", home: &sibling{configAccount: bob, stateAccount: alice, state: siblingValid}, discard: false},
		{name: "this account config over another account's routing state", home: &sibling{configAccount: alice, stateAccount: bob, state: siblingValid}, discard: false},
		{name: "unloadable profile config", home: &sibling{configAccount: bob, stateAccount: bob, state: siblingValid, unloadable: true}, discard: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			now := time.Now().UTC().Truncate(time.Second)
			projects, stateDir, _ := multiProfileProjects(t, tc.home, testOTLPURL, now)
			if !projects.Selected("e-work", alice) {
				t.Fatal("Selected(e-work) = false before deselection")
			}
			deselectProject(t, stateDir, "work", alice, "e-work")
			projects.Invalidate()
			q := relay.Queued{Profile: "work", Enrollment: "e-work", Project: "project-work", Account: alice, Kind: string(routing.Repository), Repository: "github.com/a/r1"}
			rc := projects.Recheck("e-work", alice)
			pw, waits := rc.ProjectWaits()
			entry := rc.Entry(q)
			selected := projects.Selected("e-work", alice)
			if tc.discard {
				if selected || waits || entry.Verdict != relay.Discard || entry.Why != relay.WhyDeselected {
					t.Fatalf("Selected=%v ProjectWaits=%v(%q) Entry=%+v; want Selected=false ProjectWaits=false Entry=Discard(%s)", selected, waits, pw.Why, entry, relay.WhyDeselected)
				}
				return
			}
			if !selected || !waits || pw.Verdict != relay.Wait || pw.Why != relay.WhyNoState || entry.Verdict != relay.Wait {
				t.Fatalf("Selected=%v ProjectWaits=%v(%+v) Entry=%+v; want the queue held in Wait(%s)", selected, waits, pw, entry, relay.WhyNoState)
			}
		})
	}
}

func TestProjectsOwnerFindsSelectedProjectBesideOtherProfiles(t *testing.T) {
	t.Parallel()
	alice, bob := testAccount("alice"), testAccount("bob")
	now := time.Now().UTC().Truncate(time.Second)
	for name, home := range map[string]*sibling{
		"other account":             {configAccount: bob, stateAccount: bob, state: siblingValid},
		"same account holds it":     {configAccount: alice, stateAccount: alice, state: siblingValid, holdsWork: true},
		"other account unreadable":  {configAccount: bob, state: siblingCorrupt},
		"same account without file": {configAccount: alice, state: siblingNoState},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			projects, stateDir, _ := multiProfileProjects(t, home, testOTLPURL, now)
			if home.holdsWork {
				deselectProject(t, stateDir, "work", alice, "e-work")
				projects.Invalidate()
			}
			rc := projects.Recheck("e-work", alice)
			if pw, waits := rc.ProjectWaits(); waits {
				t.Fatalf("ProjectWaits = %+v for a selected project", pw)
			}
			if rc.StateID() == "" || !projects.Selected("e-work", alice) {
				t.Fatalf("StateID=%q Selected=%v; want the selected project found", rc.StateID(), projects.Selected("e-work", alice))
			}
			if pr, found, _ := projects.owner("e-work", bob, true); found {
				t.Fatalf("owner(e-work, bob) found %q; another account must never own it", pr.st.Profile)
			}
		})
	}
}

func TestProjectsKeepQueueWhenNoProfileIsVerifiedForTheAccount(t *testing.T) {
	t.Parallel()
	bob := testAccount("bob")
	for name, home := range map[string]*sibling{
		"single profile":              nil,
		"beside another account":      {configAccount: bob, stateAccount: bob, state: siblingValid},
		"beside a signed-out profile": {configAccount: "", state: siblingNoState},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			now := time.Now().UTC().Truncate(time.Second)
			projects, stateDir, alice := multiProfileProjects(t, home, testOTLPURL, now)
			if !projects.Selected("e-work", alice) {
				t.Fatal("Selected(e-work) = false before the switch")
			}
			writeProfileConfig(t, projects.cfg.Dir, "work", bob, testOTLPURL)
			writeRoutingState(t, stateDir, routing.State{Profile: "work", Account: bob, Projects: []routing.Project{
				activeProject("e-bob", "project-bob", testOrgB, false, now, "github.com/b/r1"),
			}})
			projects.Invalidate()
			q := relay.Queued{Profile: "work", Enrollment: "e-work", Project: "project-work", Account: alice, Kind: string(routing.Repository), Repository: "github.com/a/r1"}
			rc := projects.Recheck("e-work", alice)
			pw, waits := rc.ProjectWaits()
			entry := rc.Entry(q)
			selected := projects.Selected("e-work", alice)
			if !selected || !waits || pw.Why != relay.WhyNoState || entry.Verdict != relay.Wait {
				t.Fatalf("Selected=%v ProjectWaits=%v(%+v) Entry=%+v after work switched to another account; want the queue held in Wait(%s)", selected, waits, pw, entry, relay.WhyNoState)
			}
		})
	}
}

func TestProjectsKeepADepartedAccountsQueueBesideItsOtherProfile(t *testing.T) {
	t.Parallel()
	alice, bob := testAccount("alice"), testAccount("bob")
	now := time.Now().UTC().Truncate(time.Second)
	projects, stateDir, _ := multiProfileProjects(t, &sibling{configAccount: alice, stateAccount: alice, state: siblingValid}, testOTLPURL, now)
	switchWork := func(from, to string, p routing.Project) {
		t.Helper()
		writeProfileConfig(t, projects.cfg.Dir, "work", to, testOTLPURL)
		if _, err := routing.Replace(stateDir, "work", &routing.Expect{Account: from}, to, func(s *routing.State) error {
			_, err := s.Select(p)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		projects.Invalidate()
	}

	switchWork(alice, bob, activeProject("", "project-bob", testOrgB, false, now, "github.com/b/r1"))
	if _, waits := projects.Recheck("e-work", alice).ProjectWaits(); !waits || !projects.Selected("e-work", alice) {
		t.Fatal("alice's queue was let go while bob uses the profile she may return to")
	}
	if projects.Selected("e-never", alice) {
		t.Fatal("a project alice never left on that profile is held")
	}
	switchWork(bob, alice, activeProject("", "project-other", testOrgA, false, now, "github.com/a/r2"))
	if projects.Selected("e-work", alice) {
		t.Fatal("alice came back to another project, yet the queue of the one she dropped is held")
	}
}

func TestRelayDiscardsDeselectedQueueBesideAnotherAccountsProfile(t *testing.T) {
	t.Parallel()
	bob := testAccount("bob")
	now := time.Now().UTC().Truncate(time.Second)
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer up.Close()
	projects, stateDir, alice := multiProfileProjects(t, &sibling{configAccount: bob, stateAccount: bob, state: siblingValid}, up.URL, now)

	outboxDir := t.TempDir()
	opts := relay.Options{
		Dir: outboxDir, Token: "relay-tok", SignIn: &fakeSignIn{account: alice}, Router: projects,
		Correlators: []shape.Correlator{sessionCorrelator{}},
		Lookup: func(session string, _ time.Time) (claim.Claim, bool) {
			if session != "s-work" {
				return claim.Claim{}, false
			}
			return claim.Claim{Profile: "work", Account: alice, Kind: claim.KindRepository, Tool: "claude", Repository: config.Repository{Origin: "github.com/a/r1"}}, true
		},
	}
	r := relay.New(opts)
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	wg.Go(func() { r.Run(ctx) })
	defer func() { cancel(); wg.Wait() }()

	req := httptest.NewRequest(http.MethodPost, "/v1/logs", bytes.NewReader(sessionLogBytes(t, "s-work", "hello", now)))
	req.Header.Set("Authorization", "Bearer relay-tok")
	req.Header.Set("Content-Type", "application/x-protobuf")
	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("ingest = %d", rec.Code)
	}
	deadline := time.Now().Add(5 * time.Second)
	for hits.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if hits.Load() < 1 || len(queuedProjectFiles(t, outboxDir)) != 1 {
		t.Fatalf("upstream hits=%d queued=%v; want one queued entry after a failed send", hits.Load(), queuedProjectFiles(t, outboxDir))
	}

	deselectProject(t, stateDir, "work", alice, "e-work")
	projects.Invalidate()
	r.OnStateChange("e-work")

	deadline = time.Now().Add(5 * time.Second)
	for (r.Stats().Snapshot().Counters["dropped.project_deselected.logs"] < 1 || len(queuedProjectFiles(t, outboxDir)) > 0) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := r.Stats().Snapshot().Counters["dropped.project_deselected.logs"]; got != 1 {
		t.Fatalf("dropped.project_deselected.logs = %d, counters=%v; want the deselected queue discarded", got, r.Stats().Snapshot().Counters)
	}
	if queued := queuedProjectFiles(t, outboxDir); len(queued) != 0 {
		t.Fatalf("outbox still holds %v after deselection", queued)
	}
}

func queuedProjectFiles(t *testing.T, outboxDir string) []string {
	t.Helper()
	var queued []string
	_ = filepath.WalkDir(filepath.Join(outboxDir, ".projects"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !strings.HasSuffix(p, ".lock") {
			queued = append(queued, p)
		}
		return nil
	})
	return queued
}
