package routing

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
)

func TestParseEntry(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		raw       string
		wildcards bool
		ok        bool
		key       string
		matches   []string
		misses    []string
	}{
		{"github.com/acme/api", true, true, "github.com/acme/api", []string{"github.com/acme/api", "GitHub.com/ACME/api"}, []string{"github.com/acme/api2", "github.com/acme"}},
		{"github.com/acme/*", true, true, "github.com/acme", []string{"github.com/acme/api", "github.com/acme/a/b"}, []string{"github.com/acme", "github.com/acmex/api"}},
		{"gitlab.com/acme/platform/*", true, true, "gitlab.com/acme", []string{"gitlab.com/acme/platform/api"}, []string{"gitlab.com/acme/other"}},
		{"github.com/acme/*", false, true, "github.com/acme/*", nil, []string{"github.com/acme/api"}},
		{"github.com/*", true, false, "", nil, nil},
		{"*", true, false, "", nil, nil},
		{"github.com/acme/terma-*", true, false, "", nil, nil},
		{"github.com/*/api", true, false, "", nil, nil},
		{"github.com/acme", true, false, "", nil, nil},
		{"github.com//api", false, false, "", nil, nil},
	} {
		e, ok := ParseEntry(c.raw, c.wildcards)
		if ok != c.ok {
			t.Errorf("ParseEntry(%q, %v) ok = %v", c.raw, c.wildcards, ok)
			continue
		}
		if !ok {
			continue
		}
		if e.Key() != c.key {
			t.Errorf("%q keys as %q, want %q", c.raw, e.Key(), c.key)
		}
		for _, r := range c.matches {
			if !e.Matches(r) {
				t.Errorf("%q does not match %q", c.raw, r)
			}
		}
		for _, r := range c.misses {
			if e.Matches(r) {
				t.Errorf("%q matches %q", c.raw, r)
			}
		}
	}
	if Owner("gitlab.com/acme/platform/api") != "gitlab.com/acme" || Owner("github.com/acme") != "" {
		t.Error("an owner is a host and the first path segment, of a repository only")
	}
}

