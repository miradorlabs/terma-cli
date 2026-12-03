package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/policy"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

const (
	testAuthURL = "https://auth.example"
	testOTLPURL = "https://otlp.example"
	testOrgA    = "org-a"
	testOrgB    = "org-b"
)

func testAccount(user string) string { return auth.AccountKey(testAuthURL, user) }

func activeProject(enrollment, projectID, orgID string, personal bool, now time.Time, repos ...string) routing.Project {
	pol := config.Policy{
		Mode:           config.ModeRepo,
		ProjectID:      projectID,
		OrganizationID: orgID,
		AuthURL:        testAuthURL,
		Revision:       1,
		FetchedAt:      now,
	}
	pol.Repositories = append(pol.Repositories, repos...)
	if personal {
		pol.Mode = config.ModeGlobal
		pol.DefaultProjectID = projectID
	}
	return routing.Project{
		EnrollmentID:   enrollment,
		ProjectID:      projectID,
		OrganizationID: orgID,
		AuthURL:        testAuthURL,
		Personal:       personal,
		Epoch:          1,
		Policy:         pol,
	}
}

func writeRoutingState(t *testing.T, stateDir string, st routing.State) routing.State {
	t.Helper()
	saved, err := routing.Replace(stateDir, st.Profile, nil, st.Account, func(s *routing.State) error {
		s.Projects = st.Projects
		return nil
	})
	if err != nil {
		t.Fatalf("routing.Replace: %v", err)
	}
	return saved
}

func setupProfileDir(t *testing.T, dir, profile string, harnesses []string) {
	t.Helper()
	if err := config.UpdateProfile(dir, profile, func(p *config.Profile) {
		p.Harnesses = harnesses
	}); err != nil {
		t.Fatalf("UpdateProfile: %v", err)
	}
}

