package policy

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

func testGuide() api.CoachGuide {
	body := "<!-- terma-coach version: 4 -->\n<!-- terma-coach guide: example -->\n"
	for _, name := range coach.Sections {
		body += "<!-- section: " + name + " -->\n" + name + " text\n"
	}
	return api.CoachGuide{GuideID: "example", Version: 4, FormatMajor: coach.FormatMajor, Body: body, ETag: `"rev4"`}
}

func TestSyncCoachGuideCachesByAccountAndRevalidates(t *testing.T) {
	g := testGuide()
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/coach/guide" || r.Header.Values("X-Mirador-Project") != nil {
			t.Errorf("expected a projectless guide request, got %s, project present = %v", r.URL.Path, r.Header.Values("X-Mirador-Project") != nil)
		}
		if requests.Add(1) == 2 {
			if r.Header.Get("If-None-Match") != g.ETag {
				t.Error("missing cached ETag")
			}
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_ = json.NewEncoder(w).Encode(g)
	}))
	defer srv.Close()
	cfg, account, _ := notifySetUp(t, srv.URL)
	cfg.Account = account
	syncGuide := func() coach.Envelope {
		t.Helper()
		if err := (Source{}).SyncCoachGuide(t.Context(), cfg, cfg.StateDir); err != nil {
			t.Fatal(err)
		}
		e, _, ok := coach.ReadEnvelope(cfg.StateDir, account)
		if !ok || e.Env != srv.URL || e.ETag != g.ETag || e.Body != g.Body || e.FetchedAt.IsZero() {
			t.Fatal("wrong guide envelope")
		}
		return e
	}
	first := syncGuide()
	if d := coach.Load(cfg.StateDir, account); d.Source != coach.SourceServer || d.ID != g.GuideID || d.Version != g.Version {
		t.Fatal("server guide not selected")
	}
	if syncGuide() != first || requests.Load() != 2 {
		t.Fatal("304 changed the cached guide")
	}
	if cfg.ProjectID != project || cfg.OrganizationID != org {
		t.Fatal("sync changed the selected project")
	}
}

func TestSyncCoachGuideIgnoresETagFromAnotherEnvironment(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Values("If-None-Match") != nil {
			t.Error("sent another environment's ETag")
		}
		_ = json.NewEncoder(w).Encode(testGuide())
	}))
	defer srv.Close()
	cfg, account, _ := notifySetUp(t, srv.URL)
	cfg.Account = account
	g := testGuide()
	if err := coach.Publish(cfg.StateDir, coach.Envelope{
		Account: account, Env: "https://other.invalid", GuideID: g.GuideID, Version: g.Version,
		FormatMajor: g.FormatMajor, ETag: g.ETag, Body: g.Body,
	}, nil); err != nil {
		t.Fatal(err)
	}
	if err := (Source{}).SyncCoachGuide(t.Context(), cfg, cfg.StateDir); err != nil {
		t.Fatal(err)
	}
	if e, _, ok := coach.ReadEnvelope(cfg.StateDir, account); !ok || e.Env != cfg.APIURL {
		t.Fatal("guide was not refreshed for the current environment")
	}
}

func TestSyncCoachGuideClassifiesRefusals(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   notifications.Refusal
	}{
		{http.StatusNotFound, notifications.Unsupported},
		{http.StatusNotImplemented, notifications.Unsupported},
		{http.StatusUnauthorized, notifications.SignedOut},
		{http.StatusForbidden, notifications.SignedOut},
		{http.StatusTooManyRequests, notifications.Throttled},
		{http.StatusInternalServerError, notifications.Transient},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "12")
				w.WriteHeader(tc.status)
			}))
			defer srv.Close()
			cfg, account, _ := notifySetUp(t, srv.URL)
			cfg.Account = account
			err := (Source{}).SyncCoachGuide(t.Context(), cfg, cfg.StateDir)
			fe, ok := errors.AsType[*notifications.FetchError](err)
			if !ok || fe.Refusal != tc.want || tc.want == notifications.Throttled && fe.RetryAfter != 12*time.Second {
				t.Fatalf("status %d: %+v", tc.status, err)
			}
		})
	}
}

