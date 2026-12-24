package cli

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/account/secret"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

const acmeWeb = "aaaaaaaa-0000-4000-8000-000000000001"

func pairingSandbox(t *testing.T) (*fakeAuth, *recordingIngest) {
	t.Helper()
	f := newFakeAuth(t)
	authSandbox(t, f)
	sandboxMachine(t)
	if err := saveSignIn(testApp.dir, storedSession(f)); err != nil {
		t.Fatal(err)
	}
	if err := config.UpdateProfile(testApp.dir, config.DefaultProfile, func(p *config.Profile) {
		p.SelectOrganization(orgA().ID, orgA().Name)
		p.Project = acmeWeb
	}); err != nil {
		t.Fatal(err)
	}
	ingest := newRecordingIngest(t)
	t.Setenv("TERMA_OTLP_URL", ingest.URL)
	pol := config.Policy{Mode: config.ModeRepo, Repositories: []string{appRepo.Origin}, IncludePrompts: true, IncludeToolContent: true,
		ProjectID: acmeWeb, OrganizationID: orgA().ID, AuthURL: f.srv.URL, Revision: 1, FetchedAt: time.Now()}
	selectPolicy(t, pol)
	return f, ingest
}

func testHeartbeatOpts(t *testing.T) relay.Options {
	t.Helper()
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	return testApp.relayDeps().Engine(t.Context(), testApp.stateDir, cfg, daemon.Settings{}, nil)
}

func emptyBeat() *logspb.LogsData {
	return &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{}}}}}}}
}

func TestHeartbeatGoesWithTheSignIn(t *testing.T) {
	var sent []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var beat logspb.LogsData
		if err := proto.Unmarshal(body, &beat); err != nil {
			t.Error(err)
		}
		user := ""
		for _, kv := range beat.ResourceLogs[0].ScopeLogs[0].LogRecords[0].Attributes {
			if kv.Key == semconv.TermaUserIDKey {
				user = kv.Value.GetStringValue()
			}
		}
		sent = append(sent, r.Header.Get("Authorization")+" "+r.Header.Get(relay.ProjectHeader)+"="+user)
	}))
	defer srv.Close()
	f := &fakeAuth{srv: srv}
	authSandbox(t, f)
	if err := saveSignIn(testApp.dir, storedSession(f)); err != nil {
		t.Fatal(err)
	}
	if err := keystore.Set(testApp.dir, "project", "ter_srv_project", keystore.Hosts{OTLP: srv.URL}); err != nil {
		t.Fatal(err)
	}
	send := testHeartbeatOpts(t).HeartbeatSend
	if err := send(context.Background(), emptyBeat()); err == nil {
		t.Fatal("a beat with no project selected was sent")
	}
	selectPolicy(t, config.Policy{Mode: config.ModeRepo, ProjectID: "project", Revision: 1, FetchedAt: time.Now()})
	if err := send(context.Background(), emptyBeat()); err != nil {
		t.Fatal(err)
	}
	want := []string{"Bearer " + fakeUserToken("u-1") + " project=u-1"}
	if strings.Join(sent, " ") != strings.Join(want, " ") {
		t.Fatalf("beats sent %q, want %q", sent, want)
	}
	if err := auth.DeleteCredential(testApp.dir, config.DefaultProfile); err != nil {
		t.Fatal(err)
	}
	if err := send(context.Background(), emptyBeat()); err == nil || len(sent) != 1 {
		t.Fatalf("a signed-out profile sent a beat: %v, %q", err, sent)
	}
}

func TestServerKeyHeartbeatNamesNoOne(t *testing.T) {
	var sent []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent = append(sent, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")+" "+r.Header.Get(relay.ProjectHeader))
	}))
	defer srv.Close()
	authSandbox(t, &fakeAuth{srv: srv})
	serverKeyProfile(t)
	hosts := keystore.Hosts{OTLP: srv.URL, API: srv.URL}
	if err := keystore.Set(testApp.dir, "elsewhere", "ter_srv_elsewhere", hosts); err != nil {
		t.Fatal(err)
	}
	send := testHeartbeatOpts(t).HeartbeatSend
	if err := send(context.Background(), emptyBeat()); !errors.Is(err, relay.ErrNoKey) {
		t.Fatalf("heartbeat without routing state = %v, want ErrNoKey", err)
	}
	if err := keystore.Set(testApp.dir, "project", "ter_srv_project", hosts); err != nil {
		t.Fatal(err)
	}
	selectPolicy(t, config.Policy{Mode: config.ModeRepo, ProjectID: "project", Revision: 1, FetchedAt: time.Now()})
	if err := send(context.Background(), emptyBeat()); err != nil {
		t.Fatal(err)
	}
	if want := []string{"ter_srv_project "}; strings.Join(sent, "|") != strings.Join(want, "|") {
		t.Fatalf("beats sent %q, want %q", sent, want)
	}
}

