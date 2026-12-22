package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
)

type rotatingServer struct {
	mu        sync.Mutex
	current   int
	spent     []string
	presented []string
}

func (s *rotatingServer) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != tokenPath {
		w.Write([]byte(`{}`))
		return
	}
	var body tokenRequest
	_ = json.NewDecoder(r.Body).Decode(&body)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.presented = append(s.presented, body.RefreshToken)
	switch {
	case body.RefreshToken == fmt.Sprintf("refresh-%d", s.current):
		s.spent = append(s.spent, body.RefreshToken)
		s.current++
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": fmt.Sprintf("access-%d", s.current), "refresh_token": fmt.Sprintf("refresh-%d", s.current),
			"token_type": "Bearer", "expires_in": 3600, "session_id": "session-test", "family_id": "session-test",
			"user": map[string]string{"id": "user-1"},
		})
	case slices.Contains(s.spent, body.RefreshToken):
		w.WriteHeader(http.StatusConflict)
		w.Write([]byte(`{"error":{"code":"ABORTED","reason":"REFRESH_SUPERSEDED","message":"superseded"}}`))
	default:
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error":{"code":"UNAUTHENTICATED","message":"invalid refresh token"}}`))
	}
}

func (s *rotatingServer) sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.presented...)
}

func failSaves(t *testing.T, n int) {
	t.Helper()
	update := updateCredential
	var mu sync.Mutex
	updateCredential = func(tx *auth.Tx, profile string, cred *auth.Credential) error {
		mu.Lock()
		failing := n > 0
		n--
		mu.Unlock()
		if failing {
			return errors.New("disk full")
		}
		return update(tx, profile, cred)
	}
	t.Cleanup(func() { updateCredential = update })
}

func unsavedRotation(t *testing.T, failures int) (a, b *Client, srv *rotatingServer) {
	t.Helper()
	srv = &rotatingServer{}
	ts := httptest.NewServer(http.HandlerFunc(srv.serve))
	t.Cleanup(ts.Close)
	a = newTestClient(t, ts.URL, &auth.Credential{AccessToken: "access-0", RefreshToken: "refresh-0",
		ExpiresAt: time.Now().Add(-time.Hour), UserID: "user-1"}, "")
	b = newTestClientInDir(t, a.dir, ts.URL)
	failSaves(t, failures)
	if err := a.Refresh(context.Background()); err == nil {
		t.Fatal("the rotation was stored by a store that fails")
	}
	if got := a.Credential().RefreshToken; got != "refresh-1" {
		t.Fatalf("the renewing process holds %q, want the live refresh-1", got)
	}
	return a, b, srv
}

func TestAPeerNeverEndsASignInAnotherLiveProcessRenewedButCouldNotSave(t *testing.T) {
	a, b, srv := unsavedRotation(t, 1)

	errB := b.Refresh(context.Background())
	if !errors.Is(errB, auth.ErrRotationHeld) || errors.Is(errB, auth.ErrNotLoggedIn) {
		t.Fatalf("the peer's refresh = %v, want a retryable error that keeps the sign-in", errB)
	}
	stored, err := auth.LoadCredential(a.dir, config.DefaultProfile)
	if err != nil || stored.RefreshToken != "refresh-0" {
		t.Fatalf("stored %+v, %v; want the sign-in kept for the process holding refresh-1", stored, err)
	}
	if sent := srv.sent(); !slices.Equal(sent, []string{"refresh-0"}) {
		t.Fatalf("presented %v, want only the renewing process's refresh-0", sent)
	}

	if err := a.Refresh(context.Background()); err != nil {
		t.Fatalf("the renewing process's next call = %v, want its pair saved", err)
	}
	if got := storedPair(t, a); got.RefreshToken != "refresh-1" || !got.RefreshInDoubtSince.IsZero() {
		t.Fatalf("stored %+v, want the renewing process's refresh-1 with no doubt", got)
	}
	if err := b.Refresh(context.Background()); err != nil {
		t.Fatalf("the peer's later refresh = %v, want the saved pair adopted", err)
	}
	if got := b.Credential().RefreshToken; got != "refresh-1" {
		t.Fatalf("the peer holds %q, want refresh-1", got)
	}
	if sent := srv.sent(); !slices.Equal(sent, []string{"refresh-0"}) {
		t.Fatalf("presented %v, want only the first refresh", sent)
	}
	if held, _ := filepath.Glob(filepath.Join(a.dir, "refresh-*.lock")); len(held) != 0 {
		t.Fatalf("left %v behind", held)
	}
}