func TestRunInfoRecordsRouting(t *testing.T) {
	t.Parallel()
	stateDir, dir, _ := setUpRelay(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	c := runConfig(stateDir, time.Hour, nil)
	done := make(chan error, 1)
	go func() { _, err := Run(ctx, c); done <- err }()

	for {
		if _, err := os.Stat(filepath.Join(dir, RunFile)); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("relay exited before writing RunFile: %v", err)
		case <-ctx.Done():
			t.Fatal("relay never wrote RunFile")
		case <-time.After(10 * time.Millisecond):
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, RunFile))
	if err != nil {
		t.Fatal(err)
	}
	var fromDisk RunInfo
	if err := json.Unmarshal(raw, &fromDisk); err != nil || !fromDisk.Routing {
		t.Fatalf("run.json = %s, parsed %+v, err %v; want Routing=true", raw, fromDisk, err)
	}
	info, ok := RunningRelay(dir)
	if !ok || !info.Routing {
		t.Fatalf("RunningRelay = %+v, %v; want ok=true, Routing=true", info, ok)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestProjectRefresherAccountIntervalsCASAndOrgAccessLost(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	cfgDir := t.TempDir()
	now := time.Now().UTC().Truncate(time.Second)
	alice := testAccount("alice")
	bob := testAccount("bob")

	t1 := activeProject("e1", "project-1", testOrgA, false, now.Add(-2*time.Minute), "github.com/a/r1")
	t2 := activeProject("e2", "project-2", testOrgA, false, now.Add(-2*time.Minute), "github.com/a/r2")
	t3 := activeProject("e3", "project-3", testOrgB, false, now.Add(-2*time.Minute), "github.com/b/r3")
	tRef := activeProject("e-ref", "project-ref", testOrgB, false, now.Add(-time.Hour), "github.com/b/ref")
	tRef.Refusals = 2
	tRef.RefusedAt = now.Add(-3 * time.Hour)

	writeRoutingState(t, stateDir, routing.State{
		Profile:    "default",
		Account:    alice,
		Generation: 1,
		Projects:   []routing.Project{t1, t2, t3, tRef},
	})

	cfg := &config.Config{Dir: cfgDir, StateDir: stateDir, ProfileName: "default", AuthURL: testAuthURL, Account: bob}
	var fetched atomic.Int32
	var changed []string
	var changeMu sync.Mutex
	var fetchFn func(context.Context, *config.Config, string, routing.Project) (routing.Refresh, error)

	d := Deps{
		LoadConfig: func() (*config.Config, error) { return cfg, nil },
		RefreshProject: func(ctx context.Context, c *config.Config, acct string, tm routing.Project) (routing.Refresh, error) {
			fetched.Add(1)
			return fetchFn(ctx, c, acct, tm)
		},
	}
	ref := d.ProjectRefresher(func(ids ...string) {
		changeMu.Lock()
		changed = append(changed, ids...)
		changeMu.Unlock()
	})

	if got := ref.Projects(); len(got) != 0 {
		t.Fatalf("Projects on account mismatch = %v, want empty", got)
	}
	if err := ref.Refresh(t.Context(), "e1"); err != nil || fetched.Load() != 0 {
		t.Fatalf("Refresh on account mismatch called fetch (%d, %v)", fetched.Load(), err)
	}

	cfg.Account = alice
	if got := ref.Projects(); !slices.Equal(got, []string{"e1", "e2", "e3", "e-ref"}) {
		t.Fatalf("Projects = %v", got)
	}
	if got := ref.Every("e1"); got != PolicyRefreshInterval {
		t.Fatalf("Every(active) = %v, want %v", got, PolicyRefreshInterval)
	}
	if got := ref.Every("e-ref"); got != RefusedRecheck {
		t.Fatalf("Every(refused) = %v, want %v", got, RefusedRecheck)
	}
	if !ref.Fetched("e-ref").Equal(tRef.RefusedAt) {
		t.Fatalf("Fetched(refused) = %v, want %v", ref.Fetched("e-ref"), tRef.RefusedAt)
	}

	fetchFn = func(_ context.Context, _ *config.Config, _ string, tm routing.Project) (routing.Refresh, error) {
		return routing.Refresh{
			EnrollmentID: tm.EnrollmentID, Epoch: tm.Epoch,
			Failure: routing.Transient, At: now,
		}, policy.ErrOtherEnvironment
	}
	if err := ref.Refresh(t.Context(), "e1"); !errors.Is(err, policy.ErrOtherEnvironment) {
		t.Fatalf("other-env err = %v, want ErrOtherEnvironment", err)
	}
	st, _, _ := routing.Load(stateDir, "default")
	got1, _ := st.Project("e1")
	if got1.LastError != routing.Transient || got1.Epoch != 1 || got1.StateAt(now) != routing.Active {
		t.Fatalf("after other-env transient: %+v", got1)
	}
	if len(changed) != 0 {
		t.Fatalf("transient error unexpectedly fired onChange: %v", changed)
	}

	stalePol := got1.Policy
	stalePol.Revision = 99
	stalePol.FetchedAt = now.Add(time.Minute)
	fetchFn = func(_ context.Context, _ *config.Config, _ string, tm routing.Project) (routing.Refresh, error) {
		_, uerr := routing.Update(stateDir, "default", routing.Expect{Account: alice}, func(s *routing.State) error {
			p := tm.Policy
			p.Revision = 2
			p.FetchedAt = now
			_, err := s.ApplyRefresh(routing.Refresh{EnrollmentID: tm.EnrollmentID, Epoch: tm.Epoch, Policy: &p, At: now})
			return err
		})
		if uerr != nil {
			t.Fatalf("concurrent update: %v", uerr)
		}
		return routing.Refresh{EnrollmentID: tm.EnrollmentID, Epoch: tm.Epoch, Policy: &stalePol, At: now}, nil
	}
	if err := ref.Refresh(t.Context(), "e1"); err != nil {
		t.Fatalf("stale-epoch refresh err: %v", err)
	}
	if _, ok, _ := config.ReadPolicy(stateDir, "project-1"); ok {
		t.Fatal("StoreProjectPolicy wrote policy file despite stale-epoch CAS rejection")
	}
	if len(changed) != 0 {
		t.Fatalf("stale-epoch refresh fired onChange: %v", changed)
	}

	fetchFn = func(_ context.Context, _ *config.Config, _ string, tm routing.Project) (routing.Refresh, error) {
		p := tm.Policy
		p.Revision = 3
		p.FetchedAt = now.Add(2 * time.Minute)
		return routing.Refresh{EnrollmentID: tm.EnrollmentID, Epoch: tm.Epoch, Policy: &p, At: now}, nil
	}
	if err := ref.Refresh(t.Context(), "e1"); err != nil {
		t.Fatalf("clean refresh err: %v", err)
	}
	stored, ok, err := config.ReadPolicy(stateDir, "project-1")
	if err != nil || !ok || stored.Revision != 3 {
		t.Fatalf("stored policy = %+v, ok=%v, err=%v; want Revision=3", stored, ok, err)
	}
	if !slices.Equal(changed, []string{"e1"}) {
		t.Fatalf("onChange = %v, want [e1]", changed)
	}
	changed = nil

	fetchFn = func(_ context.Context, _ *config.Config, _ string, tm routing.Project) (routing.Refresh, error) {
		_, uerr := routing.Update(stateDir, "default", routing.Expect{Account: alice}, func(s *routing.State) error {
			e2, _ := s.Project("e2")
			p := e2.Policy
			p.Revision = 5
			p.FetchedAt = now.Add(3 * time.Minute)
			_, err := s.ApplyRefresh(routing.Refresh{EnrollmentID: "e2", Epoch: e2.Epoch, Policy: &p, At: now})
			return err
		})
		if uerr != nil {
			t.Fatalf("concurrent e2 refresh: %v", uerr)
		}
		return routing.Refresh{EnrollmentID: tm.EnrollmentID, Epoch: tm.Epoch, Failure: routing.OrgAccessLost, At: now}, nil
	}
	if err := ref.Refresh(t.Context(), "e1"); err != nil {
		t.Fatalf("org access lost refresh err: %v", err)
	}
	st, _, _ = routing.Load(stateDir, "default")
	got1, _ = st.Project("e1")
	got2, _ := st.Project("e2")
	got3, _ := st.Project("e3")
	if got1.StateAt(now) != routing.Refused || got1.LastError != routing.OrgAccessLost {
		t.Fatalf("e1 = %+v; want Refused(OrgAccessLost)", got1)
	}
	if got2.StateAt(now) != routing.Active || got2.Policy.Revision != 5 {
		t.Fatalf("newer-epoch sibling e2 was wrongly refused: %+v", got2)
	}
	if got3.StateAt(now) != routing.Active {
		t.Fatalf("other-org e3 was wrongly refused: %+v", got3)
	}
	if !slices.Equal(changed, []string{"e1"}) {
		t.Fatalf("OrgAccessLost onChange = %v, want [e1]", changed)
	}
}

func TestBindProjectsNudgeCoalescesAndInvalidates(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	cfgDir := t.TempDir()
	now := time.Now().UTC().Truncate(time.Second)
	alice := testAccount("alice")
	t1 := activeProject("e1", "project-1", testOrgA, false, now, "github.com/a/r1")
	writeRoutingState(t, stateDir, routing.State{Profile: "default", Account: alice, Generation: 1, Projects: []routing.Project{t1}})

	cfg := &config.Config{Dir: cfgDir, StateDir: stateDir, ProfileName: "default", AuthURL: testAuthURL, Account: alice}
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	secondDone := make(chan struct{})
	var calls atomic.Int32

	d := Deps{
		LoadConfig: func() (*config.Config, error) { return cfg, nil },
		RefreshProject: func(_ context.Context, _ *config.Config, _ string, tm routing.Project) (routing.Refresh, error) {
			n := calls.Add(1)
			if n == 1 {
				close(firstStarted)
				<-releaseFirst
			}
			p := tm.Policy
			p.Revision = int64(n) + 1
			p.FetchedAt = now.Add(time.Duration(n) * time.Minute)
			if n == 2 {
				defer close(secondDone)
			}
			return routing.Refresh{EnrollmentID: tm.EnrollmentID, Epoch: tm.Epoch, Policy: &p, At: now}, nil
		},
	}
	var opts relay.Options
	worker, _ := BindProjects(d, cfg, &opts)
	if opts.Router == nil || opts.NudgeRefresh == nil {
		t.Fatal("BindProjects did not wire Router and NudgeRefresh")
	}
	if got := opts.Router.Recheck("e1", alice).Generation(); got != 1 {
		t.Fatalf("initial generation = %d, want 1", got)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker(ctx)
	}()

	opts.NudgeRefresh("e1")
	select {
	case <-firstStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("first nudged refresh did not start")
	}
	opts.NudgeRefresh("e1")
	opts.NudgeRefresh("e1")
	opts.NudgeRefresh("e1")
	close(releaseFirst)

	select {
	case <-secondDone:
	case <-time.After(3 * time.Second):
		t.Fatal("coalesced follow-up refresh did not run")
	}
	deadline := time.Now().Add(2 * time.Second)
	for opts.Router.Recheck("e1", alice).Generation() < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done

	if got := calls.Load(); got != 2 {
		t.Fatalf("refresh calls = %d, want 2 (1 initial + 1 coalesced)", got)
	}
	if got := opts.Router.Recheck("e1", alice).Generation(); got != 3 {
		t.Fatalf("generation after invalidated refresh = %d, want 3", got)
	}
}

func TestProjectsActiveRouteAndResolve(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	cfgDir := t.TempDir()
	now := time.Now().UTC().Truncate(time.Second)
	alice := testAccount("alice")
	setupProfileDir(t, cfgDir, "default", []string{"claude"})

	cfg := &config.Config{
		Dir: cfgDir, StateDir: stateDir, ProfileName: "default",
		AuthURL: testAuthURL, OTLPURL: testOTLPURL, Account: alice,
	}
	projects := NewProjects(cfg, ProjectsDeps{
		Now:       func() time.Time { return now },
		AgentName: func(tool string) string { return tool },
		User: func(_ *config.Config, _ routing.Project, _ string) string {
			return "alice"
		},
	})

	if !projects.Active() {
		t.Fatal("Active() = false without routing file; must fail closed")
	}
	if got := projects.Route(relay.Record{Account: alice}); got.Outcome != relay.Hold || got.Why != relay.WhyNoState {
		t.Fatalf("Route on missing file = %+v, want Hold(WhyNoState)", got)
	}

	path, err := routing.StatePath(stateDir, "default")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	projects.Invalidate()
	if !projects.Active() {
		t.Fatal("Active() = false on corrupt routing file; must fail closed")
	}
	if got := projects.Route(relay.Record{Account: alice}); got.Outcome != relay.Hold || got.Why != relay.WhyNoState {
		t.Fatalf("Route on corrupt file = %+v, want Hold(WhyNoState)", got)
	}

	tm := activeProject("e1", "project-1", testOrgA, false, now, "github.com/a/r1")
	saved := writeRoutingState(t, stateDir, routing.State{Profile: "default", Account: alice, Projects: []routing.Project{tm}})
	projects.Invalidate()
	rec := relay.Record{
		Session: "sess-1", Account: alice, Placed: true,
		Placement: claim.Claim{Profile: "default", Account: alice, Kind: claim.KindRepository, Repository: config.Repository{Origin: "github.com/a/r1"}},
		At:        now.Add(-3 * time.Minute), EndAt: now.Add(-time.Minute),
	}
	routed := projects.Route(rec)
	if routed.Outcome != relay.Send || routed.Queued.Enrollment != "e1" || routed.Queued.Account != alice {
		t.Fatalf("Route = %+v, want Send(e1, alice)", routed)
	}
	rc := projects.Recheck("e1", alice)
	if rc.Generation() != saved.Generation {
		t.Fatalf("Recheck.Generation = %d, want %d", rc.Generation(), saved.Generation)
	}
	if ver := rc.Entry(routed.Queued); ver.Verdict != relay.SendNow {
		t.Fatalf("Recheck = %+v, want SendNow", ver)
	}
	stale := rec
	stale.Placement.Kind, stale.Placement.Repository = "mixed", config.Repository{}
	if got := projects.Route(stale); got.Outcome != relay.Hold {
		t.Fatalf("Route of a stale mixed claim = %+v, want Hold", got)
	}
	poisoned := rec
	poisoned.Placement.Kind = "mixed"
	poisoned.Placement.Remote = "https://github.com/a/r1"
	if got := projects.Route(poisoned); got.Outcome != relay.Hold {
		t.Fatalf("Route of a poisoned legacy mixed claim = %+v, want Hold", got)
	}
	legacy := rec
	legacy.Placement.Kind = ""
	if got := projects.Route(legacy); got.Outcome != relay.Send || got.Queued.Enrollment != "e1" {
		t.Fatalf("Route of a legacy kindless claim = %+v, want Send(e1)", got)
	}

	pol, err := projects.Resolve("e1", "claude", alice)
	if err != nil {
		t.Fatalf("user Resolve: %v", err)
	}
	if pol.Key != "" || pol.User != "alice" || pol.UserAccount != alice || pol.Account != alice {
		t.Fatalf("user Resolve policy = %+v", pol)
	}
	if _, err := projects.Resolve("e1", "claude", testAccount("bob")); err == nil {
		t.Fatal("Resolve succeeded for wrong account")
	}

	srvDir := t.TempDir()
	srvState := t.TempDir()
	setupProfileDir(t, srvDir, "default", []string{"claude"})
	if err := keystore.Set(srvDir, "project-srv", mintedKey, keystore.Hosts{OTLP: testOTLPURL, API: testAuthURL}); err != nil {
		t.Fatal(err)
	}
	srvProject := activeProject("e-srv", "project-srv", testOrgA, false, now, "github.com/a/r1")
	writeRoutingState(t, srvState, routing.State{Profile: "default", Account: sendas.NoPersonLane, Generation: 1, Projects: []routing.Project{srvProject}})

	srvCfg := &config.Config{
		Dir: srvDir, StateDir: srvState, ProfileName: "default",
		AuthURL: testAuthURL, OTLPURL: testOTLPURL,
		ServerKeySignIn: true, Project: "project-srv", ServerKeyAuthURL: testAuthURL,
	}
	srvProjects := NewProjects(srvCfg, ProjectsDeps{Now: func() time.Time { return now }, AgentName: func(s string) string { return s }})
	srvPol, err := srvProjects.Resolve("e-srv", "claude", sendas.NoPersonLane)
	if err != nil {
		t.Fatalf("server-key Resolve: %v", err)
	}
	if srvPol.Key != mintedKey || srvPol.User != "" || srvPol.Account != sendas.NoPersonLane {
		t.Fatalf("server-key Resolve policy = %+v", srvPol)
	}
	badAuthCfg := *srvCfg
	badAuthCfg.ServerKeyAuthURL = "https://other.example"
	badAuthProjects := NewProjects(&badAuthCfg, ProjectsDeps{Now: func() time.Time { return now }})
	if _, err := badAuthProjects.Resolve("e-srv", "claude", sendas.NoPersonLane); err == nil {
		t.Fatal("server-key Resolve succeeded with mismatched ServerKeyAuthURL")
	}
	badProjectCfg := *srvCfg
	badProjectCfg.Project = "project-other"
	badProjectProjects := NewProjects(&badProjectCfg, ProjectsDeps{Now: func() time.Time { return now }})
	if _, err := badProjectProjects.Resolve("e-srv", "claude", sendas.NoPersonLane); err == nil {
		t.Fatal("server-key Resolve succeeded with mismatched cfg.Project")
	}
}

type fakeSignIn struct {
	account string
	tokenFn func(ctx context.Context, account string) (string, error)
	refused atomic.Int32
	retired atomic.Int32
}

func (f *fakeSignIn) Account() string        { return f.account }
func (f *fakeSignIn) Lane() (string, uint64) { return f.account, 1 }
func (f *fakeSignIn) Token(ctx context.Context, account string) (string, error) {
	if f.tokenFn != nil {
		return f.tokenFn(ctx, account)
	}
	if account != f.account {
		return "", nil
	}
	return "tok-" + account, nil
}
func (f *fakeSignIn) Refused(context.Context, string) { f.refused.Add(1) }
func (f *fakeSignIn) Retired(string)                  { f.retired.Add(1) }

type sessionCorrelator struct{}

func (sessionCorrelator) Correlation() shape.Correlation {
	return shape.Correlation{SessionKeys: []shape.SessionKey{shape.SessionID}}
}

func sessionLogBytes(t *testing.T, session, body string, at time.Time) []byte {
	t.Helper()
	b, err := proto.Marshal(&logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{{
			Key:   "session.id",
			Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: session}},
		}}},
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{
			TimeUnixNano: uint64(at.UnixNano()),
			Body:         &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: body}},
		}}}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestProjectsRouteRejectsForeignPlacementAccount(t *testing.T) {
	t.Parallel()
	stateDir, cfgDir := t.TempDir(), t.TempDir()
	now := time.Now().UTC().Truncate(time.Second)
	alice, bob := testAccount("alice"), testAccount("bob")
	setupProfileDir(t, cfgDir, "default", []string{"claude"})

	tm := activeProject("e-bob", "project-bob", testOrgA, false, now, "github.com/a/r1")
	writeRoutingState(t, stateDir, routing.State{
		Profile:  "default",
		Account:  bob,
		Projects: []routing.Project{tm},
	})
	cfg := &config.Config{Dir: cfgDir, StateDir: stateDir, ProfileName: "default", AuthURL: testAuthURL, OTLPURL: testOTLPURL, Account: bob}
	projects := NewProjects(cfg, ProjectsDeps{Now: func() time.Time { return now }})

	for name, claimAcct := range map[string]string{"foreign_alice": alice, "empty_account": ""} {
		got := projects.Route(relay.Record{
			Session: "s1", Account: bob, Placed: true, At: now, EndAt: now,
			Placement: claim.Claim{Profile: "default", Account: claimAcct, Kind: claim.KindRepository, Repository: config.Repository{Origin: "github.com/a/r1"}},
		})
		if got.Outcome != relay.Hold || got.Why != relay.WhyNoState {
			t.Fatalf("%s: Route = %+v, want Hold(WhyNoState)", name, got)
		}
	}
	ok := projects.Route(relay.Record{
		Session: "s1", Account: bob, Placed: true, At: now, EndAt: now,
		Placement: claim.Claim{Profile: "default", Account: bob, Kind: claim.KindRepository, Repository: config.Repository{Origin: "github.com/a/r1"}},
	})
	if ok.Outcome != relay.Send || ok.Queued.Enrollment != "e-bob" {
		t.Fatalf("bob placement Route = %+v, want Send(e-bob)", ok)
	}
}