func TestSignedInUser(t *testing.T) {
	useConfigDir(t, t.TempDir())
	cfg := config.Config{Dir: testApp.dir, ProfileName: config.DefaultProfile, AuthURL: "https://auth.example", OrganizationID: "org-a"}
	if got := signedInUser(&cfg); got != "" {
		t.Fatalf("signed out, named %q", got)
	}
	if _, err := auth.SaveCredential(testApp.dir, cfg.ProfileName, &auth.Credential{AccessToken: "ter_cli_a", SessionID: "s-a", AuthURL: cfg.AuthURL, UserID: "user-a"}); err != nil {
		t.Fatal(err)
	}
	if got := signedInUser(&cfg); got != "user-a" {
		t.Fatalf("signed in, named %q, want user-a", got)
	}
	for name, c := range map[string]config.Config{
		"server key":          {Dir: cfg.Dir, ProfileName: cfg.ProfileName, AuthURL: cfg.AuthURL, OrganizationID: "org-a", ServerKeySignIn: true},
		"another environment": {Dir: cfg.Dir, ProfileName: cfg.ProfileName, AuthURL: "https://auth.other", OrganizationID: "org-a"},
	} {
		if got := signedInUser(&c); got != "" {
			t.Errorf("%s: named %q", name, got)
		}
	}
}

func TestRelayUserFollowsTheHeartbeatsRule(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	authSandbox(t, &fakeAuth{srv: srv})
	if err := saveSignIn(testApp.dir, &auth.Credential{AccessToken: "ter_cli_a", RefreshToken: "ter_clr_a",
		ExpiresAt: time.Now().Add(time.Hour), AuthURL: srv.URL, SessionID: "s-" + "org-a", UserID: "user-a"}); err != nil {
		t.Fatal(err)
	}
	if err := config.UpdateProfile(testApp.dir, config.DefaultProfile, func(p *config.Profile) { p.SelectOrganization("org-a", "A") }); err != nil {
		t.Fatal(err)
	}
	relay := &config.Config{ProfileName: config.DefaultProfile}
	if got := testApp.relayUser(relay, "project", srv.URL); got != "" {
		t.Fatalf("with no project policy fetched, named %q", got)
	}
	selectPolicy(t, config.Policy{Mode: config.ModeRepo, ProjectID: "project", Revision: 1, FetchedAt: time.Now()})
	if got := testApp.relayUser(relay, "project", srv.URL); got != "user-a" {
		t.Fatalf("bound for the project, named %q, want user-a", got)
	}
	for name, to := range map[string][2]string{
		"another project": {"elsewhere", srv.URL},
		"another ingest":  {"project", "https://otel.other.example"},
	} {
		if got := testApp.relayUser(relay, to[0], to[1]); got != "" {
			t.Errorf("%s: named %q", name, got)
		}
	}
	t.Setenv("TERMA_PROFILE", "other")
	if got := testApp.relayUser(relay, "project", srv.URL); got != "user-a" {
		t.Errorf("with another profile active, named %q, want the relay's own profile's user-a", got)
	}
	if got := testApp.relayUser(&config.Config{ProfileName: "other"}, "project", srv.URL); got != "" {
		t.Errorf("for a profile with no login, named %q", got)
	}
	t.Setenv("TERMA_PROFILE", "")
	if err := config.UpdateProfile(testApp.dir, config.DefaultProfile, func(p *config.Profile) { p.ServerKeySignIn = true }); err != nil {
		t.Fatal(err)
	}
	if got := testApp.relayUser(relay, "project", srv.URL); got != "" {
		t.Errorf("set up with a server key, named %q", got)
	}
}

func TestARetiredHeartbeatMarksTheSignIn(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusUnauthorized} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"code":7,"message":"retired","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"SIGN_IN_RETIRED"}]}`)
			}))
			defer srv.Close()
			f := &fakeAuth{srv: srv}
			authSandbox(t, f)
			if err := saveSignIn(testApp.dir, storedSession(f)); err != nil {
				t.Fatal(err)
			}
			selectPolicy(t, config.Policy{Mode: config.ModeRepo, ProjectID: "project", Revision: 1, FetchedAt: time.Now()})
			send := testHeartbeatOpts(t).HeartbeatSend
			if err := send(context.Background(), emptyBeat()); err == nil {
				t.Fatal("a refused beat was taken")
			}
			if !auth.Retired(testApp.dir, config.DefaultProfile) {
				t.Fatal("the retired sign-in was not marked")
			}
		})
	}
}