func TestARenewingProcessKeepsWorkingWhileTheStoreStillFails(t *testing.T) {
	a, b, srv := unsavedRotation(t, 2)
	if err := a.Refresh(context.Background()); err != nil {
		t.Fatalf("the renewing process's next call = %v, want it to go on with its live pair", err)
	}
	if got := a.Credential().RefreshToken; got != "refresh-1" {
		t.Fatalf("the renewing process holds %q, want refresh-1", got)
	}
	if err := b.Refresh(context.Background()); !errors.Is(err, auth.ErrRotationHeld) {
		t.Fatalf("the peer's refresh = %v, want it held while the pair is still unsaved", err)
	}
	if err := a.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := b.Refresh(context.Background()); err != nil || b.Credential().RefreshToken != "refresh-1" {
		t.Fatalf("the peer's refresh = %v holding %q, want refresh-1 adopted once the store works", err, b.Credential().RefreshToken)
	}
	if sent := srv.sent(); !slices.Equal(sent, []string{"refresh-0"}) {
		t.Fatalf("presented %v, want only the first refresh", sent)
	}
}

func exitProcess(c *Client) {
	c.mu.Lock()
	holds := c.holds
	c.holds = nil
	c.mu.Unlock()
	for _, release := range holds {
		release()
	}
}

func TestASignInRenewedOnlyByAProcessThatExitedSurvivesSupersededWithinGraceAndEndsPastGrace(t *testing.T) {
	a, b, srv := unsavedRotation(t, 1)
	exitProcess(a)

	err := b.Refresh(context.Background())
	apiErr, ok := errors.AsType[*Error](err)
	if !ok || !apiErr.Superseded() || errors.Is(err, auth.ErrNotLoggedIn) {
		t.Fatalf("the peer's refresh within grace = %v, want transient 409 keeping the sign-in", err)
	}
	stored, loadErr := auth.LoadCredential(a.dir, config.DefaultProfile)
	if loadErr != nil || stored.RefreshToken != "refresh-0" || stored.RefreshInDoubtSince.IsZero() {
		t.Fatalf("stored %+v, %v; want refresh-0 kept in doubt within grace", stored, loadErr)
	}
	if sent := srv.sent(); !slices.Equal(sent, []string{"refresh-0", "refresh-0", "refresh-0"}) {
		t.Fatalf("presented %v, want the peer's superseded refresh-0 twice", sent)
	}

	stored.RefreshInDoubtSince = time.Now().Add(-2 * refreshGraceWindow)
	if err := auth.UpdateCredential(a.dir, config.DefaultProfile, stored); err != nil {
		t.Fatal(err)
	}
	if err := b.Refresh(context.Background()); !errors.Is(err, auth.ErrNotLoggedIn) {
		t.Fatalf("the peer's refresh past grace = %v, want the sign-in ended", err)
	}
	if _, err := auth.LoadCredential(a.dir, config.DefaultProfile); !errors.Is(err, auth.ErrNotLoggedIn) {
		t.Fatalf("the stored sign-in survived past grace: %v", err)
	}
	if held, _ := filepath.Glob(filepath.Join(a.dir, "refresh-*.lock")); len(held) != 0 {
		t.Fatalf("left %v behind", held)
	}
}

func TestAWorkerSharingTheRenewingClientSavesItsPair(t *testing.T) {
	a, b, srv := unsavedRotation(t, 1)
	always := func(_, _ *auth.Credential) bool { return true }
	if err := a.refresh(context.Background(), always); err != nil {
		t.Fatalf("a second refresh in the renewing process = %v, want its pair saved and renewed", err)
	}
	if got := storedPair(t, a); got.RefreshToken != "refresh-2" || !got.RefreshInDoubtSince.IsZero() {
		t.Fatalf("stored %+v, want refresh-2 with no doubt", got)
	}
	if err := b.Refresh(context.Background()); err != nil || b.Credential().RefreshToken != "refresh-2" {
		t.Fatalf("the peer's refresh = %v holding %q, want refresh-2 adopted", err, b.Credential().RefreshToken)
	}
	if sent := srv.sent(); !slices.Equal(sent, []string{"refresh-0", "refresh-1"}) {
		t.Fatalf("presented %v, want each token once", sent)
	}
	if held, _ := filepath.Glob(filepath.Join(a.dir, "refresh-*.lock")); len(held) != 0 {
		t.Fatalf("left %v behind", held)
	}
}