func TestApplyRefreshKeepsRefusalsInOrder(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	id := enrollment(t, s, "acme-platform")
	ok := func(rev int64) *config.Policy {
		return &config.Policy{Mode: config.ModeRepo, ProjectID: "acme-platform", OrganizationID: "acme", AuthURL: authURL, Repositories: []string{"github.com/acme/*"}, Wildcards: true, Revision: rev, FetchedAt: now}
	}
	apply := func(r Refresh) bool {
		t.Helper()
		changed, err := s.ApplyRefresh(r)
		must(t, err)
		return changed
	}
	state := func() ProjectState { return s.project(id).StateAt(now) }

	beforeSuccess := s.project(id).Epoch
	if !apply(Refresh{EnrollmentID: id, Epoch: beforeSuccess, Policy: ok(2), At: now}) || s.project(id).Epoch != beforeSuccess+1 {
		t.Fatalf("success did not advance epoch: %+v", s.project(id))
	}
	for _, delayed := range []ErrorClass{Terminal, OrgAccessLost, SignIn, Transient} {
		if apply(Refresh{EnrollmentID: id, Epoch: beforeSuccess, Failure: delayed, At: now}) || state() != Active || s.project(id).LastError != "" {
			t.Fatalf("delayed %s from stale epoch overwrote newer success: %+v", delayed, s.project(id))
		}
	}

	inFlight := s.project(id).Epoch
	apply(Refresh{EnrollmentID: id, Epoch: inFlight, Failure: Terminal})
	if state() != Suspended {
		t.Fatalf("one terminal refusal left the project %s", state())
	}
	if apply(Refresh{EnrollmentID: id, Epoch: inFlight, Policy: ok(3)}) || state() != Suspended {
		t.Fatal("a success started before the refusal undid it")
	}
	apply(Refresh{EnrollmentID: id, Epoch: s.project(id).Epoch, Failure: Transient})
	if state() != Suspended {
		t.Fatal("a network failure cleared a suspension")
	}
	refusedAt := now.Add(time.Minute)
	apply(Refresh{EnrollmentID: id, Epoch: s.project(id).Epoch, Failure: Terminal, At: refusedAt})
	if state() != Refused || !s.project(id).RefusedAt.Equal(refusedAt) {
		t.Fatalf("two terminal refusals left the project %s, refusedAt=%v", state(), s.project(id).RefusedAt)
	}
	apply(Refresh{EnrollmentID: id, Epoch: s.project(id).Epoch, Policy: ok(3)})
	if state() != Active || !s.project(id).RefusedAt.IsZero() {
		t.Fatal("the daily recheck's success did not restore the project and clear RefusedAt")
	}
	if _, err := s.ApplyRefresh(Refresh{EnrollmentID: id, Epoch: s.project(id).Epoch, Policy: ok(2)}); err == nil {
		t.Fatal("accepted an older revision")
	}
	beforeSignIn := s.project(id).Epoch
	apply(Refresh{EnrollmentID: id, Epoch: beforeSignIn, Failure: SignIn})
	if state() != SignInNeeded {
		t.Fatal("a refused sign-in did not block the project")
	}
	if apply(Refresh{EnrollmentID: id, Epoch: beforeSignIn, Policy: ok(4)}) || state() != SignInNeeded {
		t.Fatal("a success started under the refused sign-in cleared it")
	}
	orgLostAt := now.Add(2 * time.Minute)
	apply(Refresh{EnrollmentID: id, Epoch: s.project(id).Epoch, Failure: OrgAccessLost, At: orgLostAt})
	if state() != Refused || s.project(id).LastError != OrgAccessLost || !s.project(id).RefusedAt.Equal(orgLostAt) {
		t.Fatalf("OrgAccessLost left %+v", s.project(id))
	}
	for _, bad := range []Refresh{
		{EnrollmentID: id, Epoch: s.project(id).Epoch, Policy: &config.Policy{ProjectID: "clientco-contractors", Revision: 9, FetchedAt: now}},
		{EnrollmentID: id, Epoch: s.project(id).Epoch},
	} {
		if _, err := s.ApplyRefresh(bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}

	s.Deselect(id)
	again, err := s.Select(project("acme", "acme-platform", "github.com/acme/*"))
	must(t, err)
	if apply(Refresh{EnrollmentID: id, Epoch: 0, Failure: Terminal}) || s.project(again).StateAt(now) != Active {
		t.Fatal("an ended enrollment's refresh reached the project set up again")
	}
}

func TestApplyOrgAccessLostRefusesMatchingEpochSiblingsOnly(t *testing.T) {
	t.Parallel()
	s := fixture(t,
		project("acme", "acme-platform", "github.com/acme/*"),
		project("acme", "acme-mobile", "github.com/acme/mobile"),
		project("acme", "acme-fresh", "github.com/acme/fresh"),
		project("clientco", "clientco-contractors", "github.com/clientco/app"),
		personal(),
	)
	ePlat := enrollment(t, s, "acme-platform")
	eMob := enrollment(t, s, "acme-mobile")
	eFresh := enrollment(t, s, "acme-fresh")
	eClient := enrollment(t, s, "clientco-contractors")
	ePers := enrollment(t, s, "personal")

	otherEnv := project("acme", "acme-staging", "github.com/acme/staging")
	otherEnv.AuthURL = "https://auth.staging.example"
	otherEnv.Policy.AuthURL = otherEnv.AuthURL
	eOtherEnv, err := s.Select(otherEnv)
	must(t, err)

	snapshot := map[string]int64{
		ePlat:     s.project(ePlat).Epoch,
		eMob:      s.project(eMob).Epoch,
		eFresh:    s.project(eFresh).Epoch,
		eOtherEnv: s.project(eOtherEnv).Epoch,
	}
	freshPol := config.Policy{
		Mode: config.ModeRepo, ProjectID: "acme-fresh", OrganizationID: "acme", AuthURL: authURL,
		Repositories: []string{"github.com/acme/fresh"}, Wildcards: true, Revision: 2, FetchedAt: now,
	}
	if changed, err := s.ApplyRefresh(Refresh{EnrollmentID: eFresh, Epoch: snapshot[eFresh], Policy: &freshPol}); err != nil || !changed {
		t.Fatalf("fresh refresh: changed=%v err=%v", changed, err)
	}

	at := now.Add(5 * time.Minute)
	if s.ApplyOrgAccessLost("", authURL, snapshot, at) || s.ApplyOrgAccessLost("acme", "", snapshot, at) || s.ApplyOrgAccessLost("acme", authURL, nil, at) {
		t.Fatal("ApplyOrgAccessLost accepted empty org, authURL, or snapshot")
	}
	if !s.ApplyOrgAccessLost("acme", authURL, snapshot, at) {
		t.Fatal("ApplyOrgAccessLost reported no change")
	}
	for _, refusedID := range []string{ePlat, eMob} {
		tm := s.project(refusedID)
		if tm.StateAt(now) != Refused || tm.LastError != OrgAccessLost || !tm.RefusedAt.Equal(at) || tm.Epoch != snapshot[refusedID]+1 {
			t.Errorf("enrollment %s = %+v, want Refused/OrgAccessLost at %v", refusedID, tm, at)
		}
	}
	for _, activeID := range []string{eFresh, eOtherEnv, eClient, ePers} {
		if st := s.project(activeID).StateAt(now); st != Active {
			t.Errorf("enrollment %s became %s, want Active", activeID, st)
		}
	}
	if s.ApplyOrgAccessLost("acme", authURL, snapshot, at.Add(time.Hour)) {
		t.Fatal("stale snapshot modified already-advanced enrollments")
	}
	if !s.project(ePlat).RefusedAt.Equal(at) {
		t.Fatal("RefusedAt changed on stale re-apply")
	}
	expect(t, s, repo("github.com/acme/api"), Send, "personal")
	expect(t, s, repo("github.com/clientco/app"), Send, "clientco-contractors")
	expect(t, s, repo("github.com/dawson/side"), Send, "personal")
}

func TestSelect(t *testing.T) {
	t.Parallel()
	s := &State{Profile: "default", Account: testAccount}
	for _, tm := range []Project{personal(), project("acme", "acme-platform", "github.com/acme/*"), project("clientco", "clientco-contractors")} {
		if _, err := s.Select(tm); err != nil {
			t.Fatal(err)
		}
	}
	if !s.Projects[len(s.Projects)-1].Personal || s.Projects[0].ProjectID != "acme-platform" || s.Projects[1].ProjectID != "clientco-contractors" {
		t.Fatalf("projects out of order: %+v", s.Projects)
	}
	unfetched := project("acme", "acme-mobile")
	unfetched.Policy.FetchedAt = time.Time{}
	global := project("acme", "acme-all")
	global.Policy.Mode = config.ModeGlobal
	for _, tm := range []Project{unfetched, global, personal(), project("acme", "acme-platform")} {
		if _, err := s.Select(tm); err == nil {
			t.Errorf("selected %s", tm.ProjectID)
		}
	}
	if err := s.check(); err != nil {
		t.Fatal(err)
	}
}

func TestUpdate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	exp := Expect{Account: testAccount}
	if _, err := Update(dir, "default", exp, func(*State) error { return nil }); !errors.Is(err, ErrNoState) {
		t.Fatalf("Update made a routing state that did not exist: %v", err)
	}
	if _, err := Create(dir, "default", testAccount, func(*State) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := Create(dir, "default", testAccount, func(*State) error { return nil }); !errors.Is(err, ErrStateExists) {
		t.Fatalf("Create overwrote an existing routing state: %v", err)
	}
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			_, err := Update(dir, "default", exp, func(s *State) error {
				return enroll(s, "acme", fmt.Sprintf("project%d", i))
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	s, ok, err := Load(dir, "default")
	if err != nil || !ok || s.Account != testAccount || len(s.Projects) != 20 || s.Generation != 21 {
		t.Fatalf("after 20 concurrent writes: account=%q, %d projects, generation %d, %v", s.Account, len(s.Projects), s.Generation, err)
	}
	for _, noop := range []func(*State) error{
		func(s *State) error { s.Deselect("never-selected"); return nil },
	} {
		if again, err := Update(dir, "default", exp, noop); err != nil || again.Generation != s.Generation {
			t.Fatalf("a change that changed nothing was written: generation %d, %v", again.Generation, err)
		}
	}

	if _, err := Update(dir, "default", exp, func(s *State) error {
		s.Projects = append(s.Projects, personal(), project("acme", "acme-platform"))
		s.Projects[0].EnrollmentID, s.Projects[1].EnrollmentID = "a", "b"
		return nil
	}); err == nil {
		t.Fatal("wrote a state with personal before an organization")
	}
	if again, _, _ := Load(dir, "default"); again.Generation != s.Generation {
		t.Fatal("a refused change was written")
	}

	path, _ := StatePath(dir, "default")
	other, _ := StatePath(dir, "work")
	b, err := os.ReadFile(path)
	must(t, err)
	must(t, os.WriteFile(other, b, 0o600))
	if _, _, err := Load(dir, "work"); err == nil {
		t.Fatal("read another profile's routing state")
	}
	must(t, os.WriteFile(path, []byte("{"), 0o600))
	if _, _, err := Load(dir, "default"); err == nil {
		t.Fatal("an unreadable routing state read as none")
	}
	if _, err := StatePath(dir, "../escape"); err == nil || filepath.Base(other) != "work.json" {
		t.Fatal("a profile name stepped out of the routing folder")
	}
}

func TestStoreCASRejectsWrongAccountAndStaleGeneration(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	for _, bad := range []string{"", "unreadable", "short", "0123456789ABCDEF", "zzzzzzzzzzzzzzzz"} {
		if _, err := Create(dir, "default", bad, func(*State) error { return nil }); err == nil {
			t.Errorf("Create accepted invalid account %q", bad)
		}
		if _, err := Update(dir, "default", Expect{Account: bad}, func(*State) error { return nil }); err == nil {
			t.Errorf("Update accepted invalid account %q", bad)
		}
		if _, err := Replace(dir, "default", nil, bad, func(*State) error { return nil }); err == nil {
			t.Errorf("Replace accepted invalid newAccount %q", bad)
		}
		if _, err := Replace(dir, "default", &Expect{Account: bad}, testAccount, func(*State) error { return nil }); err == nil {
			t.Errorf("Replace accepted invalid expectPrev account %q", bad)
		}
		if err := Delete(dir, "default", Expect{Account: bad}); err == nil {
			t.Errorf("Delete accepted invalid account %q", bad)
		}
	}

	if _, err := Create(dir, "srv", "no_person", func(*State) error { return nil }); err != nil {
		t.Fatalf("Create with no_person: %v", err)
	}

	for name, tamper := range map[string]func(*State) error{
		"profile":    func(s *State) error { s.Profile = "other"; return nil },
		"account":    func(s *State) error { s.Account = bobAccount; return nil },
		"state_id":   func(s *State) error { s.StateID = "tampered"; return nil },
		"generation": func(s *State) error { s.Generation = 99; return nil },
	} {
		if _, err := Create(dir, "tamper-create", testAccount, tamper); err == nil {
			t.Errorf("Create allowed callback to mutate %s", name)
		}
	}

	alice1, err := Create(dir, "default", testAccount, func(s *State) error {
		return enroll(s, "acme", "acme")
	})
	must(t, err)
	if alice1.Generation != 1 || alice1.Account != testAccount || alice1.StateID == "" {
		t.Fatalf("alice1 = %+v", alice1)
	}

	if _, err := Update(dir, "default", Expect{Account: bobAccount}, func(s *State) error {
		return enroll(s, "bob", "bob")
	}); !errors.Is(err, ErrAccountMismatch) {
		t.Fatalf("Bob Update on Alice state: got %v, want ErrAccountMismatch", err)
	}
	if err := Delete(dir, "default", Expect{Account: bobAccount}); !errors.Is(err, ErrAccountMismatch) {
		t.Fatalf("Bob Delete on Alice state: got %v, want ErrAccountMismatch", err)
	}

	alice2, err := Update(dir, "default", alice1.Expect(), func(s *State) error {
		return enroll(s, "clientco", "clientco")
	})
	must(t, err)
	if alice2.Generation != 2 || alice2.StateID != alice1.StateID {
		t.Fatalf("alice2 = %+v, want gen=2 same StateID", alice2)
	}

	if _, err := Update(dir, "default", alice1.Expect(), func(s *State) error {
		return enroll(s, "acme", "stale")
	}); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("stale generation Update: got %v, want ErrStaleGeneration", err)
	}
	if err := Delete(dir, "default", alice1.Expect()); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("stale generation Delete: got %v, want ErrStaleGeneration", err)
	}

	for name, tamper := range map[string]func(*State) error{
		"profile":    func(s *State) error { s.Profile = "other"; return nil },
		"account":    func(s *State) error { s.Account = bobAccount; return nil },
		"state_id":   func(s *State) error { s.StateID = "tampered"; return nil },
		"generation": func(s *State) error { s.Generation = 99; return nil },
	} {
		if _, err := Update(dir, "default", Expect{Account: testAccount}, tamper); err == nil {
			t.Errorf("Update allowed callback to mutate %s", name)
		}
		if _, err := Replace(dir, "default", &Expect{Account: testAccount}, testAccount, tamper); err == nil {
			t.Errorf("Replace allowed callback to mutate %s", name)
		}
	}

	if _, err := Replace(dir, "default", &Expect{Account: bobAccount}, bobAccount, func(*State) error { return nil }); !errors.Is(err, ErrAccountMismatch) {
		t.Fatalf("Replace with wrong expectPrev account: %v", err)
	}
	if _, err := Replace(dir, "default", func() *Expect { e := alice1.Expect(); return &e }(), bobAccount, func(*State) error { return nil }); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("Replace with stale expectPrev generation: %v", err)
	}

	alice2Exp := alice2.Expect()
	bob1, err := Replace(dir, "default", &alice2Exp, bobAccount, func(s *State) error {
		return enroll(s, "bobco", "bobco")
	})
	must(t, err)
	if bob1.Account != bobAccount || bob1.Generation != 3 || bob1.StateID == alice2.StateID || len(bob1.Projects) != 1 || bob1.Projects[0].OrganizationID != "bobco" {
		t.Fatalf("bob1 = %+v", bob1)
	}
	if SameGeneration(State{StateID: bob1.StateID, Generation: 3, Account: testAccount}, bob1) {
		t.Fatal("SameGeneration matched states of different accounts")
	}

	if _, err := Update(dir, "default", Expect{Account: testAccount}, func(s *State) error {
		return enroll(s, "acme", "alice-late")
	}); !errors.Is(err, ErrAccountMismatch) {
		t.Fatalf("Alice late Update after Bob Replace: got %v, want ErrAccountMismatch", err)
	}

	path, _ := StatePath(dir, "default")
	must(t, os.WriteFile(path, []byte("{corrupt"), 0o600))
	if _, _, err := Load(dir, "default"); err == nil {
		t.Fatal("Load accepted corrupt file")
	}
	if _, err := Replace(dir, "default", &Expect{Account: bobAccount}, bobAccount, func(*State) error { return nil }); err == nil {
		t.Fatal("conditional Replace accepted corrupt file")
	}
	recovered, err := Replace(dir, "default", nil, bobAccount, func(*State) error { return nil })
	must(t, err)
	if recovered.Account != bobAccount || recovered.Generation != 1 || recovered.StateID == bob1.StateID {
		t.Fatalf("recovered = %+v", recovered)
	}

	must(t, Delete(dir, "default", recovered.Expect()))
	if _, ok, err := Load(dir, "default"); err != nil || ok {
		t.Fatalf("after Delete: ok=%v err=%v", ok, err)
	}
	if err := Delete(dir, "default", Expect{Account: bobAccount}); !errors.Is(err, ErrNoState) {
		t.Fatalf("Delete absent state: %v", err)
	}
	recreated, err := Create(dir, "default", bobAccount, func(*State) error { return nil })
	must(t, err)
	if recreated.Generation != 1 || recreated.StateID == recovered.StateID {
		t.Fatalf("recreated = %+v", recreated)
	}
	if SameGeneration(recovered, recreated) {
		t.Fatal("SameGeneration matched states across Delete+Create")
	}
	if _, err := Update(dir, "default", recovered.Expect(), func(s *State) error {
		return enroll(s, "bobco", "aba")
	}); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("stale Expect after Delete+Create: got %v, want ErrStaleGeneration", err)
	}

	bareGen := int64(1)
	if _, err := Update(dir, "default", Expect{Account: bobAccount, Generation: &bareGen}, func(*State) error { return nil }); err == nil {
		t.Fatal("Update accepted Generation without StateID")
	}

	recreated2, err := Replace(dir, "default", nil, testAccount, func(*State) error { return nil })
	must(t, err)
	if recreated2.Generation != recreated.Generation+1 || recreated2.StateID == recreated.StateID || recreated2.Account != testAccount {
		t.Fatalf("unconditional Replace over readable state = %+v", recreated2)
	}
}

