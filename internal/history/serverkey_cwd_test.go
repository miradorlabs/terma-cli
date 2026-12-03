package history

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/relay"
)

func TestAServerKeyLaneSkipsSegmentsWithNoOrARelativeWorkingDirectory(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	st := singleTeamRoutingState(now, "no_person", "org-a", "team-a", "github.com/org-a/repo-a", true, true)
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	empty := makeNativeSegment("claude", "s-empty", "", "EMPTY_CWD", now.Add(-3*time.Hour))
	empty.FallbackRepoURL = "https://github.com/org-a/repo-a.git"
	relative := makeNativeSegment("claude", "s-relative", "repo-a", "RELATIVE_CWD", now.Add(-2*time.Hour))
	relative.FallbackRepoURL = "https://github.com/org-a/repo-a.git"
	src := &stubHistorySource{
		source: "claude",
		files: []agents.HistoryFile{
			{SourceSystem: "claude", SessionID: "s-empty", ModTime: now.Add(-3 * time.Hour)},
			{SourceSystem: "claude", SessionID: "s-relative", ModTime: now.Add(-2 * time.Hour)},
		},
		segments: map[string][]agents.HistorySegment{"s-empty": {empty}, "s-relative": {relative}},
	}
	sum, err := Upload(context.Background(), Options{
		StateDir: t.TempDir(), Profile: "default", Account: "no_person", AuthURL: "https://auth.example.com", Version: "test",
		ServerKey: true, ServerKeyTeam: "team-a", ServerKeyAuthURL: "https://auth.example.com",
		ServerKeyFor: func(string) (string, error) { return "key", nil },
		State:        st, Sources: []agents.HistorySource{src}, Filter: relay.NewContentFilter(nil), Holdings: stubHoldings{},
		Transport:   &Transport{Version: "test", HTTP: srv.Client(), BytesPerSec: 1 << 30},
		EndpointFor: func(string) string { return srv.URL },
		Now:         func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 0 || sum.SentSessions != 0 || sum.SkippedSegments[SkipNoCwd] != 1 || sum.SkippedSegments[SkipMissingCwd] != 1 {
		t.Fatalf("summary %+v after %d requests; want both segments skipped as on main", sum, requests.Load())
	}
}
