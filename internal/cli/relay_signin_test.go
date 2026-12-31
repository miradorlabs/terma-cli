package cli

import (
	"maps"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/doctor"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func TestTheSignInSourceSendsOnlyAsItsOwnAccount(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	src := testApp.signInSource(cfg)
	if src.Account() != "" {
		t.Fatal("a signed-out profile has an account")
	}
	if err := saveSignIn(testApp.dir, storedSession(f)); err != nil {
		t.Fatal(err)
	}
	src = testApp.signInSource(cfg)
	mine := auth.AccountKey(f.srv.URL, "u-1")
	if got := src.Account(); got != mine {
		t.Fatalf("account = %q, want u-1's", got)
	}
	if token, err := src.Token(t.Context(), mine); err != nil || token != fakeUserToken("u-1") {
		t.Fatalf("token = %q, %v", token, err)
	}
	if token, err := src.Token(t.Context(), auth.AccountKey(f.srv.URL, "u-2")); err != nil || token != "" {
		t.Fatalf("another account's token = %q, %v", token, err)
	}
	if err := auth.MarkRetired(testApp.dir, config.DefaultProfile, ""); err != nil {
		t.Fatal(err)
	}
	if token, err := src.Token(t.Context(), mine); err != nil || token != "" {
		t.Fatalf("a retired sign-in's token = %q, %v", token, err)
	}
	serverKeyProfile(t)
	if got := testApp.signInSource(cfg).Account(); got != sendas.NoPersonLane {
		t.Fatalf("a server-key profile has account %q, want no person's lane", got)
	}
}

func TestTheSignInSourceFollowsASwitchAtOnce(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if err := saveSignIn(testApp.dir, storedSession(f)); err != nil {
		t.Fatal(err)
	}
	src := testApp.signInSource(cfg)
	if got := src.Account(); got != auth.AccountKey(f.srv.URL, "u-1") {
		t.Fatalf("account = %q, want u-1's", got)
	}
	if got := src.Account(); got != auth.AccountKey(f.srv.URL, "u-1") {
		t.Fatalf("cached account = %q, want u-1's", got)
	}
	if err := saveSignIn(testApp.dir, storedSessionOf(f, "u-2")); err != nil {
		t.Fatal(err)
	}
	if got := src.Account(); got != auth.AccountKey(f.srv.URL, "u-2") {
		t.Fatalf("after a switch, account = %q, want u-2's", got)
	}
	serverKeyProfile(t)
	if got := src.Account(); got != sendas.NoPersonLane {
		t.Fatalf("after a switch to a server key, account = %q, want no person's lane", got)
	}
	if err := config.UpdateProfile(testApp.dir, config.DefaultProfile, func(p *config.Profile) { p.SetServerKeySignIn(false, "") }); err != nil {
		t.Fatal(err)
	}
	if got := src.Account(); got != auth.AccountKey(f.srv.URL, "u-2") {
		t.Fatalf("back on the sign-in, account = %q, want u-2's", got)
	}
	if err := auth.DeleteCredential(testApp.dir, config.DefaultProfile); err != nil {
		t.Fatal(err)
	}
	if got := src.Account(); got != "" {
		t.Fatalf("after a sign-out, account = %q", got)
	}
}

func TestTheSignInSourceReadsASwitchAndBackAtAnotherGeneration(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if err := saveSignIn(testApp.dir, storedSession(f)); err != nil {
		t.Fatal(err)
	}
	src := testApp.signInSource(cfg)
	mine := auth.AccountKey(f.srv.URL, "u-1")
	account, gen := src.Lane()
	if account != mine || gen == 0 {
		t.Fatalf("Lane = %q at %d, want u-1's at a generation", account, gen)
	}
	if err := saveSignIn(testApp.dir, storedSessionOf(f, "u-2")); err != nil {
		t.Fatal(err)
	}
	if err := saveSignIn(testApp.dir, storedSession(f)); err != nil {
		t.Fatal(err)
	}
	if again, at := src.Lane(); again != mine || at != gen+2 {
		t.Fatalf("after a switch and back, Lane = %q at %d, want u-1's at %d", again, at, gen+2)
	}
}