func TestStoreProjectPolicyValidation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	basePol := config.Policy{Mode: config.ModeRepo, ProjectID: "project-a", OrganizationID: "acme", AuthURL: authURL, Revision: 3, FetchedAt: now}
	baseProject := Project{ProjectID: "project-a", OrganizationID: "acme", AuthURL: authURL, Policy: basePol}
	for _, bad := range []Project{
		{OrganizationID: "acme", AuthURL: authURL, Policy: config.Policy{Mode: config.ModeRepo, OrganizationID: "acme", AuthURL: authURL, FetchedAt: now}},
		{ProjectID: "project-a", AuthURL: authURL, Policy: config.Policy{Mode: config.ModeRepo, ProjectID: "project-a", AuthURL: authURL, FetchedAt: now}},
		{ProjectID: "project-a", OrganizationID: "acme", Policy: config.Policy{Mode: config.ModeRepo, ProjectID: "project-a", OrganizationID: "acme", FetchedAt: now}},
		{ProjectID: "project-a", OrganizationID: "acme", AuthURL: authURL, Policy: config.Policy{Mode: config.ModeRepo, ProjectID: "other-project", OrganizationID: "acme", AuthURL: authURL, FetchedAt: now}},
		{ProjectID: "project-a", OrganizationID: "acme", AuthURL: authURL, Policy: config.Policy{Mode: config.ModeRepo, ProjectID: "project-a", OrganizationID: "other-org", AuthURL: authURL, FetchedAt: now}},
		{ProjectID: "project-a", OrganizationID: "acme", AuthURL: authURL, Policy: config.Policy{Mode: config.ModeRepo, ProjectID: "project-a", OrganizationID: "acme", AuthURL: "https://other.example", FetchedAt: now}},
	} {
		if err := StoreProjectPolicy(dir, bad); err == nil {
			t.Errorf("StoreProjectPolicy accepted invalid/mismatched project %+v", bad)
		}
	}
	must(t, StoreProjectPolicy(dir, baseProject))
	older := baseProject
	older.Policy.Revision = 2
	if err := StoreProjectPolicy(dir, older); err == nil {
		t.Fatal("StoreProjectPolicy accepted backward revision")
	}
	got, ok, err := config.ReadPolicy(dir, "project-a")
	if err != nil || !ok || got.Revision != 3 {
		t.Fatalf("after rejected backward write: %+v, ok=%v, err=%v", got, ok, err)
	}

	globalPol := config.Policy{
		Mode: config.ModeGlobal, ProjectID: "project-a", OrganizationID: "acme", AuthURL: authURL,
		Revision: 4, Repositories: []string{"github.com/acme/api"}, FetchedAt: now,
	}
	st, err := Create(dir, "default", testAccount, func(s *State) error {
		_, err := s.Select(baseProject)
		return err
	})
	must(t, err)
	enrID := st.Projects[0].EnrollmentID
	committed, err := Update(dir, "default", st.Expect(), func(s *State) error {
		_, err := s.ApplyRefresh(Refresh{EnrollmentID: enrID, Epoch: 0, Policy: &globalPol, At: now})
		return err
	})
	must(t, err)
	must(t, StoreProjectPolicy(dir, *committed.project(enrID)))
	got, ok, err = config.ReadPolicy(dir, "project-a")
	if err != nil || !ok || got.Mode != config.ModeRepo || len(got.Repositories) != 0 || got.Revision != 4 || committed.project(enrID).Policy.Mode != got.Mode {
		t.Fatalf("non-personal global stored unsanitized: file=%+v state=%+v, ok=%v, err=%v", got, committed.project(enrID).Policy, ok, err)
	}

	unsanitized := baseProject
	unsanitized.Policy = globalPol
	unsanitized.Policy.Revision = 5
	must(t, StoreProjectPolicy(dir, unsanitized))
	got, ok, err = config.ReadPolicy(dir, "project-a")
	if err != nil || !ok || got.Mode != config.ModeRepo || len(got.Repositories) != 0 || got.Revision != 5 {
		t.Fatalf("direct non-personal global stored unsanitized: %+v, ok=%v, err=%v", got, ok, err)
	}

	personalGlobal := Project{
		ProjectID: "personal-project", OrganizationID: "personal-org", AuthURL: authURL, Personal: true,
		Policy: config.Policy{Mode: config.ModeGlobal, ProjectID: "personal-project", OrganizationID: "personal-org", AuthURL: authURL, Revision: 1, FetchedAt: now},
	}
	must(t, StoreProjectPolicy(dir, personalGlobal))
	got, ok, err = config.ReadPolicy(dir, "personal-project")
	if err != nil || !ok || got.Mode != config.ModeGlobal {
		t.Fatalf("personal global stored wrong mode: %+v, ok=%v, err=%v", got, ok, err)
	}
}

