package history

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type withdrawingSource struct {
	stubHistorySource
	withdrawn *atomic.Bool
	reads     atomic.Int32
}

func (w *withdrawingSource) ReadHistory(ctx context.Context, file agents.HistoryFile, opts agents.HistoryReadOptions, emit func(agents.HistorySegment) error) error {
	uploading := w.reads.Add(1) > 1
	return w.stubHistorySource.ReadHistory(ctx, file, opts, func(seg agents.HistorySegment) error {
		err := emit(seg)
		if uploading {
			w.withdrawn.Store(true)
		}
		return err
	})
}

func TestHistoryStopsWhenTheDefaultIsNoLongerConfirmedBeforeTheAttempt(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	confirmed := routing.State{
		Account: "acc1",
		Teams: []routing.Team{{
			EnrollmentID: "enr-p", TeamID: "team-p", OrganizationID: "org-p", Personal: true, AuthURL: "https://auth.example.com",
			Policy: config.Policy{Mode: config.ModeGlobal, Default: true, DefaultKnown: true, IncludePrompts: true, IncludeToolContent: true, OrganizationID: "org-p", TeamID: "team-p", AuthURL: "https://auth.example.com", FetchedAt: now},
		}},
	}
	withdrawnState := confirmed
	withdrawnState.Teams = []routing.Team{confirmed.Teams[0]}
	withdrawnState.Teams[0].Policy.Default = false

	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	var withdrawn atomic.Bool
	outsideDir := t.TempDir()
	src := &withdrawingSource{withdrawn: &withdrawn, stubHistorySource: stubHistorySource{
		source:   "claude",
		files:    []agents.HistoryFile{{SourceSystem: "claude", SessionID: "s-outside", ModTime: now.Add(-3 * time.Hour)}},
		segments: map[string][]agents.HistorySegment{"s-outside": {makeNativeSegment("claude", "s-outside", outsideDir, "outside git", now.Add(-3*time.Hour))}},
	}}
	sum, err := Upload(context.Background(), Options{
		StateDir: t.TempDir(), Profile: "default", Account: "acc1", AuthURL: "https://auth.example.com", Version: "test",
		State: confirmed, Sources: []agents.HistorySource{src}, Filter: relay.NewContentFilter(nil), Holdings: stubHoldings{},
		ReloadState: func() (routing.State, error) {
			if withdrawn.Load() {
				return withdrawnState, nil
			}
			return confirmed, nil
		},
		Transport:   &Transport{Version: "test", HTTP: srv.Client(), SignIn: &fakeSignIn{account: "acc1", tokens: []string{"tok"}}, BytesPerSec: 1 << 30},
		EndpointFor: func(string) string { return srv.URL },
		Now:         func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 0 || sum.SentSessions != 0 || sum.SkippedSessions[SkipPolicyChanged] != 1 {
		t.Fatalf("summary %+v after %d requests; want the session stopped before any upload once the default was no longer confirmed", sum, requests.Load())
	}
}