func TestAHeartbeatFollowsNoRedirect(t *testing.T) {
	var followed atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			followed.Add(1)
			return
		}
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)
	if err := sendHeartbeat(t.Context(), srv.URL, "user-token", "project", &logspb.LogsData{}); err == nil {
		t.Fatal("a redirected heartbeat counted as sent")
	}
	if n := followed.Load(); n != 0 {
		t.Fatalf("the heartbeat followed a redirect %d times", n)
	}
}

func TestAWebPageDeliversNoHeartbeat(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusUnauthorized} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=UTF-8")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, "<!DOCTYPE html><html><body>Sign in to use this network</body></html>")
		}))
		t.Cleanup(srv.Close)
		if err := sendHeartbeat(t.Context(), srv.URL, "user-token", "project", &logspb.LogsData{}); !errors.Is(err, sendas.ErrWebPage) {
			t.Errorf("a heartbeat a web page answered with %d: %v, want ErrWebPage", status, err)
		}
	}
}

func TestAHeartbeatRequestIsBounded(t *testing.T) {
	if heartbeatClient.Timeout <= 0 {
		t.Fatal("a heartbeat's request has no timeout")
	}
}

func TestAccountUserNamesOnlyTheTokensOwnUser(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	authSandbox(t, &fakeAuth{srv: srv})
	if err := saveSignIn(testApp.dir, &auth.Credential{AccessToken: "ter_cli_a", RefreshToken: "ter_clr_a",
		ExpiresAt: time.Now().Add(time.Hour), AuthURL: srv.URL, SessionID: "s-" + "org-a", UserID: "user-a"}); err != nil {
		t.Fatal(err)
	}
	if err := config.UpdateProfile(testApp.dir, config.DefaultProfile, func(p *config.Profile) { p.SelectOrganization("org-a", "A") }); err != nil {
		t.Fatal(err)
	}
	selectPolicy(t, config.Policy{Mode: config.ModeRepo, ProjectID: "project", Revision: 1, FetchedAt: time.Now()})
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	for account, want := range map[string]string{
		auth.AccountKey(cfg.AuthURL, "user-a"): "user-a",
		auth.AccountKey(cfg.AuthURL, "user-b"): "",
		"":                                     "",
	} {
		if got := testApp.accountUser(cfg, "project", cfg.OTLPURL, account); got != want {
			t.Errorf("for account %q named %q, want %q", account, got, want)
		}
	}
}

func TestHeartbeatSharesTheRelaysSignInAndReadsTheKeychainOnce(t *testing.T) {
	f, ingest := pairingSandbox(t)
	if auth.StoredInFile(testApp.dir, config.DefaultProfile) {
		t.Fatal("test sign-in was stored in a file rather than the keychain; the test proves nothing")
	}
	reads := secret.ReadsForTest(t, testApp.dir)
	opts := testHeartbeatOpts(t)
	for i := range 5 {
		if err := opts.HeartbeatSend(t.Context(), emptyBeat()); err != nil {
			t.Fatalf("beat %d: %v", i+1, err)
		}
	}
	token, err := opts.SignIn.Token(t.Context(), auth.AccountKey(f.srv.URL, "u-1"))
	if err != nil || token != fakeUserToken("u-1") {
		t.Fatalf("SignIn.Token = %q, %v", token, err)
	}
	if got := reads(); got != 1 {
		t.Fatalf("keychain read %d times across 5 heartbeats and a relay token lookup; want 1", got)
	}
	sent := ingest.take()
	if len(sent) != 5 {
		t.Fatalf("sent %d beats, want 5", len(sent))
	}
	wantAuth := "Bearer " + fakeUserToken("u-1")
	for i, r := range sent {
		if r.auth != wantAuth || r.project != acmeWeb {
			t.Fatalf("beat %d went with %q to %q; want %q to %q", i+1, r.auth, r.project, wantAuth, acmeWeb)
		}
	}
	secret.FailForTest(t, testApp.dir)
	if err := opts.HeartbeatSend(t.Context(), emptyBeat()); err != nil {
		t.Fatalf("beat with locked keychain after cache warm: %v", err)
	}
	if got := reads(); got != 1 {
		t.Fatalf("keychain read %d times after locked-keychain beat; want 1", got)
	}
	if locked := ingest.take(); len(locked) != 1 || locked[0].auth != wantAuth || locked[0].project != acmeWeb {
		t.Fatalf("locked-keychain beat sent %+v; want %q to %q", locked, wantAuth, acmeWeb)
	}
}