func TestProjectsSendFenceReadsFreshStateWithoutInvalidate(t *testing.T) {
	t.Parallel()
	stateDir, cfgDir, outboxDir := t.TempDir(), t.TempDir(), t.TempDir()
	now := time.Now().UTC().Truncate(time.Second)
	alice := testAccount("alice")
	setupProfileDir(t, cfgDir, "default", []string{"claude"})

	var posts atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		posts.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()

	tm := activeProject("e1", "project-1", testOrgA, false, now, "github.com/a/r1")
	writeRoutingState(t, stateDir, routing.State{
		Profile:  "default",
		Account:  alice,
		Projects: []routing.Project{tm},
	})
	cfg := &config.Config{Dir: cfgDir, StateDir: stateDir, ProfileName: "default", AuthURL: testAuthURL, OTLPURL: up.URL, Account: alice}
	projects := NewProjects(cfg, ProjectsDeps{Now: func() time.Time { return now }, AgentName: func(s string) string { return s }})

	tokEntered := make(chan struct{})
	tokRelease := make(chan struct{})
	var tokOnce sync.Once
	si := &fakeSignIn{
		account: alice,
		tokenFn: func(_ context.Context, acct string) (string, error) {
			tokOnce.Do(func() { close(tokEntered) })
			<-tokRelease
			return "tok-" + acct, nil
		},
	}

	r := relay.New(relay.Options{
		Dir: outboxDir, Token: "relay-tok", SignIn: si, Router: projects,
		Correlators: []shape.Correlator{sessionCorrelator{}},
		Now:         func() time.Time { return now },
		Lookup: func(session string, _ time.Time) (claim.Claim, bool) {
			if session != "s-fence" {
				return claim.Claim{}, false
			}
			return claim.Claim{Profile: "default", Account: alice, Kind: claim.KindRepository, Tool: "claude", Repository: config.Repository{Origin: "github.com/a/r1"}}, true
		},
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); r.Run(ctx) }()
	defer func() { cancel(); <-done }()

	req := httptest.NewRequest(http.MethodPost, "/v1/logs", bytes.NewReader(sessionLogBytes(t, "s-fence", "hello", now)))
	req.Header.Set("Authorization", "Bearer relay-tok")
	req.Header.Set("Content-Type", "application/x-protobuf")
	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("ingest = %d", rec.Code)
	}

	select {
	case <-tokEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for projectSender to enter Token()")
	}
	if _, err := routing.Update(stateDir, "default", routing.Expect{Account: alice}, func(s *routing.State) error {
		s.Deselect("e1")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	close(tokRelease)

	deadline := time.Now().Add(3 * time.Second)
	for r.Stats().Snapshot().Counters["dropped.project_deselected.logs"] < 1 && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if posts.Load() != 0 {
		t.Fatalf("upstream received %d POSTs after concurrent CAS deselect, want 0", posts.Load())
	}
	if got := r.Stats().Snapshot().Counters["dropped.project_deselected.logs"]; got != 1 {
		t.Fatalf("dropped.project_deselected.logs = %d, want 1", got)
	}
}

func TestPolicyRefresherRecalculatesDeadlinesOnStateTransitions(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	now := time.Date(2026, 4, 20, 12, 0, 0, 0, time.UTC)
	getNow := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }

	everyMap := map[string]time.Duration{"e-sib": PolicyRefreshInterval}
	fetchedMap := map[string]time.Time{"e-sib": now}
	refreshes := make(chan string, 10)
	tickCh := make(chan time.Time, 1)

	ref := &PolicyRefresher{
		Interval: PolicyRefreshInterval,
		Discover: time.Second,
		Now:      getNow,
		After:    func(time.Duration) <-chan time.Time { return tickCh },
		Projects: func() []string { return []string{"e-sib"} },
		Every: func(project string) time.Duration {
			mu.Lock()
			defer mu.Unlock()
			return everyMap[project]
		},
		Fetched: func(project string) time.Time {
			mu.Lock()
			defer mu.Unlock()
			return fetchedMap[project]
		},
		Refresh: func(_ context.Context, project string) error {
			refreshes <- project
			return errors.New("transient")
		},
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); ref.Run(ctx) }()
	defer func() { cancel(); <-done }()

	tickCh <- getNow()
	time.Sleep(25 * time.Millisecond)
	mu.Lock()
	everyMap["e-sib"] = RefusedRecheck
	fetchedMap["e-sib"] = now
	mu.Unlock()

	advance(2 * time.Minute)
	tickCh <- getNow()
	select {
	case got := <-refreshes:
		t.Fatalf("refused sibling %q refreshed after 2m despite 24h RefusedRecheck", got)
	case <-time.After(80 * time.Millisecond):
	}

	mu.Lock()
	everyMap["e-sib"] = PolicyRefreshInterval
	fetchedMap["e-sib"] = now.Add(-2 * time.Minute)
	mu.Unlock()
	tickCh <- getNow()
	select {
	case <-refreshes:
	case <-time.After(2 * time.Second):
		t.Fatal("externally recovered Active project did not recalculate past 24h deadline")
	}

	time.Sleep(30 * time.Millisecond)
	tickCh <- getNow()
	select {
	case got := <-refreshes:
		t.Fatalf("failed refresh for %q spun immediately instead of throttling", got)
	case <-time.After(80 * time.Millisecond):
	}
}