func TestRefusedAtPreservedAcrossRefusalReasons(t *testing.T) {
	t.Parallel()
	s := fixture(t, project("acme", "acme-platform", "github.com/acme/*"))
	id := enrollment(t, s, "acme-platform")
	t1 := now.Add(time.Minute)
	t2 := now.Add(2 * time.Hour)
	t3 := now.Add(3 * time.Hour)

	if _, err := s.ApplyRefresh(Refresh{EnrollmentID: id, Epoch: 0, Failure: Terminal, At: t1}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApplyRefresh(Refresh{EnrollmentID: id, Epoch: 1, Failure: Terminal, At: t1}); err != nil {
		t.Fatal(err)
	}
	if !s.project(id).RefusedAt.Equal(t1) {
		t.Fatalf("initial RefusedAt = %v, want %v", s.project(id).RefusedAt, t1)
	}
	if changed, err := s.ApplyRefresh(Refresh{EnrollmentID: id, Epoch: 2, Failure: OrgAccessLost, At: t2}); err != nil || !changed {
		t.Fatalf("OrgAccessLost on Refused: changed=%v err=%v", changed, err)
	}
	if tm := s.project(id); !tm.RefusedAt.Equal(t1) || tm.Epoch != 3 || tm.LastError != OrgAccessLost {
		t.Fatalf("after OrgAccessLost on Refused: %+v", tm)
	}
	if changed, err := s.ApplyRefresh(Refresh{EnrollmentID: id, Epoch: 3, Failure: Terminal, At: t3}); err != nil || !changed {
		t.Fatalf("Terminal on OrgAccessLost: changed=%v err=%v", changed, err)
	}
	if tm := s.project(id); !tm.RefusedAt.Equal(t1) || tm.Epoch != 4 || tm.LastError != Terminal {
		t.Fatalf("after Terminal on OrgAccessLost: %+v", tm)
	}
}

func TestConsentGenerationAndExpectConsent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pol := func(rev int64) config.Policy {
		return config.Policy{Mode: config.ModeRepo, ProjectID: "acme-platform", OrganizationID: "acme", AuthURL: authURL, Revision: rev, FetchedAt: now}
	}
	var enrID string
	st, err := Create(dir, "default", testAccount, func(s *State) error {
		var selErr error
		enrID, selErr = s.Select(Project{OrganizationID: "acme", AuthURL: authURL, ProjectID: "acme-platform", Policy: pol(1)})
		return selErr
	})
	must(t, err)
	if st.Generation != 1 || st.ConsentGeneration != 1 {
		t.Fatalf("after Create: gen=%d consent=%d", st.Generation, st.ConsentGeneration)
	}

	p2 := pol(2)
	refreshed, err := Update(dir, "default", Expect{Account: testAccount}, func(s *State) error {
		_, err := s.ApplyRefresh(Refresh{EnrollmentID: enrID, Epoch: 0, Policy: &p2, At: now})
		return err
	})
	must(t, err)
	if refreshed.Generation != 2 || refreshed.ConsentGeneration != 1 {
		t.Fatalf("after refresh: gen=%d consent=%d, want 2, 1", refreshed.Generation, refreshed.ConsentGeneration)
	}

	if _, err := Update(dir, "default", st.Expect(), func(s *State) error {
		return enroll(s, "acme", "acme-api")
	}); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("stale exact Expect: got %v, want ErrStaleGeneration", err)
	}
	bound, err := Update(dir, "default", st.ExpectConsent(), func(s *State) error {
		return enroll(s, "acme", "acme-api")
	})
	must(t, err)
	if bound.Generation != 3 || bound.ConsentGeneration != 2 {
		t.Fatalf("after Select: gen=%d consent=%d, want 3, 2", bound.Generation, bound.ConsentGeneration)
	}

	if _, err := Update(dir, "default", st.ExpectConsent(), func(s *State) error {
		return enroll(s, "acme", "acme-other")
	}); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("stale ExpectConsent after Select: got %v, want ErrStaleGeneration", err)
	}

	orgLost, err := Update(dir, "default", Expect{Account: testAccount}, func(s *State) error {
		s.ApplyOrgAccessLost("acme", authURL, map[string]int64{enrID: 1}, now)
		return nil
	})
	must(t, err)
	if orgLost.Generation != 4 || orgLost.ConsentGeneration != 2 {
		t.Fatalf("after ApplyOrgAccessLost: gen=%d consent=%d, want 4, 2", orgLost.Generation, orgLost.ConsentGeneration)
	}

	deselected, err := Update(dir, "default", bound.ExpectConsent(), func(s *State) error {
		s.Deselect(enrID)
		return nil
	})
	must(t, err)
	if deselected.ConsentGeneration != 3 {
		t.Fatalf("after Deselect: consent=%d, want 3", deselected.ConsentGeneration)
	}
	replaced, err := Replace(dir, "default", nil, testAccount, func(s *State) error { return nil })
	must(t, err)
	if replaced.ConsentGeneration != 4 {
		t.Fatalf("after Replace: consent=%d, want 4", replaced.ConsentGeneration)
	}

	g := int64(2)
	if _, err := Update(dir, "default", Expect{Account: testAccount, ConsentGeneration: &g}, func(s *State) error {
		return nil
	}); err == nil {
		t.Fatal("Expect with ConsentGeneration and empty StateID succeeded")
	}
}