func TestHeartbeatNeverPairsAnothersTokenWithTheLastProject(t *testing.T) {
	tokenB := "Bearer " + fakeUserToken("u-2")
	betaCore := projectsIn(orgB().ID)[0].ID

	t.Run("switch between reads", func(t *testing.T) {
		f, ingest := pairingSandbox(t)
		cfg, err := testApp.loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		opts := testApp.relayDeps().Engine(t.Context(), testApp.stateDir, cfg, daemon.Settings{}, nil)
		switched := false
		testApp.betweenProfileReads = func() {
			if switched {
				return
			}
			switched = true
			if err := testApp.storeLogin(context.Background(), cfg, storedSessionOf(f, "u-2"), nil, t.Output()); err != nil {
				t.Error(err)
			}
		}
		t.Cleanup(func() { testApp.betweenProfileReads = nil })

		if err := opts.HeartbeatSend(t.Context(), emptyBeat()); !errors.Is(err, relay.ErrNoKey) {
			t.Fatalf("beat across account switch = %v, want %v", err, relay.ErrNoKey)
		}
		if sent := ingest.take(); len(sent) != 0 {
			t.Fatalf("beat across account switch sent %+v; want nothing", sent)
		}
		if err := opts.HeartbeatSend(t.Context(), emptyBeat()); !errors.Is(err, relay.ErrNoKey) {
			t.Fatalf("beat after switch with no project = %v, want %v", err, relay.ErrNoKey)
		}
		if sent := ingest.take(); len(sent) != 0 {
			t.Fatalf("beat after switch with no project sent %+v; want nothing", sent)
		}

		if err := config.UpdateProfile(testApp.dir, config.DefaultProfile, func(p *config.Profile) {
			p.SelectOrganization(orgB().ID, orgB().Name)
		}); err != nil {
			t.Fatal(err)
		}
		polB := config.Policy{Mode: config.ModeRepo, ProjectID: betaCore, OrganizationID: orgB().ID, AuthURL: f.srv.URL, Revision: 1, FetchedAt: time.Now()}
		selectPolicy(t, polB)
		if _, err := routing.Replace(testApp.stateDir, config.DefaultProfile, nil, auth.AccountKey(f.srv.URL, "u-2"), func(s *routing.State) error {
			_, err := s.Select(routing.Project{OrganizationID: orgB().ID, AuthURL: f.srv.URL, ProjectID: betaCore, Policy: polB})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := opts.HeartbeatSend(t.Context(), emptyBeat()); err != nil {
			t.Fatalf("beat under B's own project: %v", err)
		}
		sent := ingest.take()
		if len(sent) != 1 || sent[0].auth != tokenB || sent[0].project != betaCore {
			t.Fatalf("B's beat sent %+v; want %q to %q", sent, tokenB, betaCore)
		}
	})

	t.Run("unpaired sign-in stored before profile", func(t *testing.T) {
		f, ingest := pairingSandbox(t)
		opts := testHeartbeatOpts(t)
		if _, err := auth.SaveCredential(testApp.dir, config.DefaultProfile, storedSessionOf(f, "u-2")); err != nil {
			t.Fatal(err)
		}
		if err := opts.HeartbeatSend(t.Context(), emptyBeat()); !errors.Is(err, relay.ErrNoKey) {
			t.Fatalf("beat with unpaired B credential = %v, want %v", err, relay.ErrNoKey)
		}
		if sent := ingest.take(); len(sent) != 0 {
			t.Fatalf("beat with unpaired B credential sent %+v; want nothing", sent)
		}
	})

	t.Run("switch to server key between reads", func(t *testing.T) {
		_, ingest := pairingSandbox(t)
		opts := testHeartbeatOpts(t)
		switched := false
		testApp.betweenProfileReads = func() {
			if switched {
				return
			}
			switched = true
			serverKeyProfile(t)
		}
		t.Cleanup(func() { testApp.betweenProfileReads = nil })

		if err := opts.HeartbeatSend(t.Context(), emptyBeat()); !errors.Is(err, relay.ErrNoKey) {
			t.Fatalf("beat across switch to server key = %v, want %v", err, relay.ErrNoKey)
		}
		if sent := ingest.take(); len(sent) != 0 {
			t.Fatalf("beat across switch to server key sent %+v; want nothing", sent)
		}
	})
}