func TestARenewingProcessLetsGoOnceTheMachineSignsInAgain(t *testing.T) {
	a, _, _ := unsavedRotation(t, 1)
	if _, err := auth.SaveCredential(a.dir, config.DefaultProfile, &auth.Credential{AccessToken: "access-new", RefreshToken: "refresh-new",
		ExpiresAt: time.Now().Add(time.Hour), SessionID: "session-new", AuthURL: a.authURL, UserID: "user-1"}); err != nil {
		t.Fatal(err)
	}
	if err := a.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if held, _ := filepath.Glob(filepath.Join(a.dir, "refresh-*.lock")); len(held) != 0 {
		t.Fatalf("kept %v after the machine signed in again", held)
	}
	if a.spent("refresh-0") {
		t.Fatal("refresh-0 is still waiting for a save")
	}
}

func TestARetirementMarkedWhileARenewalWasUnsavedIsKept(t *testing.T) {
	a, _, srv := unsavedRotation(t, 1)
	if err := auth.MarkRetired(a.dir, config.DefaultProfile, "session-test"); err != nil {
		t.Fatal(err)
	}
	if err := a.Get(context.Background(), "/v1/anything", nil, nil); !errors.Is(err, auth.ErrSignInRetired) {
		t.Fatalf("Get = %v, want the sign-in retired", err)
	}
	if !auth.Retired(a.dir, config.DefaultProfile) {
		t.Fatal("saving the unsaved pair dropped the stored retirement")
	}
	if sent := srv.sent(); !slices.Equal(sent, []string{"refresh-0"}) {
		t.Fatalf("presented %v, want only the first refresh", sent)
	}
	if held, _ := filepath.Glob(filepath.Join(a.dir, "refresh-*.lock")); len(held) != 0 {
		t.Fatalf("kept %v for a retired sign-in", held)
	}
}

func TestAnExpiredRenewingClientLetsGoOnceTheMachineSignsInAgain(t *testing.T) {
	a, _, _ := unsavedRotation(t, 1)
	if _, err := auth.SaveCredential(a.dir, config.DefaultProfile, &auth.Credential{AccessToken: "access-new", RefreshToken: "refresh-new",
		ExpiresAt: time.Now().Add(time.Hour), SessionID: "session-new", AuthURL: a.authURL, UserID: "user-1"}); err != nil {
		t.Fatal(err)
	}
	expired := *a.Credential()
	expired.ExpiresAt = time.Now().Add(-time.Hour)
	a.mu.Lock()
	a.credential = &expired
	a.mu.Unlock()
	if err := a.Refresh(context.Background()); !errors.Is(err, auth.ErrNotLoggedIn) {
		t.Fatalf("Refresh = %v, want the old sign-in over", err)
	}
	if held, _ := filepath.Glob(filepath.Join(a.dir, "refresh-*.lock")); len(held) != 0 {
		t.Fatalf("kept %v after the machine signed in again", held)
	}
}

func TestAPendingSaveNeverStallsACallBehindABusyStore(t *testing.T) {
	a, _, _ := unsavedRotation(t, 1)
	wait := unsavedLockWait
	unsavedLockWait = 50 * time.Millisecond
	t.Cleanup(func() { unsavedLockWait = wait })
	held, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- auth.Locked(context.Background(), a.dir, func(*auth.Tx) error {
			close(held)
			<-release
			return nil
		})
	}()
	<-held
	start := time.Now()
	err := a.Refresh(context.Background())
	close(release)
	if err != nil || time.Since(start) > 2*time.Second {
		t.Fatalf("Refresh = %v after %v, want nil without waiting out the busy store", err, time.Since(start))
	}
	if lockErr := <-done; lockErr != nil {
		t.Fatal(lockErr)
	}
	if err := a.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := storedPair(t, a); got.RefreshToken != "refresh-1" {
		t.Fatalf("stored %q, want refresh-1 saved once the store was free", got.RefreshToken)
	}
}

func TestARetiredSignInThatMovedOnIsNeverUsedByThePendingSave(t *testing.T) {
	a, _, srv := unsavedRotation(t, 1)
	if err := auth.UpdateCredential(a.dir, config.DefaultProfile, &auth.Credential{AccessToken: "access-moved", RefreshToken: "refresh-moved",
		ExpiresAt: time.Now().Add(time.Hour), SessionID: "session-test", AuthURL: a.authURL, UserID: "user-1", RetiredAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := a.Get(context.Background(), "/v1/anything", nil, nil); !errors.Is(err, auth.ErrSignInRetired) {
		t.Fatalf("Get = %v, want the sign-in retired", err)
	}
	if !auth.Retired(a.dir, config.DefaultProfile) {
		t.Fatal("the stored retirement was lost")
	}
	if sent := srv.sent(); !slices.Equal(sent, []string{"refresh-0"}) {
		t.Fatalf("presented %v, want only the first refresh", sent)
	}
}