func TestProjectReturnsDefensiveCopy(t *testing.T) {
	t.Parallel()
	s := fixture(t, project("acme", "acme-platform", "github.com/acme/api"))
	id := enrollment(t, s, "acme-platform")
	if _, ok := s.Project("missing"); ok {
		t.Fatal("Project(missing) returned ok=true")
	}
	cp, ok := s.Project(id)
	if !ok {
		t.Fatalf("Project(%s) returned ok=false", id)
	}
	cp.Policy.Repositories[0] = "github.com/mutated/repo"
	cp.Refusals = 99
	fresh, _ := s.Project(id)
	if fresh.Policy.Repositories[0] != "github.com/acme/api" || fresh.Refusals != 0 {
		t.Fatalf("State.Project aliased internal state: %+v", fresh)
	}
}

func TestDeleteCorruptAndReplaceCorruptUnderLock(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	if err := DeleteCorrupt(dir, "default"); !errors.Is(err, ErrNoState) {
		t.Fatalf("DeleteCorrupt absent = %v, want ErrNoState", err)
	}
	if _, err := ReplaceCorrupt(dir, "default", testAccount, func(*State) error { return nil }); !errors.Is(err, ErrNoState) {
		t.Fatalf("ReplaceCorrupt absent = %v, want ErrNoState", err)
	}

	st, err := Create(dir, "default", testAccount, func(s *State) error {
		return enroll(s, "acme", "acme-api")
	})
	must(t, err)
	if err := DeleteCorrupt(dir, "default"); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("DeleteCorrupt on valid state = %v, want ErrStaleGeneration", err)
	}
	if _, err := ReplaceCorrupt(dir, "default", bobAccount, func(*State) error { return nil }); !errors.Is(err, ErrStateExists) {
		t.Fatalf("ReplaceCorrupt on valid state = %v, want ErrStateExists", err)
	}
	still, ok, err := Load(dir, "default")
	if err != nil || !ok || still.StateID != st.StateID || still.Account != testAccount {
		t.Fatalf("valid state altered by corrupt helpers: %+v ok=%v err=%v", still, ok, err)
	}

	path, err := StatePath(dir, "default")
	must(t, err)
	must(t, os.WriteFile(path, []byte("{corrupt"), 0o600))
	repaired, err := ReplaceCorrupt(dir, "default", bobAccount, func(s *State) error {
		return enroll(s, "bobco", "bob-app")
	})
	must(t, err)
	if repaired.Account != bobAccount || repaired.Generation != 1 || len(repaired.Projects) != 1 || repaired.Projects[0].OrganizationID != "bobco" {
		t.Fatalf("repaired = %+v", repaired)
	}

	must(t, os.WriteFile(path, []byte("{corrupt-again"), 0o600))
	must(t, DeleteCorrupt(dir, "default"))
	if _, ok, err := Load(dir, "default"); err != nil || ok {
		t.Fatalf("corrupt file survived DeleteCorrupt: ok=%v err=%v", ok, err)
	}
}