func TestTheSignInSourceReadsAServerKeyRoundTripAtAnotherGeneration(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if err := saveSignIn(testApp.dir, storedSession(f)); err != nil {
		t.Fatal(err)
	}
	src := testApp.signInSource(cfg)
	mine := auth.AccountKey(f.srv.URL, "u-1")
	account, gen := src.Lane()
	if account != mine {
		t.Fatalf("Lane = %q, want u-1's", account)
	}
	serverKeyProfile(t)
	if err := config.UpdateProfile(testApp.dir, config.DefaultProfile, func(p *config.Profile) { applyLogin(p, cfg, mine) }); err != nil {
		t.Fatal(err)
	}
	if again, at := src.Lane(); again != mine || at != gen+2 {
		t.Fatalf("after a server key and back, Lane = %q at %d, want u-1's at %d", again, at, gen+2)
	}
}

func TestAccountReadsTheProfileAndTheSignInAsOne(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	if err := saveSignIn(testApp.dir, storedSession(f)); err != nil {
		t.Fatal(err)
	}
	if err := config.UpdateFile(testApp.dir, func(*config.File) {}); err != nil {
		t.Fatal(err)
	}
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	src := testApp.signInSource(cfg)
	switched := false
	src.betweenReads = func() {
		if !switched {
			switched = true
			serverKeyProfile(t)
		}
	}
	if got := src.Account(); got != sendas.AccountUnreadable {
		t.Fatalf("with the profile switched mid-read, account = %q; want it read again", got)
	}
	if got := src.Account(); got != sendas.NoPersonLane {
		t.Fatalf("read again, account = %q; want no person's lane", got)
	}
}

func TestTheRelayIsToldWhenTheSignInMovesMidRead(t *testing.T) {
	const authURL = "https://api.example.com"
	dir := t.TempDir()
	seedProfileWithProject(t, dir, t.TempDir(), "user-a", false)
	src := &signInSource{cfg: &config.Config{Dir: dir, ProfileName: config.DefaultProfile}}
	account, before := src.Lane()
	signIn := func(user, session string) {
		t.Helper()
		if err := auth.UpdateCredential(dir, config.DefaultProfile, &auth.Credential{AuthURL: authURL, UserID: user, SessionID: session}); err != nil {
			t.Fatal(err)
		}
	}
	signIn("user-a", "refreshed")
	moved := false
	src.betweenReads = func() {
		if !moved {
			moved = true
			signIn("user-b", "b")
			signIn("user-a", "back")
		}
	}
	if got, gen := src.Lane(); got != sendas.AccountUnreadable {
		t.Fatalf("Lane = %q at %d after %d, though the sign-in left and came back mid-read; the relay cannot fence what it is not told", got, gen, before)
	}
	if got, gen := src.Lane(); got != account || gen == before {
		t.Fatalf("read again, Lane = %q at %d; want %q at a later generation than %d", got, gen, account, before)
	}
}

func TestAHookReadsTheProfileAndTheSignInAsOne(t *testing.T) {
	for _, path := range []struct {
		name string
		bind func() *spool.Spool
	}{
		{"hook", func() *spool.Spool {
			p := testApp.hookProfile()
			s := testApp.openSpool()
			s.Bind(p.Account)
			return s
		}},
		{"push", func() *spool.Spool { return testApp.pushEnv().Spool }},
	} {
		t.Run(path.name, func(t *testing.T) {
			f := newFakeAuth(t)
			authSandbox(t, f)
			if err := saveSignIn(testApp.dir, storedSessionOf(f, "u-a")); err != nil {
				t.Fatal(err)
			}
			if err := config.UpdateFile(testApp.dir, func(*config.File) {}); err != nil {
				t.Fatal(err)
			}
			testApp.betweenProfileReads = func() {
				if err := saveSignIn(testApp.dir, storedSessionOf(f, "u-b")); err != nil {
					t.Fatal(err)
				}
			}
			t.Cleanup(func() { testApp.betweenProfileReads = nil })
			s := path.bind()
			if err := s.Append(spool.Event{Name: "a-event"}); err != nil {
				t.Fatal(err)
			}
			if got := queued(t, s); len(got) != 0 {
				t.Fatalf("with the sign-in replaced mid-read, queued %+v; want the event lost, not person b's", got)
			}
			losses, err := spool.ReadLosses(filepath.Join(testApp.stateDir, spool.Dir), time.Now())
			if err != nil || !maps.Equal(losses.Counts, map[string]int{sendas.LostUnreadable: 1}) {
				t.Fatalf("losses = %v, %v; want one unreadable", losses.Counts, err)
			}
		})
	}
}

