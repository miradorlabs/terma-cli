package policy

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/notifications"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func TestPendingNotificationsClassifiesRefusals(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   notifications.Refusal
	}{
		{http.StatusNotFound, notifications.Unsupported},
		{http.StatusNotImplemented, notifications.Unsupported},
		{http.StatusTooManyRequests, notifications.Throttled},
		{http.StatusForbidden, notifications.SignedOut},
		{http.StatusUnauthorized, notifications.SignedOut},
		{http.StatusServiceUnavailable, notifications.Transient},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/harness-notifications/pending" || r.Header.Get("X-Mirador-Project") != "project-b" {
				t.Errorf("%s project=%q", r.URL.Path, r.Header.Get("X-Mirador-Project"))
			}
			w.Header().Set("Retry-After", "5")
			w.WriteHeader(tc.status)
		}))
		cfg, account, t2 := notifySetUp(t, srv.URL)
		_, err := (Source{}).PendingNotifications(t.Context(), cfg, account, t2, notifications.Request{Harness: "agent", SessionID: "s"})
		srv.Close()
		got, after := notifications.RefusalOf(err)
		if got != tc.want || tc.want == notifications.Throttled && after != 5*time.Second {
			t.Errorf("%d: refusal %v after %v (%v)", tc.status, got, after, err)
		}
	}
}

func TestPendingNotificationsFailsClosed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("a refused fetch reached the network")
	}))
	defer srv.Close()
	cfg, account, project := notifySetUp(t, srv.URL)
	other := *cfg
	other.ServerKeySignIn = true
	for name, call := range map[string]func() error{
		"another account": func() error {
			_, err := (Source{}).PendingNotifications(t.Context(), cfg, "someone-else", project, notifications.Request{})
			return err
		},
		"a server key": func() error {
			_, err := (Source{}).PendingNotifications(t.Context(), &other, account, project, notifications.Request{})
			return err
		},
	} {
		if got, _ := notifications.RefusalOf(call()); got != notifications.SignedOut {
			t.Errorf("%s: refusal %v", name, got)
		}
	}
}

func notifySetUp(t *testing.T, url string) (*config.Config, string, routing.Project) {
	t.Helper()
	cfg := setUp(t, "")
	cfg.AuthURL, cfg.APIURL = url, url
	cred := &auth.Credential{AccessToken: "user-token-fixture", AuthURL: url, SessionID: "sess-1", UserID: "user-1", ExpiresAt: time.Now().Add(time.Hour)}
	if _, err := auth.SaveCredential(cfg.Dir, cfg.ProfileName, cred); err != nil {
		t.Fatal(err)
	}
	return cfg, cred.Account(), routing.Project{OrganizationID: "org_b", AuthURL: url, ProjectID: "project-b"}
}