func TestProjectsUserCacheScopedByAccount(t *testing.T) {
	t.Parallel()
	stateDir, cfgDir := t.TempDir(), t.TempDir()
	now := time.Now().UTC().Truncate(time.Second)
	alice, bob := testAccount("alice"), testAccount("bob")
	setupProfileDir(t, cfgDir, "default", []string{"claude"})

	var mu sync.Mutex
	curAcct, curUser := alice, "alice"
	cfg := &config.Config{Dir: cfgDir, StateDir: stateDir, ProfileName: "default", AuthURL: testAuthURL, OTLPURL: testOTLPURL, Account: alice}
	projects := NewProjects(cfg, ProjectsDeps{
		Now: func() time.Time { return now },
		Profile: func(string) (*config.Config, error) {
			mu.Lock()
			defer mu.Unlock()
			c := *cfg
			c.Account = curAcct
			return &c, nil
		},
		User: func(_ *config.Config, _ routing.Project, _ string) string {
			mu.Lock()
			defer mu.Unlock()
			return curUser
		},
	})

	tAlice := activeProject("e-a", "project-1", testOrgA, false, now, "github.com/a/r1")
	writeRoutingState(t, stateDir, routing.State{Profile: "default", Account: alice, Projects: []routing.Project{tAlice}})
	polA, err := projects.Resolve("e-a", "claude", alice)
	if err != nil || polA.User != "alice" || polA.UserAccount != alice {
		t.Fatalf("alice Resolve = %+v, %v", polA, err)
	}

	mu.Lock()
	curAcct, curUser = bob, "bob"
	mu.Unlock()
	tBob := activeProject("e-b", "project-1", testOrgA, false, now, "github.com/a/r1")
	writeRoutingState(t, stateDir, routing.State{Profile: "default", Account: bob, Projects: []routing.Project{tBob}})
	polB, err := projects.Resolve("e-b", "claude", bob)
	if err != nil || polB.User != "bob" || polB.UserAccount != bob {
		t.Fatalf("bob Resolve reused stale cache: %+v, %v", polB, err)
	}
}

