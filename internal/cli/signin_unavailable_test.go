package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
)

func signInWithAnInterruptedRefresh(t *testing.T, f *fakeAuth) *config.Config {
	t.Helper()
	cred := storedSession(f)
	cred.ExpiresAt, cred.RefreshInDoubtSince = time.Now().Add(-time.Hour), time.Now().Add(-time.Hour)
	if err := saveSignIn(testApp.dir, cred); err != nil {
		t.Fatal(err)
	}
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestAnUnavailableSignInIsNotSignedOutToTheRelay(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	src := testApp.signInSource(signInWithAnInterruptedRefresh(t, f))
	mine := auth.AccountKey(f.srv.URL, "u-1")
	account, gen := src.Lane()
	for range 3 {
		token, err := src.Token(t.Context(), mine)
		if token != "" || !errors.Is(err, api.ErrSignInUnavailable) || errors.Is(err, auth.ErrNotLoggedIn) {
			t.Fatalf("token = %q, %v; want temporarily unavailable", token, err)
		}
		src.Refused(t.Context(), fakeUserToken("u-1"))
	}
	if nowAccount, nowGen := src.Lane(); account != mine || nowAccount != account || nowGen != gen {
		t.Fatalf("lane %q/%d became %q/%d: telemetry would be dropped as signed out", account, gen, nowAccount, nowGen)
	}
	if got, err := auth.LoadCredential(testApp.dir, config.DefaultProfile); err != nil || got.RefreshInDoubtSince.IsZero() {
		t.Fatalf("stored %+v, %v; want the sign-in and its mark kept", got, err)
	}
}

func TestTheRelayGetsATokenOnceTheSignInIsRecovered(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	src := testApp.signInSource(signInWithAnInterruptedRefresh(t, f))
	inner := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/recover") {
			inner.ServeHTTP(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "recovered", "refresh_token": "next", "token_type": "Bearer",
			"expires_in": 3600, "session_id": "s-stored-u-1", "family_id": "s-stored-u-1", "user": map[string]string{"id": "u-1"}})
	})
	if token, err := src.Token(t.Context(), auth.AccountKey(f.srv.URL, "u-1")); err != nil || token != "recovered" {
		t.Fatalf("token = %q, %v", token, err)
	}
}

func TestSetupSignsInAnewOverAnUnavailableSignIn(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	cfg := signInWithAnInterruptedRefresh(t, f)
	if cred, ok, err := testApp.reuseStoredSession(t.Context(), cfg, nil, nil); ok || err != nil || cred != nil {
		t.Fatalf("reuse = %v, %v; want the browser opened", ok, err)
	}
	if _, err := auth.LoadCredential(testApp.dir, config.DefaultProfile); err != nil {
		t.Fatalf("the sign-in must stay until a new one replaces it: %v", err)
	}
}

func TestAnUnavailableSignInIsReportedAsUnavailable(t *testing.T) {
	failure := tokenFailureOf(func() error {
		f := newFakeAuth(t)
		authSandbox(t, f)
		client, err := api.New(signInWithAnInterruptedRefresh(t, f), api.Options{Version: "test"})
		if err != nil {
			t.Fatal(err)
		}
		return client.Refresh(t.Context())
	}(), true)
	if failure == nil || failure.Code != tokenUnavailable {
		t.Fatalf("failure = %+v, want %s", failure, tokenUnavailable)
	}
}

func TestSetupRevokesAnInterruptedSessionOnlyOnTheSafeRoute(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusUnauthorized, http.StatusNotFound, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			f := newFakeAuth(t)
			authSandbox(t, f)
			cfg := signInWithAnInterruptedRefresh(t, f)
			fresh := storedSession(f)
			fresh.SessionID = "s-new"
			fresh.RefreshToken = refreshTokenPrefix + "new"
			inner := f.srv.Config.Handler
			called := make(chan bool, 1)
			f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/auth/user/revoke/interrupted" {
					inner.ServeHTTP(w, r)
					return
				}
				var body struct {
					RefreshToken string `json:"refresh_token"`
				}
				stored, err := auth.LoadCredential(testApp.dir, cfg.ProfileName)
				valid := err == nil && stored.SessionID == fresh.SessionID &&
					r.Method == http.MethodPost && r.Header.Get("Authorization") == "" &&
					json.NewDecoder(r.Body).Decode(&body) == nil && body.RefreshToken == storedSession(f).RefreshToken
				select {
				case called <- valid:
				default:
					t.Error("duplicate revocation")
				}
				w.WriteHeader(status)
				if status == http.StatusOK {
					w.Write([]byte(`{"enforcement":"ENFORCED"}`))
				}
			})
			if _, ok, err := testApp.reuseStoredSession(t.Context(), cfg, nil, nil); ok || err != nil {
				t.Fatal("expected a fresh login", err)
			}
			var warnings bytes.Buffer
			if err := testApp.storeLogin(t.Context(), cfg, fresh, nil, &warnings); err != nil {
				t.Fatal(err)
			}
			select {
			case ok := <-called:
				if !ok {
					t.Fatal("wrong credential, bearer, method or ordering")
				}
			default:
				t.Fatal("missing interrupted revoke")
			}
			if f.revokes.Load() != 0 {
				t.Fatal("fell back to a family-wide revoke")
			}
			if strings.Contains(warnings.String(), "previous session may still be active") != (status != http.StatusOK) {
				t.Fatalf("warnings: %q", warnings.String())
			}
		})
	}
}