func TestSyncCoachGuideRejectsUnpairedOrServerCredentials(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }))
	defer srv.Close()
	cfg, account, _ := notifySetUp(t, srv.URL)
	cfg.Account = account
	for _, tc := range []struct {
		change func(*config.Config)
		want   error
	}{
		{func(c *config.Config) { c.ServerKeySignIn = true }, ErrServerKeyCoachGuide},
		{func(c *config.Config) { c.APIKey = "fixture" }, ErrServerKeyCoachGuide},
		{func(c *config.Config) { c.Account = "" }, auth.ErrNotLoggedIn},
		{func(c *config.Config) { c.Account = auth.AccountKey(c.AuthURL, "other") }, auth.ErrNotLoggedIn},
		{func(c *config.Config) { c.ProfileName = "signed-out" }, auth.ErrNotLoggedIn},
	} {
		other := *cfg
		tc.change(&other)
		err := (Source{}).SyncCoachGuide(t.Context(), &other, cfg.StateDir)
		if refusal, _ := notifications.RefusalOf(err); refusal != notifications.SignedOut || !errors.Is(err, tc.want) {
			t.Errorf("refusal %v, err %v, want signed out with %v", refusal, err, tc.want)
		}
	}
}

func TestSyncCoachGuideRejectsInvalidResponses(t *testing.T) {
	for name, alter := range map[string]func(*api.CoachGuide){
		"format":  func(g *api.CoachGuide) { g.FormatMajor++ },
		"version": func(g *api.CoachGuide) { g.Version++ },
		"id":      func(g *api.CoachGuide) { g.GuideID = "another" },
		"body":    func(g *api.CoachGuide) { g.Body = "broken" },
	} {
		t.Run(name, func(t *testing.T) {
			g := testGuide()
			alter(&g)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(g) }))
			defer srv.Close()
			cfg, account, _ := notifySetUp(t, srv.URL)
			cfg.Account = account
			err := (Source{}).SyncCoachGuide(t.Context(), cfg, cfg.StateDir)
			if fe, ok := errors.AsType[*notifications.FetchError](err); !ok || fe.Refusal != notifications.Transient {
				t.Fatalf("invalid guide: %v", err)
			}
			if _, err := os.Stat(coach.ServerPath(cfg.StateDir, account)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected cache: %v", err)
			}
		})
	}
}

func TestSyncCoachGuideDiscardsASupersededFetch(t *testing.T) {
	for _, user := range []string{"another-user", "same-user"} {
		t.Run(user, func(t *testing.T) {
			cfg := setUp(t, "")
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				cred, err := auth.LoadCredential(cfg.Dir, cfg.ProfileName)
				if err != nil {
					t.Error(err)
					return
				}
				if err := auth.DeleteCredential(cfg.Dir, cfg.ProfileName); err != nil {
					t.Error(err)
					return
				}
				cred.UserID, cred.SessionID = user, "new-session"
				if _, err := auth.SaveCredential(cfg.Dir, cfg.ProfileName, cred); err != nil {
					t.Error(err)
					return
				}
				_ = json.NewEncoder(w).Encode(testGuide())
			}))
			defer srv.Close()
			cfg.AuthURL, cfg.APIURL = srv.URL, srv.URL
			cred := &auth.Credential{AuthURL: srv.URL, SessionID: "first-session", UserID: "same-user", AccessToken: "fixture", ExpiresAt: time.Now().Add(time.Hour)}
			if _, err := auth.SaveCredential(cfg.Dir, cfg.ProfileName, cred); err != nil {
				t.Fatal(err)
			}
			cfg.Account = cred.Account()
			err := (Source{}).SyncCoachGuide(t.Context(), cfg, cfg.StateDir)
			if !errors.Is(err, coach.ErrSuperseded) {
				t.Fatalf("account changed: %v", err)
			}
			if _, err := os.Stat(coach.ServerPath(cfg.StateDir, cred.Account())); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected cache: %v", err)
			}
		})
	}
}
