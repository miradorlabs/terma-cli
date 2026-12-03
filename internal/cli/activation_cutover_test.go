package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func TestRoutingStateFailClosedAcrossHooksRelayAndDelivery(t *testing.T) {
	cases := []struct {
		name       string
		breakState func(t *testing.T, stateDir, authURL, activeAcct string)
	}{
		{
			name: "missing",
			breakState: func(t *testing.T, stateDir, _, _ string) {
				p, err := routing.StatePath(stateDir, config.DefaultProfile)
				if err != nil {
					t.Fatal(err)
				}
				_ = os.Remove(p)
			},
		},
		{
			name: "corrupt",
			breakState: func(t *testing.T, stateDir, _, _ string) {
				p, err := routing.StatePath(stateDir, config.DefaultProfile)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte("{corrupt"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "wrong_account",
			breakState: func(t *testing.T, stateDir, authURL, _ string) {
				otherAcct := auth.AccountKey(authURL, "u-other")
				pol := config.Policy{Mode: config.ModeRepo, Repositories: []string{appRepo.Origin},
					ProjectID: acmeWeb, OrganizationID: orgA().ID, AuthURL: authURL, Revision: 1, FetchedAt: time.Now()}
				if _, err := routing.Replace(stateDir, config.DefaultProfile, nil, otherAcct, func(s *routing.State) error {
					_, err := s.Select(routing.Project{OrganizationID: orgA().ID, AuthURL: authURL, ProjectID: acmeWeb, Policy: pol})
					return err
				}); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, ingest := pairingSandbox(t)
			t.Setenv("TERMA_POLICY_STUB", "")
			activeAcct := auth.AccountKey(f.srv.URL, "u-1")
			st, found, err := routing.Load(testApp.stateDir, config.DefaultProfile)
			if err != nil || !found || len(st.Projects) != 1 {
				t.Fatalf("seed routing state: found=%v err=%v", found, err)
			}
			enrID := st.Projects[0].EnrollmentID
			tc.breakState(t, testApp.stateDir, f.srv.URL, activeAcct)

			hp := testApp.hookProfile()
			if hp.Routing.Usable() || hp.Account != sendas.AccountUnreadable {
				t.Fatalf("hookProfile = usable:%v account:%q, want fail-closed", hp.Routing.Usable(), hp.Account)
			}

			cfg, err := testApp.loadConfig()
			if err != nil {
				t.Fatal(err)
			}
			dec := testApp.relayDeps().Projects(cfg).Route(relay.Record{
				Placed: true,
				Placement: claim.Claim{
					Profile:    config.DefaultProfile,
					Account:    activeAcct,
					ProjectID:  acmeWeb,
					Tool:       "codex",
					Repository: appRepo,
				},
				Account: activeAcct,
				At:      time.Now(),
			})
			if dec.Outcome != relay.Hold || dec.Why != relay.WhyNoState {
				t.Fatalf("relay Route = %+v, want Hold/WhyNoState", dec)
			}
			if err := testHeartbeatOpts(t).HeartbeatSend(t.Context(), emptyBeat()); err == nil {
				t.Fatalf("relay HeartbeatSend = nil, want fail-closed error")
			} else if tc.name != "corrupt" && !errors.Is(err, relay.ErrNoKey) {
				t.Fatalf("relay HeartbeatSend = %v, want ErrNoKey", err)
			}
			if got := ingest.take(); len(got) != 0 {
				t.Fatalf("relay HeartbeatSend sent %d requests despite %s routing.State", len(got), tc.name)
			}

			s := spoolForTest(t)
			if err := s.Append(spool.Event{
				Name: "terma.commit", Time: time.Now(), Repository: appRepo, Account: activeAcct,
				Profile: config.DefaultProfile, Enrollment: enrID,
				Attrs: map[string]any{hookrun.AttrProjectID: acmeWeb},
			}); err != nil {
				t.Fatal(err)
			}
			if err := s.Append(spool.Event{
				Name: "terma.commit", Time: time.Now(), Repository: appRepo, Account: activeAcct,
				Attrs: map[string]any{hookrun.AttrProjectID: acmeWeb},
			}); err != nil {
				t.Fatal(err)
			}
			res, err := testApp.flushSpool(t.Context(), true, 0)
			if err != nil {
				t.Fatal(err)
			}
			if res.Sent != 0 || len(ingest.take()) != 0 {
				t.Fatalf("delivery sent %d events despite %s routing.State", res.Sent, tc.name)
			}
		})
	}
}

func TestDesktopGrantTicksOnlyRequestedProjectPreservesExistingAndNeverEnablesPersonal(t *testing.T) {
	gateway := grantSandbox(t)
	personalOrgEntry := organization{ID: "33333333-3333-4333-8333-333333333333", Name: "Personal", Role: "owner", Type: "personal"}
	gateway.orgs = []organization{orgA(), orgB(), personalOrgEntry}
	t.Setenv("TERMA_POLICY_STUB", "")
	projectA := projectsIn(orgA().ID)[0].ID
	projectB := projectsIn(orgB().ID)[0].ID
	gateway.policyBodies = map[string]string{
		projectA: `{"policy":{"version":"1.1","terma":{"per_repository":{"repositories":["github.com/acme/app"]},"git_hooks":false,"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":1,"updated_at":"2026-11-01T00:00:00Z"}`,
		projectB: `{"policy":{"version":"1.1","terma":{"per_repository":{"repositories":["github.com/beta/web"]},"git_hooks":false,"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":1,"updated_at":"2026-11-01T00:00:00Z"}`,
	}
	gateway.grant("grant-1", deskUser)

	stdin1 := identityLine(deskUser, orgA().ID) + `{"code":"grant-1"}` + "\n"
	if out, stderr, err := desktopSetup(t, stdin1, orgA().ID, projectA); err != nil {
		t.Fatalf("desktop setup 1: %v\n%s%s", err, out, stderr)
	}
	st, found, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || !found {
		t.Fatalf("routing.Load 1: found=%v err=%v", found, err)
	}
	wantAcct := auth.AccountKey(gateway.srv.URL, deskUser)
	if st.Account != wantAcct {
		t.Fatalf("Account = %q, want %q", st.Account, wantAcct)
	}
	if len(st.Projects) != 1 || st.Projects[0].ProjectID != projectA || st.Projects[0].Personal {
		t.Fatalf("Projects after grant 1 = %+v, want only [%s] (non-personal)", st.Projects, projectA)
	}

	stdin2 := identityLine(deskUser, orgB().ID)
	if out, stderr, err := desktopSetup(t, stdin2, orgB().ID, projectB); err != nil {
		t.Fatalf("desktop setup 2: %v\n%s%s", err, out, stderr)
	}
	st2, found, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || !found {
		t.Fatalf("routing.Load 2: found=%v err=%v", found, err)
	}
	var ids []string
	for _, tm := range st2.Projects {
		if tm.Personal {
			t.Fatalf("Personal project was unexpectedly enabled: %+v", tm)
		}
		ids = append(ids, tm.ProjectID)
	}
	if !slices.Equal(ids, []string{projectA, projectB}) {
		t.Fatalf("Projects after grant 2 = %v, want [%s %s]", ids, projectA, projectB)
	}
}

func TestServerKeySetupWritesNoPersonRoutingStateAndOmitsProjectHeader(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	sandboxMachine(t)
	t.Setenv("TERMA_POLICY_STUB", "")
	project := projectsIn(orgA().ID)[0].ID
	key := "ter" + "_srv_0123456789abcdef01234567"
	f.serverKeys = map[string]string{key: project}
	f.policyBody = `{"policy":{"version":"1.1","terma":{"per_repository":{"repositories":["github.com/acme/app"]},"git_hooks":false,"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":1,"updated_at":"2026-11-01T00:00:00Z"}`
	ingest := newRecordingIngest(t)
	t.Setenv("TERMA_OTLP_URL", ingest.URL)
	t.Setenv("TERMA_API_KEY", key)

	if out, err := runTerma(t, "setup", "-y", "--relay-service", "off"); err != nil {
		t.Fatalf("server-key setup: %v\n%s", err, out)
	}
	ingest.take()

	st, found, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || !found {
		t.Fatalf("routing.Load: found=%v err=%v", found, err)
	}
	if st.Account != sendas.NoPersonLane {
		t.Fatalf("Account = %q, want %q", st.Account, sendas.NoPersonLane)
	}
	if len(st.Projects) != 1 || st.Projects[0].ProjectID != project || st.Projects[0].AuthURL != f.srv.URL || st.Projects[0].Personal {
		t.Fatalf("Projects = %+v, want single non-personal project %s at %s", st.Projects, project, f.srv.URL)
	}
	if gotKey, err := keystore.Get(testApp.dir, project); err != nil || gotKey != key {
		t.Fatalf("keystore.Get(%s) = %q, %v", project, gotKey, err)
	}
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.ServerKeySignIn || cfg.ServerKeyAuthURL != f.srv.URL {
		t.Fatalf("ServerKeySignIn=%v ServerKeyAuthURL=%q, want true / %q", cfg.ServerKeySignIn, cfg.ServerKeyAuthURL, f.srv.URL)
	}

	t.Setenv("TERMA_API_KEY", "")
	s := spoolForTest(t)
	appendEvent(t, s, project, time.Now())
	res, err := testApp.flushSpool(t.Context(), true, 0)
	if err != nil {
		t.Fatal(err)
	}
	sent := ingest.take()
	if res.Sent != 1 || len(sent) != 1 {
		t.Fatalf("Sent=%d requests=%d, want 1", res.Sent, len(sent))
	}
	if sent[0].auth != "Bearer "+key || sent[0].project != "" {
		t.Fatalf("server-key request auth=%q X-Mirador-Project=%q, want Bearer <key> and empty project header", sent[0].auth, sent[0].project)
	}

	t.Setenv("TERMA_AUTH_URL", "https://other.example.test")
	appendEvent(t, s, project, time.Now())
	res2, err := testApp.flushSpool(t.Context(), true, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res2.Sent != 0 || len(ingest.take()) != 0 {
		t.Fatalf("wrong AuthURL delivered %d events, want 0", res2.Sent)
	}
}

func TestActivationGatesOnRoutingCapableRelay(t *testing.T) {
	origWait := daemon.GateStopWait
	daemon.GateStopWait = 120 * time.Millisecond
	t.Cleanup(func() { daemon.GateStopWait = origWait })

	f := newFakeAuth(t)
	authSandbox(t, f)
	sandboxMachine(t)
	t.Setenv("TERMA_POLICY_STUB", "")
	project := projectsIn(orgA().ID)[0].ID
	key := "ter" + "_srv_fedcba9876543210fedcba98"
	f.serverKeys = map[string]string{key: project}
	t.Setenv("TERMA_API_KEY", key)

	dir := claim.Dir(testApp.stateDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	unlock, err := flock.TryLock(filepath.Join(dir, daemon.LockFile))
	if err != nil {
		t.Fatal(err)
	}
	infoBytes, _ := json.Marshal(daemon.RunInfo{PID: os.Getpid(), Version: "0.9.0", Routing: false})
	if err := os.WriteFile(filepath.Join(dir, daemon.RunFile), infoBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := runTerma(t, "setup", "-y", "--relay-service", "off"); err == nil || !strings.Contains(err.Error(), "pre-routing relay") {
		t.Fatalf("setup with pre-routing relay = %v, want pre-routing relay error", err)
	}
	if _, found, err := routing.Load(testApp.stateDir, config.DefaultProfile); err != nil || found {
		t.Fatalf("routing.State was written despite pre-routing relay: found=%v err=%v", found, err)
	}
	if _, err := runTerma(t, "update", "--refresh"); err == nil || !strings.Contains(err.Error(), "pre-routing relay") {
		t.Fatalf("update --refresh with pre-routing relay = %v, want pre-routing relay error", err)
	}

	unlock()
	if out, err := runTerma(t, "setup", "-y", "--relay-service", "off"); err != nil {
		t.Fatalf("setup after pre-routing relay exited: %v\n%s", err, out)
	}
	if _, found, err := routing.Load(testApp.stateDir, config.DefaultProfile); err != nil || !found {
		t.Fatalf("routing.State missing after gate cleared: found=%v err=%v", found, err)
	}
}

func TestAccountSwitchCASReplaceRejectsStaleAliceWriter(t *testing.T) {
	gateway := grantSandbox(t)
	t.Setenv("TERMA_POLICY_STUB", "")
	projectA := projectsIn(orgA().ID)[0].ID
	projectB := projectsIn(orgB().ID)[0].ID
	gateway.policyBodies = map[string]string{
		projectA: `{"policy":{"version":"1.1","terma":{"per_repository":{"repositories":["github.com/acme/app"]},"git_hooks":false,"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":1,"updated_at":"2026-11-01T00:00:00Z"}`,
		projectB: `{"policy":{"version":"1.1","terma":{"per_repository":{"repositories":["github.com/beta/web"]},"git_hooks":false,"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":1,"updated_at":"2026-11-01T00:00:00Z"}`,
	}
	const (
		alice = "11111111-1111-4111-8111-aaaaaaaaaaaa"
		bob   = "22222222-2222-4222-8222-bbbbbbbbbbbb"
	)
	gateway.grant("alice-code", alice)
	gateway.grant("bob-code", bob)

	if out, stderr, err := desktopSetup(t, identityLine(alice, orgA().ID)+`{"code":"alice-code"}`+"\n", orgA().ID, projectA); err != nil {
		t.Fatalf("alice setup: %v\n%s%s", err, out, stderr)
	}
	aliceSnap, found, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || !found {
		t.Fatalf("alice routing.Load: found=%v err=%v", found, err)
	}
	aliceAcct := auth.AccountKey(gateway.srv.URL, alice)
	if aliceSnap.Account != aliceAcct {
		t.Fatalf("alice Account = %q, want %q", aliceSnap.Account, aliceAcct)
	}

	if out, stderr, err := desktopSetup(t, identityLine(bob, orgB().ID)+`{"code":"bob-code"}`+"\n", orgB().ID, projectB); err != nil {
		t.Fatalf("bob setup: %v\n%s%s", err, out, stderr)
	}
	bobSnap, found, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || !found {
		t.Fatalf("bob routing.Load: found=%v err=%v", found, err)
	}
	bobAcct := auth.AccountKey(gateway.srv.URL, bob)
	if bobSnap.Account != bobAcct || bobSnap.StateID == aliceSnap.StateID {
		t.Fatalf("bob state = account:%q stateID:%q, want %q and fresh StateID", bobSnap.Account, bobSnap.StateID, bobAcct)
	}

	if _, err := routing.Update(testApp.stateDir, config.DefaultProfile, aliceSnap.ExpectConsent(), func(s *routing.State) error {
		return nil
	}); !errors.Is(err, routing.ErrAccountMismatch) {
		t.Fatalf("stale Alice Update(ExpectConsent) = %v, want ErrAccountMismatch", err)
	}
	if _, err := routing.Update(testApp.stateDir, config.DefaultProfile, aliceSnap.Expect(), func(s *routing.State) error {
		return nil
	}); !errors.Is(err, routing.ErrAccountMismatch) {
		t.Fatalf("stale Alice Update(Expect) = %v, want ErrAccountMismatch", err)
	}
	if err := routing.Delete(testApp.stateDir, config.DefaultProfile, aliceSnap.Expect()); !errors.Is(err, routing.ErrAccountMismatch) {
		t.Fatalf("stale Alice Delete(Expect) = %v, want ErrAccountMismatch", err)
	}
	after, found, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || !found || after.Account != bobAcct || len(after.Projects) != 1 || after.Projects[0].ProjectID != projectB {
		t.Fatalf("Bob's state was altered after stale Alice writes: %+v %v %v", after, found, err)
	}
}

func TestPreActivationDestinationlessSpoolAndOldOutboxDroppedAndCounted(t *testing.T) {
	f, ingest := pairingSandbox(t)
	acct := auth.AccountKey(f.srv.URL, "u-1")

	s := spoolForTest(t)
	if err := s.Append(spool.Event{
		Name: "terma.commit", Time: time.Now(), Repository: appRepo, Account: acct,
		Attrs: map[string]any{hookrun.AttrProjectID: acmeWeb},
	}); err != nil {
		t.Fatal(err)
	}
	res, err := testApp.flushSpool(t.Context(), true, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.Sent != 0 || res.Unroutable != 1 || len(ingest.take()) != 0 {
		t.Fatalf("flush destination-less = %+v, want Sent=0 Unroutable=1", res)
	}
	spoolLosses, err := spool.ReadLosses(filepath.Join(testApp.stateDir, spool.Dir), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if spoolLosses.Counts["no_destination"] != 1 {
		t.Fatalf("spool losses = %v, want no_destination=1", spoolLosses.Counts)
	}

	outboxDir := filepath.Join(claim.Dir(testApp.stateDir), relay.OutboxDir)
	legacyDir := filepath.Join(outboxDir, "@"+acct, acmeWeb, "codex", "_")
	if err := os.MkdirAll(legacyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	partName := "01700000000000000000-000001-logs-3.pb"
	if err := os.WriteFile(filepath.Join(legacyDir, partName), []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := testApp.gateRoutingActivation(); err != nil {
		t.Fatalf("gateRoutingActivation: %v", err)
	}
	if _, err := os.Stat(filepath.Join(legacyDir, partName)); !os.IsNotExist(err) {
		t.Fatalf("old-layout outbox part survived activation purge: err=%v", err)
	}
	relayLosses, err := relay.ReadOutboxLosses(outboxDir)
	if err != nil {
		t.Fatal(err)
	}
	if relayLosses.Counts["no_destination"] != 3 {
		t.Fatalf("relay outbox losses = %v, want no_destination=3", relayLosses.Counts)
	}
}

func TestSignInRecoveryRefreshesAllEnrollments(t *testing.T) {
	gateway := grantSandbox(t)
	t.Setenv("TERMA_POLICY_STUB", "")
	projectA := projectsIn(orgA().ID)[0].ID
	projectB := projectsIn(orgB().ID)[0].ID
	gateway.policyBodies = map[string]string{
		projectA: `{"policy":{"version":"1.1","terma":{"per_repository":{"repositories":["github.com/acme/app"]},"git_hooks":false,"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":2,"updated_at":"2026-11-01T00:00:00Z"}`,
		projectB: `{"policy":{"version":"1.1","terma":{"per_repository":{"repositories":["github.com/beta/web"]},"git_hooks":false,"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":2,"updated_at":"2026-11-01T00:00:00Z"}`,
	}
	gateway.grant("init-code", deskUser)
	if out, stderr, err := desktopSetup(t, identityLine(deskUser, orgA().ID)+`{"code":"init-code"}`+"\n", orgA().ID, projectA); err != nil {
		t.Fatalf("setup projectA: %v\n%s%s", err, out, stderr)
	}
	if out, stderr, err := desktopSetup(t, identityLine(deskUser, orgB().ID), orgB().ID, projectB); err != nil {
		t.Fatalf("setup projectB: %v\n%s%s", err, out, stderr)
	}

	st, found, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || !found || len(st.Projects) != 2 {
		t.Fatalf("pre-recovery state: found=%v len=%d err=%v", found, len(st.Projects), err)
	}
	if _, err := routing.Update(testApp.stateDir, config.DefaultProfile, st.Expect(), func(s *routing.State) error {
		for _, tm := range s.Projects {
			if _, err := s.ApplyRefresh(routing.Refresh{EnrollmentID: tm.EnrollmentID, Epoch: tm.Epoch, Failure: routing.SignIn, At: time.Now()}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if out, stderr, err := desktopSetup(t, identityLine(deskUser, orgA().ID), orgA().ID, projectA); err != nil {
		t.Fatalf("recovery setup: %v\n%s%s", err, out, stderr)
	}
	recovered, found, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || !found || len(recovered.Projects) != 2 {
		t.Fatalf("post-recovery state: found=%v len=%d err=%v", found, len(recovered.Projects), err)
	}
	for _, tm := range recovered.Projects {
		if tm.SignInNeeded || tm.StateAt(time.Now()) != routing.Active {
			t.Fatalf("project %s still blocked after sign-in recovery: SignInNeeded=%v State=%s", tm.ProjectID, tm.SignInNeeded, tm.StateAt(time.Now()))
		}
	}
}

func TestTeardownRemovesRoutingStateAndStateDirs(t *testing.T) {
	f, _ := pairingSandbox(t)
	_ = f
	hookruntest.RelayOn(t, testApp.stateDir)
	dirs := []string{"runs", hookrun.PushesDir, spool.Dir, config.PoliciesDir, claim.DirName}
	for _, d := range dirs {
		p := filepath.Join(testApp.stateDir, d)
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "marker"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if out, err := runTerma(t, "teardown", "--yes"); err != nil {
		t.Fatalf("teardown: %v\n%s", err, out)
	}
	if _, found, err := routing.Load(testApp.stateDir, config.DefaultProfile); err != nil || found {
		t.Fatalf("routing.State survived teardown: found=%v err=%v", found, err)
	}
	for _, d := range dirs {
		if _, err := os.Stat(filepath.Join(testApp.stateDir, d)); !os.IsNotExist(err) {
			t.Fatalf("state dir %s survived teardown: err=%v", d, err)
		}
	}
}

func TestSwitchCommandIsRemoved(t *testing.T) {
	useConfigDir(t, t.TempDir())
	root := testApp.NewRootCommand()
	for _, sub := range root.Commands() {
		if sub.Name() == "switch" {
			t.Fatal("switch command is still registered on root")
		}
	}
	if _, err := runTerma(t, "switch"); err == nil {
		t.Fatal("terma switch succeeded, want unknown command error")
	}
}

func cloneTestApp() *App {
	cp := *testApp
	cp.flags = globalFlags{}
	cp.configure(testApp.dir, testApp.stateDir)
	return &cp
}

func runDesktopSetupApp(app *App, stdin, orgID, projectID string) (string, string, error) {
	cmd := app.NewRootCommand()
	var stdout, stderr bytes.Buffer
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{
		"setup", "--desktop-grant", "-y", "--relay-service", "off",
		"--org", orgID, "--project", projectID,
	})
	err := cmd.Execute()
	return stdout.String(), stderr.String(), err
}

func TestStaleAliceSetupCannotOverwriteBobRoutingState(t *testing.T) {
	gateway := grantSandbox(t)
	t.Setenv("TERMA_POLICY_STUB", "")
	projectA := projectsIn(orgA().ID)[0].ID
	projectB := projectsIn(orgB().ID)[0].ID
	gateway.policyBodies = map[string]string{
		projectA: `{"policy":{"version":"1.1","terma":{"per_repository":{"repositories":["github.com/acme/app"]},"git_hooks":false,"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":1,"updated_at":"2026-11-01T00:00:00Z"}`,
		projectB: `{"policy":{"version":"1.1","terma":{"per_repository":{"repositories":["github.com/beta/web"]},"git_hooks":false,"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":1,"updated_at":"2026-11-01T00:00:00Z"}`,
	}
	const (
		alice = "11111111-1111-4111-8111-aaaaaaaaaaaa"
		bob   = "22222222-2222-4222-8222-bbbbbbbbbbbb"
	)
	gateway.grant("alice-race", alice)
	gateway.grant("bob-race", bob)

	aliceEntered := make(chan struct{})
	releaseAlice := make(chan struct{})
	gateway.onPolicy = func(_ http.ResponseWriter, r *http.Request) bool {
		if strings.Contains(r.Header.Get("Authorization"), alice) {
			close(aliceEntered)
			<-releaseAlice
		}
		return false
	}

	aliceApp := cloneTestApp()
	aliceDone := make(chan error, 1)
	go func() {
		_, _, err := runDesktopSetupApp(aliceApp, identityLine(alice, orgA().ID)+`{"code":"alice-race"}`+"\n", orgA().ID, projectA)
		aliceDone <- err
	}()

	<-aliceEntered
	if out, stderr, err := desktopSetup(t, identityLine(bob, orgB().ID)+`{"code":"bob-race"}`+"\n", orgB().ID, projectB); err != nil {
		close(releaseAlice)
		t.Fatalf("bob setup: %v\n%s%s", err, out, stderr)
	}
	bobBefore, found, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || !found {
		close(releaseAlice)
		t.Fatalf("bob routing.Load: found=%v err=%v", found, err)
	}

	close(releaseAlice)
	if err := <-aliceDone; err == nil {
		t.Fatal("stale Alice setup succeeded over Bob's routing state, want ErrAccountMismatch")
	}

	after, found, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	bobAcct := auth.AccountKey(gateway.srv.URL, bob)
	if err != nil || !found || after.Account != bobAcct || after.StateID != bobBefore.StateID || len(after.Projects) != 1 || after.Projects[0].ProjectID != projectB {
		t.Fatalf("Bob's routing.State was modified by stale Alice setup: %+v (want StateID %s, Account %s)", after, bobBefore.StateID, bobAcct)
	}
}

func TestSetupTargetFetchFencedByPreFetchEpoch(t *testing.T) {
	gateway := grantSandbox(t)
	t.Setenv("TERMA_POLICY_STUB", "")
	projectA := projectsIn(orgA().ID)[0].ID
	gateway.policyBodies = map[string]string{
		projectA: `{"policy":{"version":"1.1","terma":{"per_repository":{"repositories":["github.com/acme/app"]},"git_hooks":false,"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":1,"updated_at":"2026-11-01T00:00:00Z"}`,
	}
	gateway.grant("epoch-init", deskUser)
	if out, stderr, err := desktopSetup(t, identityLine(deskUser, orgA().ID)+`{"code":"epoch-init"}`+"\n", orgA().ID, projectA); err != nil {
		t.Fatalf("initial setup: %v\n%s%s", err, out, stderr)
	}
	initial, found, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || !found || len(initial.Projects) != 1 {
		t.Fatalf("initial routing.Load: found=%v err=%v", found, err)
	}
	enrID := initial.Projects[0].EnrollmentID
	startEpoch := initial.Projects[0].Epoch

	entered := make(chan struct{})
	release := make(chan struct{})
	gateway.onPolicy = func(_ http.ResponseWriter, _ *http.Request) bool {
		close(entered)
		<-release
		return false
	}

	app2 := cloneTestApp()
	done := make(chan error, 1)
	go func() {
		_, _, err := runDesktopSetupApp(app2, identityLine(deskUser, orgA().ID), orgA().ID, projectA)
		done <- err
	}()

	<-entered
	if _, err := routing.Update(testApp.stateDir, config.DefaultProfile, initial.Expect(), func(s *routing.State) error {
		_, err := s.ApplyRefresh(routing.Refresh{
			EnrollmentID: enrID,
			Epoch:        startEpoch,
			Failure:      routing.SignIn,
			At:           time.Now(),
		})
		return err
	}); err != nil {
		close(release)
		t.Fatalf("in-flight SignIn update: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("second setup: %v", err)
	}

	after, found, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || !found || len(after.Projects) != 1 {
		t.Fatalf("after routing.Load: found=%v err=%v", found, err)
	}
	if !after.Projects[0].SignInNeeded || after.Projects[0].Epoch != startEpoch+1 {
		t.Fatalf("delayed setup cleared newer SignInNeeded transition: SignInNeeded=%v Epoch=%d (want true, %d)",
			after.Projects[0].SignInNeeded, after.Projects[0].Epoch, startEpoch+1)
	}
}

func TestDesktopGrantRejectsPersonalOrganization(t *testing.T) {
	gateway := grantSandbox(t)
	pers := organization{ID: "33333333-3333-4333-8333-333333333333", Name: "Personal", Role: "owner", Type: "personal"}
	gateway.orgs = []organization{orgA(), pers}
	t.Setenv("TERMA_POLICY_STUB", "")
	gateway.grant("pers-code", deskUser)

	stdin := identityLine(deskUser, pers.ID) + `{"code":"pers-code"}` + "\n"
	out, _, err := desktopSetup(t, stdin, pers.ID, "44444444-4444-4444-8444-444444444444")
	if err == nil {
		t.Fatalf("desktopSetup accepted personal org, output:\n%s", out)
	}
	if !strings.Contains(out, `"code":"`+auth.GrantBadInput+`"`) {
		t.Fatalf("stdout = %q, want GrantBadInput JSON", out)
	}
	if _, lerr := auth.LoadIdentity(testApp.dir, config.DefaultProfile); !errors.Is(lerr, auth.ErrNotLoggedIn) {
		t.Fatalf("rejected personal grant stored a sign-in: err=%v", lerr)
	}
	if _, found, lerr := routing.Load(testApp.stateDir, config.DefaultProfile); lerr != nil || found {
		t.Fatalf("rejected personal grant wrote routing.State: found=%v err=%v", found, lerr)
	}
}

func TestSetupRecoveryAppliesOrgAccessLostToAllSiblings(t *testing.T) {
	gateway := grantSandbox(t)
	t.Setenv("TERMA_POLICY_STUB", "")
	projectA1 := projectsIn(orgA().ID)[0].ID
	projectA2 := projectsIn(orgA().ID)[1].ID
	projectB := projectsIn(orgB().ID)[0].ID
	gateway.policyBodies = map[string]string{
		projectA1: `{"policy":{"version":"1.1","terma":{"per_repository":{"repositories":["github.com/acme/web"]},"git_hooks":false,"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":1,"updated_at":"2026-11-01T00:00:00Z"}`,
		projectA2: `{"policy":{"version":"1.1","terma":{"per_repository":{"repositories":["github.com/acme/api"]},"git_hooks":false,"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":1,"updated_at":"2026-11-01T00:00:00Z"}`,
		projectB:  `{"policy":{"version":"1.1","terma":{"per_repository":{"repositories":["github.com/beta/core"]},"git_hooks":false,"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":1,"updated_at":"2026-11-01T00:00:00Z"}`,
	}
	gateway.grant("sib-init", deskUser)
	if out, stderr, err := desktopSetup(t, identityLine(deskUser, orgA().ID)+`{"code":"sib-init"}`+"\n", orgA().ID, projectA1); err != nil {
		t.Fatalf("setup projectA1: %v\n%s%s", err, out, stderr)
	}
	if out, stderr, err := desktopSetup(t, identityLine(deskUser, orgA().ID), orgA().ID, projectA2); err != nil {
		t.Fatalf("setup projectA2: %v\n%s%s", err, out, stderr)
	}
	if out, stderr, err := desktopSetup(t, identityLine(deskUser, orgB().ID), orgB().ID, projectB); err != nil {
		t.Fatalf("setup projectB: %v\n%s%s", err, out, stderr)
	}

	gateway.onPolicy = func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Query().Get("project_id") {
		case projectA1:
			orgNotAccessible(w)
			return true
		case projectA2:
			unavailable(w)
			return true
		}
		return false
	}
	if out, stderr, err := desktopSetup(t, identityLine(deskUser, orgB().ID), orgB().ID, projectB); err != nil {
		t.Fatalf("recovery setup projectB: %v\n%s%s", err, out, stderr)
	}

	after, found, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || !found || len(after.Projects) != 3 {
		t.Fatalf("after routing.Load: found=%v len=%d err=%v", found, len(after.Projects), err)
	}
	now := time.Now()
	for _, tm := range after.Projects {
		switch tm.ProjectID {
		case projectB:
			if tm.StateAt(now) != routing.Active {
				t.Fatalf("projectB state = %s, want Active", tm.StateAt(now))
			}
		case projectA1, projectA2:
			if tm.StateAt(now) != routing.Refused || tm.LastError != routing.OrgAccessLost {
				t.Fatalf("orgA sibling %s state=%s lastError=%q, want Refused / OrgAccessLost", tm.ProjectID, tm.StateAt(now), tm.LastError)
			}
		}
	}
}

func TestActivationGateBlocksPreRoutingRelayStartedInFlight(t *testing.T) {
	origWait := daemon.GateStopWait
	daemon.GateStopWait = 120 * time.Millisecond
	t.Cleanup(func() { daemon.GateStopWait = origWait })

	f := newFakeAuth(t)
	authSandbox(t, f)
	sandboxMachine(t)
	t.Setenv("TERMA_POLICY_STUB", "")
	project := projectsIn(orgA().ID)[0].ID
	key := "ter" + "_srv_11223344556677889900aabb"
	f.serverKeys = map[string]string{key: project}
	f.policyBody = `{"policy":{"version":"1.1","terma":{"per_repository":{"repositories":["github.com/acme/app"]},"git_hooks":false,"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":1,"updated_at":"2026-11-01T00:00:00Z"}`
	t.Setenv("TERMA_API_KEY", key)

	var unlock func()
	f.onPolicy = func(_ http.ResponseWriter, _ *http.Request) bool {
		dir := claim.Dir(testApp.stateDir)
		_ = os.MkdirAll(dir, 0o700)
		u, err := flock.TryLock(filepath.Join(dir, daemon.LockFile))
		if err == nil {
			unlock = u
			infoBytes, _ := json.Marshal(daemon.RunInfo{PID: os.Getpid(), Version: "0.9.0", Routing: false})
			_ = os.WriteFile(filepath.Join(dir, daemon.RunFile), infoBytes, 0o600)
		}
		return false
	}
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()

	if _, err := runTerma(t, "setup", "-y", "--relay-service", "off"); err == nil || !strings.Contains(err.Error(), "pre-routing relay") {
		t.Fatalf("setup with in-flight pre-routing relay = %v, want pre-routing relay error", err)
	}
	if _, found, err := routing.Load(testApp.stateDir, config.DefaultProfile); err != nil || found {
		t.Fatalf("routing.State was written despite in-flight pre-routing relay: found=%v err=%v", found, err)
	}
	if gotKey, err := keystore.Get(testApp.dir, project); err == nil && gotKey != "" {
		t.Fatalf("server key was stored despite in-flight pre-routing relay: %q", gotKey)
	}
}

func TestServerKeyProjectSwitchReplacesTheProject(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	sandboxMachine(t)
	t.Setenv("TERMA_POLICY_STUB", "")
	projectA := projectsIn(orgA().ID)[0].ID
	projectB := projectsIn(orgB().ID)[0].ID
	keyA := "ter" + "_srv_aaaa1111bbbb2222cccc3333"
	keyB := "ter" + "_srv_dddd4444eeee5555ffff6666"
	f.serverKeys = map[string]string{keyA: projectA, keyB: projectB}
	f.policyBody = `{"policy":{"version":"1.1","terma":{"per_repository":{"repositories":["github.com/acme/app"]},"git_hooks":false,"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":1,"updated_at":"2026-11-01T00:00:00Z"}`

	t.Setenv("TERMA_API_KEY", keyA)
	if out, err := runTerma(t, "setup", "-y", "--relay-service", "off"); err != nil {
		t.Fatalf("server-key setup A: %v\n%s", err, out)
	}
	stA, found, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || !found || len(stA.Projects) != 1 || stA.Projects[0].ProjectID != projectA {
		t.Fatalf("state after keyA = %+v found=%v err=%v", stA, found, err)
	}

	t.Setenv("TERMA_API_KEY", keyB)
	if out, err := runTerma(t, "setup", "-y", "--relay-service", "off"); err != nil {
		t.Fatalf("server-key setup B: %v\n%s", err, out)
	}
	stB, found, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || !found {
		t.Fatalf("routing.Load after keyB: found=%v err=%v", found, err)
	}
	if stB.Account != sendas.NoPersonLane || len(stB.Projects) != 1 || stB.Projects[0].ProjectID != projectB {
		t.Fatalf("projects after keyB = %+v, want only %s", stB.Projects, projectB)
	}
}

func TestSetupTargetOrgAccessLostRefusesAllOrgSiblingsAndRecoversOthers(t *testing.T) {
	gateway := grantSandbox(t)
	t.Setenv("TERMA_POLICY_STUB", "")
	projectA1 := projectsIn(orgA().ID)[0].ID
	projectA2 := projectsIn(orgA().ID)[1].ID
	projectB := projectsIn(orgB().ID)[0].ID
	gateway.policyBodies = map[string]string{
		projectA1: `{"policy":{"version":"1.1","terma":{"per_repository":{"repositories":["github.com/acme/web"]},"git_hooks":false,"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":1,"updated_at":"2026-11-01T00:00:00Z"}`,
		projectA2: `{"policy":{"version":"1.1","terma":{"per_repository":{"repositories":["github.com/acme/api"]},"git_hooks":false,"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":1,"updated_at":"2026-11-01T00:00:00Z"}`,
		projectB:  `{"policy":{"version":"1.1","terma":{"per_repository":{"repositories":["github.com/beta/core"]},"git_hooks":false,"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":1,"updated_at":"2026-11-01T00:00:00Z"}`,
	}
	gateway.grant("target403-init", deskUser)
	if out, stderr, err := desktopSetup(t, identityLine(deskUser, orgA().ID)+`{"code":"target403-init"}`+"\n", orgA().ID, projectA1); err != nil {
		t.Fatalf("setup projectA1: %v\n%s%s", err, out, stderr)
	}
	if out, stderr, err := desktopSetup(t, identityLine(deskUser, orgA().ID), orgA().ID, projectA2); err != nil {
		t.Fatalf("setup projectA2: %v\n%s%s", err, out, stderr)
	}
	if out, stderr, err := desktopSetup(t, identityLine(deskUser, orgB().ID), orgB().ID, projectB); err != nil {
		t.Fatalf("setup projectB: %v\n%s%s", err, out, stderr)
	}
	st, found, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || !found {
		t.Fatalf("routing.Load: found=%v err=%v", found, err)
	}
	if _, err := routing.Update(testApp.stateDir, config.DefaultProfile, st.Expect(), func(s *routing.State) error {
		for _, tm := range s.Projects {
			if tm.ProjectID == projectB {
				_, err := s.ApplyRefresh(routing.Refresh{EnrollmentID: tm.EnrollmentID, Epoch: tm.Epoch, Failure: routing.SignIn, At: time.Now()})
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	gateway.onPolicy = func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Query().Get("project_id") {
		case projectA1:
			orgNotAccessible(w)
			return true
		case projectA2:
			unavailable(w)
			return true
		}
		return false
	}
	if _, _, err := desktopSetup(t, identityLine(deskUser, orgA().ID), orgA().ID, projectA1); err == nil {
		t.Fatal("setup targeting 403 ORG_NOT_ACCESSIBLE project succeeded, want error")
	}

	after, found, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || !found || len(after.Projects) != 3 {
		t.Fatalf("after routing.Load: found=%v len=%d err=%v", found, len(after.Projects), err)
	}
	now := time.Now()
	for _, tm := range after.Projects {
		switch tm.ProjectID {
		case projectA1, projectA2:
			if tm.StateAt(now) != routing.Refused || tm.LastError != routing.OrgAccessLost {
				t.Fatalf("orgA project %s state=%s lastError=%q, want Refused/OrgAccessLost", tm.ProjectID, tm.StateAt(now), tm.LastError)
			}
		case projectB:
			if tm.SignInNeeded || tm.StateAt(now) != routing.Active {
				t.Fatalf("orgB projectB SignInNeeded=%v state=%s, want false/Active", tm.SignInNeeded, tm.StateAt(now))
			}
		}
	}
}

func TestConcurrentServerKeySetupRejectsStaleReplacement(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	sandboxMachine(t)
	t.Setenv("TERMA_POLICY_STUB", "")
	projectA := projectsIn(orgA().ID)[0].ID
	projectB := projectsIn(orgB().ID)[0].ID
	keyA := "ter" + "_srv_1111aaaa2222bbbb3333cccc"
	keyB := "ter" + "_srv_4444dddd5555eeee6666ffff"
	f.serverKeys = map[string]string{keyA: projectA, keyB: projectB}
	f.policyBody = `{"policy":{"version":"1.1","terma":{"per_repository":{"repositories":["github.com/acme/app"]},"git_hooks":false,"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":1,"updated_at":"2026-11-01T00:00:00Z"}`

	t.Setenv("TERMA_API_KEY", keyA)
	if out, err := runTerma(t, "setup", "-y", "--relay-service", "off"); err != nil {
		t.Fatalf("initial server-key setup A: %v\n%s", err, out)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	f.onPolicy = func(_ http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") == "Bearer "+keyA {
			close(entered)
			<-release
		}
		return false
	}

	appA := cloneTestApp()
	doneA := make(chan error, 1)
	go func() {
		cmd := appA.NewRootCommand()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs([]string{"setup", "-y", "--relay-service", "off"})
		doneA <- cmd.Execute()
	}()

	<-entered
	stA, found, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || !found {
		close(release)
		t.Fatalf("routing.Load A: found=%v err=%v", found, err)
	}
	polB := config.Policy{Mode: config.ModeRepo, Repositories: []string{"github.com/acme/app"},
		ProjectID: projectB, OrganizationID: orgB().ID, AuthURL: f.srv.URL, Revision: 1, FetchedAt: time.Now()}
	expA := stA.Expect()
	stB, err := routing.Replace(testApp.stateDir, config.DefaultProfile, &expA, sendas.NoPersonLane, func(s *routing.State) error {
		_, err := s.Select(routing.Project{OrganizationID: orgB().ID, AuthURL: f.srv.URL, ProjectID: projectB, Policy: polB})
		return err
	})
	if err != nil {
		close(release)
		t.Fatalf("concurrent setup B replace: %v", err)
	}

	close(release)
	if err := <-doneA; !errors.Is(err, routing.ErrStaleGeneration) {
		t.Fatalf("stale server-key setup A = %v, want ErrStaleGeneration", err)
	}

	after, found, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || !found || after.StateID != stB.StateID || len(after.Projects) != 1 || after.Projects[0].ProjectID != projectB {
		t.Fatalf("concurrent projectB state altered by stale setup A: %+v", after)
	}
}

func TestLiveAccountCheckUnderRoutingLockPreventsStaleReplace(t *testing.T) {
	gateway := grantSandbox(t)
	t.Setenv("TERMA_POLICY_STUB", "")
	projectA := projectsIn(orgA().ID)[0].ID
	projectB := projectsIn(orgB().ID)[0].ID
	gateway.policyBodies = map[string]string{
		projectA: `{"policy":{"version":"1.1","terma":{"per_repository":{"repositories":["github.com/acme/app"]},"git_hooks":false,"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":1,"updated_at":"2026-11-01T00:00:00Z"}`,
		projectB: `{"policy":{"version":"1.1","terma":{"per_repository":{"repositories":["github.com/beta/web"]},"git_hooks":false,"capture":{"exclude_prompts":false,"exclude_tool_content":false}}},"revision":1,"updated_at":"2026-11-01T00:00:00Z"}`,
	}
	const (
		alice = "11111111-1111-4111-8111-aaaaaaaaaaaa"
		bob   = "22222222-2222-4222-8222-bbbbbbbbbbbb"
	)
	gateway.grant("bob-first", bob)
	if out, stderr, err := desktopSetup(t, identityLine(bob, orgB().ID)+`{"code":"bob-first"}`+"\n", orgB().ID, projectB); err != nil {
		t.Fatalf("bob initial setup: %v\n%s%s", err, out, stderr)
	}
	bobState, found, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || !found {
		t.Fatalf("bob routing.Load: found=%v err=%v", found, err)
	}
	aliceAcct := auth.AccountKey(gateway.srv.URL, alice)
	bobAcct := auth.AccountKey(gateway.srv.URL, bob)

	if err := saveSignIn(testApp.dir, storedSessionOf(gateway, alice)); err != nil {
		t.Fatal(err)
	}
	baseline := testApp.loadSetupBaseline(config.DefaultProfile, aliceAcct)
	target := routing.Project{
		OrganizationID: orgA().ID,
		AuthURL:        gateway.srv.URL,
		ProjectID:      projectA,
		Policy: config.Policy{
			Mode: config.ModeRepo, Repositories: []string{"github.com/acme/app"},
			ProjectID: projectA, OrganizationID: orgA().ID, AuthURL: gateway.srv.URL, Revision: 1, FetchedAt: time.Now(),
		},
	}

	statePath, err := routing.StatePath(testApp.stateDir, config.DefaultProfile)
	if err != nil {
		t.Fatal(err)
	}
	unlockRouting, err := flock.TryLock(statePath + ".lock")
	if err != nil {
		t.Fatalf("TryLock routing sidecar: %v", err)
	}
	aliceDone := make(chan error, 1)
	go func() {
		_, _, cerr := cloneTestApp().commitRoutingStateLocked(config.DefaultProfile, aliceAcct, baseline, []routing.Project{target}, nil, nil, false)
		aliceDone <- cerr
	}()

	time.Sleep(30 * time.Millisecond)
	if err := saveSignIn(testApp.dir, storedSessionOf(gateway, bob)); err != nil {
		unlockRouting()
		t.Fatal(err)
	}
	unlockRouting()

	if err := <-aliceDone; !errors.Is(err, routing.ErrAccountMismatch) {
		t.Fatalf("stale Alice Replace after Bob re-signed in = %v, want ErrAccountMismatch", err)
	}
	after, found, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil || !found || after.Account != bobAcct || after.StateID != bobState.StateID {
		t.Fatalf("Bob's routing.State was overwritten while Bob was active: %+v", after)
	}
}

func TestTeardownRemovesRoutingStateForAllProfiles(t *testing.T) {
	gateway := newFakeAuth(t)
	authSandbox(t, gateway)
	sandboxMachine(t)
	signInTo(t, gateway, orgA())

	acct := auth.AccountKey(gateway.srv.URL, "user-1")
	for _, profile := range []string{config.DefaultProfile, "work"} {
		if _, err := routing.Create(testApp.stateDir, profile, acct, func(s *routing.State) error {
			_, err := s.Select(routing.Project{
				OrganizationID: orgA().ID,
				AuthURL:        gateway.srv.URL,
				ProjectID:      "project-" + profile,
				Policy: config.Policy{
					Mode: config.ModeRepo, Repositories: []string{"github.com/acme/" + profile},
					ProjectID: "project-" + profile, OrganizationID: orgA().ID, AuthURL: gateway.srv.URL,
					Revision: 1, FetchedAt: time.Now(),
				},
			})
			return err
		}); err != nil {
			t.Fatalf("routing.Create(%s): %v", profile, err)
		}
	}
	corruptPath, err := routing.StatePath(testApp.stateDir, "staging")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(corruptPath, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}

	if out, err := runTerma(t, "teardown", "--yes"); err != nil {
		t.Fatalf("teardown: %v\n%s", err, out)
	}
	for _, profile := range []string{config.DefaultProfile, "work", "staging"} {
		if st, found, err := routing.Load(testApp.stateDir, profile); err != nil || found {
			t.Fatalf("profile %q still has routing state after teardown: found=%v err=%v state=%+v", profile, found, err, st)
		}
	}
}