func TestBindProjects403RefreshesCommitsRefusedAndPurgesQueue(t *testing.T) {
	t.Parallel()
	stateDir, cfgDir, outboxDir := t.TempDir(), t.TempDir(), t.TempDir()
	now := time.Now().UTC().Truncate(time.Second)
	alice := testAccount("alice")
	setupProfileDir(t, cfgDir, "default", []string{"claude"})

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code":7,"message":"denied","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"ORG_NOT_ACCESSIBLE"}]}`))
	}))
	defer up.Close()

	tm := activeProject("e-403", "project-403", testOrgA, false, now, "github.com/a/r1")
	writeRoutingState(t, stateDir, routing.State{
		Profile:  "default",
		Account:  alice,
		Projects: []routing.Project{tm},
	})
	cfg := &config.Config{Dir: cfgDir, StateDir: stateDir, ProfileName: "default", AuthURL: testAuthURL, OTLPURL: up.URL, Account: alice}

	var refreshed atomic.Int32
	d := Deps{
		LoadConfig: func() (*config.Config, error) { return cfg, nil },
		AgentName:  func(s string) string { return s },
		RefreshProject: func(_ context.Context, _ *config.Config, _ string, project routing.Project) (routing.Refresh, error) {
			refreshed.Add(1)
			return routing.Refresh{
				EnrollmentID: project.EnrollmentID, Epoch: project.Epoch,
				Failure: routing.OrgAccessLost, At: time.Now().UTC(),
			}, nil
		},
	}

	si := &fakeSignIn{account: alice}
	opts := relay.Options{
		Dir: outboxDir, Token: "relay-tok", SignIn: si,
		Correlators: []shape.Correlator{sessionCorrelator{}},
		Lookup: func(session string, _ time.Time) (claim.Claim, bool) {
			if session != "s-403" {
				return claim.Claim{}, false
			}
			return claim.Claim{Profile: "default", Account: alice, Kind: claim.KindRepository, Tool: "claude", Repository: config.Repository{Origin: "github.com/a/r1"}}, true
		},
	}
	worker, onRelay := BindProjects(d, cfg, &opts)
	r := relay.New(opts)
	onRelay(r)

	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	wg.Go(func() { worker(ctx) })
	wg.Go(func() { r.Run(ctx) })
	defer func() { cancel(); wg.Wait() }()

	req := httptest.NewRequest(http.MethodPost, "/v1/logs", bytes.NewReader(sessionLogBytes(t, "s-403", "hello", now)))
	req.Header.Set("Authorization", "Bearer relay-tok")
	req.Header.Set("Content-Type", "application/x-protobuf")
	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("ingest = %d", rec.Code)
	}

	deadline := time.Now().Add(5 * time.Second)
	for r.Stats().Snapshot().Counters["dropped.project_blocked.logs"] < 1 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if got := r.Stats().Snapshot().Counters["dropped.project_blocked.logs"]; got != 1 {
		t.Fatalf("dropped.project_blocked.logs = %d (refreshed=%d, counters=%v), want 1", got, refreshed.Load(), r.Stats().Snapshot().Counters)
	}
	if si.refused.Load() != 0 || si.retired.Load() != 0 {
		t.Fatalf("403 ORG_NOT_ACCESSIBLE mutated sign-in: refused=%d retired=%d", si.refused.Load(), si.retired.Load())
	}
	st, ok, err := routing.Load(stateDir, "default")
	if err != nil || !ok {
		t.Fatalf("routing.Load: %v, %v", ok, err)
	}
	gotProject, _ := st.Project("e-403")
	if gotProject.StateAt(time.Now().UTC()) != routing.Refused || gotProject.LastError != routing.OrgAccessLost {
		t.Fatalf("project state = %+v, want Refused(OrgAccessLost)", gotProject)
	}
	var queued []string
	_ = filepath.WalkDir(filepath.Join(outboxDir, ".projects"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !strings.HasSuffix(p, ".lock") {
			queued = append(queued, p)
		}
		return nil
	})
	if len(queued) != 0 {
		t.Fatalf("outbox not purged: queued=%v", queued)
	}
}

func TestProjectRefresherRefreshesNonActiveProfileAfterSwitch(t *testing.T) {
	t.Parallel()
	stateDir, cfgDir := t.TempDir(), t.TempDir()
	now := time.Now().UTC().Truncate(time.Second)
	alice, bob := testAccount("alice"), testAccount("bob")

	for name, acct := range map[string]string{
		"work":       alice,
		"home":       alice,
		"mismatched": bob,
		"fresh":      alice,
	} {
		if err := config.UpdateProfile(cfgDir, name, func(p *config.Profile) {
			p.Account = acct
			p.AuthURL = testAuthURL
			p.OTLPURL = testOTLPURL
		}); err != nil {
			t.Fatalf("UpdateProfile(%s): %v", name, err)
		}
	}

	tWork := activeProject("e-work", "project-work", testOrgA, false, now.Add(-2*time.Minute), "github.com/a/r1")
	tWorkRef := activeProject("e-work-ref", "project-work-ref", testOrgA, false, now.Add(-time.Hour), "github.com/a/r2")
	tWorkRef.Refusals = 2
	tWorkRef.RefusedAt = now.Add(-3 * time.Hour)
	writeRoutingState(t, stateDir, routing.State{Profile: "work", Account: alice, Projects: []routing.Project{tWork, tWorkRef}})

	tHome := activeProject("e-home", "project-home", testOrgB, false, now.Add(-2*time.Minute), "github.com/b/r1")
	writeRoutingState(t, stateDir, routing.State{Profile: "home", Account: alice, Projects: []routing.Project{tHome}})

	tBad := activeProject("e-mismatch", "project-bad", testOrgB, false, now.Add(-2*time.Minute), "github.com/b/bad")
	writeRoutingState(t, stateDir, routing.State{Profile: "mismatched", Account: alice, Projects: []routing.Project{tBad}})

	activeName := "home"
	var mu sync.Mutex
	var refreshedProfiles []string
	var changed []string
	d := Deps{
		LoadConfig: func() (*config.Config, error) {
			mu.Lock()
			name := activeName
			mu.Unlock()
			return config.Load(cfgDir, stateDir, config.Overrides{Profile: name})
		},
		LoadProfile: func(name string) (*config.Config, error) {
			return config.Load(cfgDir, stateDir, config.Overrides{Profile: name})
		},
		RefreshProject: func(_ context.Context, cfg *config.Config, acct string, tm routing.Project) (routing.Refresh, error) {
			mu.Lock()
			refreshedProfiles = append(refreshedProfiles, cfg.ProfileName+":"+tm.EnrollmentID+":"+acct)
			mu.Unlock()
			p := tm.Policy
			p.Revision++
			p.FetchedAt = now
			return routing.Refresh{EnrollmentID: tm.EnrollmentID, Epoch: tm.Epoch, Policy: &p, At: now}, nil
		},
	}
	ref := d.ProjectRefresher(func(ids ...string) {
		mu.Lock()
		changed = append(changed, ids...)
		mu.Unlock()
	})

	if got := ref.Projects(); !slices.Equal(got, []string{"e-home", "e-work", "e-work-ref"}) {
		t.Fatalf("Projects() = %v, want [e-home e-work e-work-ref]", got)
	}
	if got := ref.Every("e-work-ref"); got != RefusedRecheck {
		t.Fatalf("Every(e-work-ref) = %v, want %v", got, RefusedRecheck)
	}
	if !ref.Fetched("e-work-ref").Equal(tWorkRef.RefusedAt) {
		t.Fatalf("Fetched(e-work-ref) = %v, want %v", ref.Fetched("e-work-ref"), tWorkRef.RefusedAt)
	}

	if err := ref.Refresh(t.Context(), "e-work"); err != nil {
		t.Fatalf("Refresh(e-work): %v", err)
	}
	if err := ref.Refresh(t.Context(), "e-mismatch"); err != nil {
		t.Fatalf("Refresh(e-mismatch): %v", err)
	}
	mu.Lock()
	gotRefreshed := slices.Clone(refreshedProfiles)
	gotChanged := slices.Clone(changed)
	mu.Unlock()
	if !slices.Equal(gotRefreshed, []string{"work:e-work:" + alice}) {
		t.Fatalf("refreshed = %v, want [work:e-work:%s]", gotRefreshed, alice)
	}
	if !slices.Equal(gotChanged, []string{"e-work"}) {
		t.Fatalf("onChange = %v, want [e-work]", gotChanged)
	}
	workState, ok, err := routing.Load(stateDir, "work")
	if err != nil || !ok {
		t.Fatalf("routing.Load(work): ok=%v err=%v", ok, err)
	}
	gotWork, _ := workState.Project("e-work")
	if gotWork.Policy.Revision != 2 || !gotWork.Policy.FetchedAt.Equal(now) {
		t.Fatalf("updated work project = %+v, want Revision=2 FetchedAt=%v", gotWork.Policy, now)
	}
	if pol, ok, err := config.ReadPolicy(stateDir, "project-work"); err != nil || !ok || pol.Revision != 2 {
		t.Fatalf("stored policy for project-work: ok=%v err=%v rev=%d", ok, err, pol.Revision)
	}

	mu.Lock()
	activeName = "fresh"
	mu.Unlock()
	if got := ref.Projects(); !slices.Equal(got, []string{"e-home", "e-work", "e-work-ref"}) {
		t.Fatalf("Projects() with fresh active profile = %v, want [e-home e-work e-work-ref]", got)
	}
}

func TestProjectsRouteForwardsTheSameAccountsSessionFromAnotherProfile(t *testing.T) {
	t.Parallel()
	stateDir, cfgDir := t.TempDir(), t.TempDir()
	now := time.Now().UTC().Truncate(time.Second)
	bob := testAccount("bob")
	setupProfileDir(t, cfgDir, "default", []string{"claude"})
	setupProfileDir(t, cfgDir, "other", []string{"claude"})
	for _, profile := range []string{"default", "other"} {
		writeRoutingState(t, stateDir, routing.State{
			Profile:  profile,
			Account:  bob,
			Projects: []routing.Project{activeProject("e-"+profile, "project-"+profile, testOrgA, false, now, "github.com/a/r1")},
		})
	}
	cfg := &config.Config{Dir: cfgDir, StateDir: stateDir, ProfileName: "default", AuthURL: testAuthURL, OTLPURL: testOTLPURL, Account: bob}
	projects := NewProjects(cfg, ProjectsDeps{Now: func() time.Time { return now }})
	got := projects.Route(relay.Record{
		Session: "s1", Account: bob, Placed: true, At: now, EndAt: now,
		Placement: claim.Claim{Profile: "other", Account: bob, Kind: claim.KindRepository, Repository: config.Repository{Origin: "github.com/a/r1"}},
	})
	if got.Outcome != relay.Send || got.Queued.Enrollment != "e-other" || got.Queued.Profile != "other" {
		t.Fatalf("a session placed on profile other by the same account routed %+v, want Send(e-other)", got)
	}
}