func TestDoctorReadsTheRelaysLossesByReason(t *testing.T) {
	useConfigDir(t, t.TempDir())
	at := time.Now().UTC().Truncate(time.Second)
	losses := relay.OutboxLosses{Counts: map[string]int{"signed_out": 2, "unreadable": 1}, Last: at}
	if err := config.WriteJSON(filepath.Join(claim.Dir(testApp.stateDir), relay.OutboxDir, "losses.json"), losses, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := testApp.relayFacts(); !maps.Equal(got.OutboxLosses, losses.Counts) || !got.OutboxLossAt.Equal(at) {
		t.Fatalf("doctor read %v at %v; want %v at %v", got.OutboxLosses, got.OutboxLossAt, losses.Counts, at)
	}
}

func TestDoctorAddsTheHooksLossesToTheRelays(t *testing.T) {
	useConfigDir(t, t.TempDir())
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	losses := relay.OutboxLosses{Counts: map[string]int{"signed_out": 2, "outbox_full": 1, "policy_timeout": 4}, Last: at}
	if err := config.WriteJSON(filepath.Join(claim.Dir(testApp.stateDir), relay.OutboxDir, "losses.json"), losses, 0o600); err != nil {
		t.Fatal(err)
	}
	s := testApp.openSpool()
	if s.CountLost(sendas.LostSignedOut, 3) != nil || s.CountLost(sendas.LostUnreadable, 1) != nil {
		t.Fatal("could not count")
	}
	got := testApp.relayFacts()
	want := map[string]int{"signed_out": 5, "outbox_full": 1, "unreadable": 1, "policy_timeout": 4}
	if !maps.Equal(got.OutboxLosses, want) || !got.OutboxLossAt.After(at) {
		t.Fatalf("doctor read %v at %v; want %v after %v", got.OutboxLosses, got.OutboxLossAt, want, at)
	}
	c := doctor.OutboxCheck(got)
	if !strings.Contains(c.Detail, "5 collected while signed out") || !strings.Contains(c.Detail, "1 collected while the sign-in could not be read") ||
		!strings.Contains(c.Detail, "4 claimed for a destination whose policy or key the relay couldn't read within 15 minutes") {
		t.Fatalf("check = %+v", c)
	}
}

func TestARetiredSignInSendsNothingDoctorCounts(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	if err := saveSignIn(testApp.dir, storedSession(f)); err != nil {
		t.Fatal(err)
	}
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if got := testApp.deliveryCredential(cfg)("", "p1"); got != "your sign-in" {
		t.Fatalf("a working sign-in reads %q", got)
	}
	if err := auth.MarkRetired(testApp.dir, config.DefaultProfile, ""); err != nil {
		t.Fatal(err)
	}
	if got := testApp.deliveryCredential(cfg)("", "p1"); got != "" {
		t.Fatalf("a retired sign-in reads %q, want none", got)
	}
	if got := testApp.signInFix(cfg); got != doctor.RetiredFix {
		t.Fatalf("fix = %q, want %q", got, doctor.RetiredFix)
	}
}

func TestARetirementMarksOnlyTheSignInThatSent(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	if err := saveSignIn(testApp.dir, storedSessionOf(f, "u-2")); err != nil {
		t.Fatal(err)
	}
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	src := testApp.signInSource(cfg)
	mine := auth.AccountKey(f.srv.URL, "u-2")
	if token, err := src.Token(t.Context(), mine); err != nil || token == "" {
		t.Fatalf("token = %q, %v", token, err)
	}
	src.Retired(fakeUserToken("u-1"))
	if auth.Retired(testApp.dir, config.DefaultProfile) {
		t.Fatal("the new sign-in was retired for the old one's refusal")
	}
	src.Retired(fakeUserToken("u-2"))
	if !auth.Retired(testApp.dir, config.DefaultProfile) {
		t.Fatal("the sign-in that sent the refused token was not retired")
	}
}

func TestAccountDoesNotWaitOnTheClient(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	src := testApp.signInSource(cfg)
	src.mu.Lock()
	defer src.mu.Unlock()
	done := make(chan struct{})
	go func() { src.Account(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Account waited on the client lock")
	}
}

func TestARetirementCountsAfterTheSessionRotated(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	if err := saveSignIn(testApp.dir, storedSession(f)); err != nil {
		t.Fatal(err)
	}
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	src := testApp.signInSource(cfg)
	mine := auth.AccountKey(f.srv.URL, "u-1")
	sent, err := src.Token(t.Context(), mine)
	if err != nil || sent == "" {
		t.Fatalf("token = %q, %v", sent, err)
	}
	src.mu.Lock()
	session := src.client.Credential().SessionID
	src.mu.Unlock()
	src.handedOut("an-earlier-token", session)
	src.Retired("an-earlier-token")
	if !auth.Retired(testApp.dir, config.DefaultProfile) {
		t.Fatal("the session that sent the refused token was not retired after it rotated")
	}
}

func TestARetirementIsRecordedAfterAnotherProcessRotated(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	if err := saveSignIn(testApp.dir, storedSession(f)); err != nil {
		t.Fatal(err)
	}
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	src := testApp.signInSource(cfg)
	sent, err := src.Token(t.Context(), auth.AccountKey(f.srv.URL, "u-1"))
	if err != nil || sent == "" {
		t.Fatalf("token = %q, %v", sent, err)
	}
	rotated := storedSession(f)
	rotated.AccessToken, rotated.RefreshToken = rotated.AccessToken+"-2", rotated.RefreshToken+"-2"
	if err := auth.UpdateCredential(testApp.dir, config.DefaultProfile, rotated); err != nil {
		t.Fatal(err)
	}
	src.Retired(sent)
	if !auth.Retired(testApp.dir, config.DefaultProfile) {
		t.Fatal("the retirement was lost to a rotation in another process")
	}
}

func TestASignInForAnotherEnvironmentIsNoDeliveryCredential(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	cred := storedSession(f)
	cred.AuthURL = "https://auth.elsewhere.example.test"
	if err := saveSignIn(testApp.dir, cred); err != nil {
		t.Fatal(err)
	}
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if got := testApp.deliveryCredential(cfg)("", "p1"); got != "" {
		t.Fatalf("another environment's sign-in reads %q, want none", got)
	}
	if got := testApp.signInSource(cfg).Account(); got != auth.AccountKey(cred.AuthURL, "u-1") {
		t.Fatalf("its account = %q, want its own", got)
	}
}

func TestASignInWithNoUserIsNoDeliveryCredential(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	cred := storedSession(f)
	cred.UserID = ""
	if err := saveSignIn(testApp.dir, cred); err != nil {
		t.Fatal(err)
	}
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if got := testApp.deliveryCredential(cfg)("", "p1"); got != "" {
		t.Fatalf("a sign-in with no user reads %q, want none", got)
	}
}

func queued(t *testing.T, s *spool.Spool) map[string]spool.Event {
	t.Helper()
	events, err := s.Peek(100)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]spool.Event{}
	for _, e := range events {
		out[e.Name] = e
	}
	return out
}

func TestAnUnpairedSignInIsNoDeliveryCredential(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	if err := saveSignIn(testApp.dir, storedSession(f)); err != nil {
		t.Fatal(err)
	}
	if err := config.UpdateProfile(testApp.dir, config.DefaultProfile, func(p *config.Profile) {
		p.Account = auth.AccountKey(f.srv.URL, "u-2")
	}); err != nil {
		t.Fatal(err)
	}
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if got := testApp.signInSource(cfg).Account(); got != sendas.AccountUnreadable {
		t.Fatalf("the relay reads the account as %q, want unreadable", got)
	}
	if got := testApp.deliveryCredential(cfg)("", "p1"); got != "" {
		t.Fatalf("an unpaired sign-in reads %q, want none", got)
	}
}