func enroll(s *State, org, id string) error {
	_, err := s.Select(project(org, id))
	return err
}

func TestAnAccountKeepsItsEnrollmentAcrossAnotherAccountsState(t *testing.T) {
	t.Parallel()
	const carolAccount = "00112233445566ff"
	dir := t.TempDir()
	switchTo := func(account string, p Project) Project {
		t.Helper()
		s, err := Replace(dir, "default", nil, account, func(s *State) error {
			_, err := s.Select(p)
			return err
		})
		must(t, err)
		return s.Projects[0]
	}
	acme, other := project("acme", "acme-platform"), project("acme", "acme-other")
	acme.Policy.Revision = 2

	alice := switchTo(testAccount, acme)
	refreshed, err := Update(dir, "default", Expect{Account: testAccount}, func(s *State) error {
		_, err := s.ApplyRefresh(Refresh{EnrollmentID: alice.EnrollmentID, Epoch: alice.Epoch, Failure: SignIn, At: now})
		return err
	})
	must(t, err)

	bob := switchTo(bobAccount, acme)
	if bob.EnrollmentID == alice.EnrollmentID {
		t.Fatal("bob took over alice's enrollment in the project they share")
	}
	if carol := switchTo(carolAccount, acme); carol.EnrollmentID == alice.EnrollmentID || carol.EnrollmentID == bob.EnrollmentID {
		t.Fatal("carol took over an earlier account's enrollment")
	}
	older := acme
	older.Policy.Revision = 1
	if _, err := Replace(dir, "default", nil, testAccount, func(s *State) error {
		_, err := s.Select(older)
		return err
	}); err == nil {
		t.Fatal("alice's enrollment came back under an older policy than the one it was queued under")
	}
	back := switchTo(testAccount, acme)
	if back.EnrollmentID != alice.EnrollmentID {
		t.Fatal("alice came back to her project under another enrollment, so what she queued has no destination")
	}
	if back.Epoch <= refreshed.Projects[0].Epoch || back.SignInNeeded {
		t.Fatalf("alice's project came back at epoch %d after %d (sign-in needed %v); a refresh from before the switch would apply",
			back.Epoch, refreshed.Projects[0].Epoch, back.SignInNeeded)
	}
	if again := switchTo(bobAccount, acme); again.EnrollmentID != bob.EnrollmentID {
		t.Fatal("bob came back to his project under another enrollment")
	}

	if moved := switchTo(testAccount, other); moved.EnrollmentID == alice.EnrollmentID {
		t.Fatal("alice's other project took over the enrollment of the one she left")
	}
	switchTo(bobAccount, acme)
	switchTo(testAccount, other)
	if reselected := switchTo(testAccount, acme); reselected.EnrollmentID == alice.EnrollmentID {
		t.Fatal("alice deselected the project, yet selecting it again revived the enrollment")
	}
}

