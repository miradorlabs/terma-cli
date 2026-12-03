package history

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func TestAnUnreadableCheckoutIsSkippedNotSentToTheDefault(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("POSIX permission test")
	}
	t.Parallel()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	parent := t.TempDir()
	checkout := filepath.Join(parent, "repo")
	if err := os.Mkdir(checkout, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })
	st := routing.State{
		Account: "acc1",
		Teams: []routing.Team{{
			EnrollmentID: "enr-p", TeamID: "team-p", OrganizationID: "org-p", Personal: true, AuthURL: "https://auth.example.com",
			Policy: config.Policy{Mode: config.ModeGlobal, Default: true, DefaultKnown: true, IncludePrompts: true, IncludeToolContent: true, OrganizationID: "org-p", TeamID: "team-p", AuthURL: "https://auth.example.com", FetchedAt: now},
		}},
	}
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	src := &stubHistorySource{
		source:   "claude",
		files:    []agents.HistoryFile{{SourceSystem: "claude", SessionID: "s-eacces", ModTime: now.Add(-3 * time.Hour)}},
		segments: map[string][]agents.HistorySegment{"s-eacces": {makeNativeSegment("claude", "s-eacces", checkout, "UNREADABLE_CHECKOUT", now.Add(-3*time.Hour))}},
	}
	sum, err := Upload(context.Background(), Options{
		StateDir: t.TempDir(), Profile: "default", Account: "acc1", AuthURL: "https://auth.example.com", Version: "test",
		State: st, Sources: []agents.HistorySource{src}, Filter: relay.NewContentFilter(nil), Holdings: stubHoldings{},
		Transport:   &Transport{Version: "test", HTTP: srv.Client(), SignIn: &fakeSignIn{account: "acc1", tokens: []string{"tok"}}, BytesPerSec: 1 << 30},
		EndpointFor: func(string) string { return srv.URL },
		Now:         func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 0 || sum.SentSessions != 0 || sum.SkippedSegments[SkipMissingCwd] != 1 {
		t.Fatalf("summary %+v after %d requests; want the unreadable checkout skipped as missing_cwd, as on main", sum, requests.Load())
	}
}