func TestAnOlderTermaWritingBetweenSwitchesCostsTheReturningEnrollment(t *testing.T) {
	t.Parallel()
	for name, olderWrites := range map[string]bool{"current terma throughout": false, "older terma refreshes the policy": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			switchTo := func(account string) Project {
				t.Helper()
				s, err := Replace(dir, "default", nil, account, func(s *State) error { return enroll(s, "acme", "acme-platform") })
				must(t, err)
				return s.Projects[0]
			}
			alice, bob := switchTo(testAccount), switchTo(bobAccount)
			if olderWrites {
				path, err := StatePath(dir, "default")
				must(t, err)
				b, err := os.ReadFile(path)
				must(t, err)
				var raw map[string]json.RawMessage
				must(t, json.Unmarshal(b, &raw))
				if raw["departed"] == nil {
					t.Fatal("the state records no departed account for an older terma to drop")
				}
				delete(raw, "departed")
				b, err = json.Marshal(raw)
				must(t, err)
				must(t, os.WriteFile(path, b, 0o600))
			}
			back := switchTo(testAccount)
			if kept := back.EnrollmentID == alice.EnrollmentID; kept == olderWrites {
				t.Fatalf("alice's enrollment kept = %v", kept)
			}
			if back.EnrollmentID == bob.EnrollmentID {
				t.Fatal("alice took over bob's enrollment")
			}
		})
	}
}
