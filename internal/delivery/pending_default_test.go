package delivery

import (
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func TestAnEventAwaitingTheDefaultIsKeptThenSentOnceTheDefaultExists(t *testing.T) {
	t.Parallel()
	m := newRoutedMachine(t)
	m.createState(config.DefaultProfile, aliceLane, []routing.Team{orgTeam("org-a", "team-a", "github.com/acme/*")}, nil)
	st, _, err := routing.Load(m.state, config.DefaultProfile)
	if err != nil {
		t.Fatal(err)
	}
	srv, sent := recordingIngest(t, http.StatusOK)
	cfg := &config.Config{OTLPURL: srv.URL, ProfileName: config.DefaultProfile}
	signIn := &fakeSignIn{account: aliceLane, token: "tok-alice"}

	outside := routedEvent(aliceLane, config.DefaultProfile, "", "", semconv.TermaToolCallEvent)
	outside.AwaitState = st.StateID
	unlisted := routedEvent(aliceLane, config.DefaultProfile, "", "github.com/someone/else", semconv.TermaToolCallEvent)
	unlisted.AwaitState = st.StateID
	m.queueRaw(outside, unlisted)

	res := m.router(signIn).Flush(t.Context(), m.spool, cfg, true, 0)
	if res.Sent != 0 || res.Unroutable != 0 || res.Lost() || len(sent()) != 0 || m.pending() != 2 {
		t.Fatalf("before the default exists: res=%+v sent=%d pending=%d, want both kept", res, len(sent()), m.pending())
	}

	m.updateState(config.DefaultProfile, aliceLane, func(s *routing.State) error {
		_, err := s.Select(personalTeam())
		return err
	})
	res = m.router(signIn).Flush(t.Context(), m.spool, cfg, true, 0)
	got := sent()
	if res.Sent != 2 || len(got) == 0 || m.pending() != 0 {
		t.Fatalf("after the default exists: res=%+v sent=%d pending=%d, want both sent", res, len(got), m.pending())
	}
	for _, r := range got {
		if r.project != "team-personal" {
			t.Fatalf("delivered to %q, want the default project", r.project)
		}
	}
}

func TestAnEventAwaitingTheDefaultOfAReplacedStateIsDropped(t *testing.T) {
	t.Parallel()
	m := newRoutedMachine(t)
	m.createState(config.DefaultProfile, aliceLane, []routing.Team{personalTeam()}, nil)
	srv, sent := recordingIngest(t, http.StatusOK)

	stale := routedEvent(aliceLane, config.DefaultProfile, "", "", semconv.TermaToolCallEvent)
	stale.AwaitState = "an-earlier-state"
	m.queueRaw(stale)
	res := m.router(&fakeSignIn{account: aliceLane, token: "tok-alice"}).Flush(
		t.Context(), m.spool, &config.Config{OTLPURL: srv.URL, ProfileName: config.DefaultProfile}, true, 0)
	if res.Sent != 0 || res.Unroutable != 1 || len(sent()) != 0 || m.pending() != 0 {
		t.Fatalf("Flush = %+v, sent = %d, pending = %d; want the event of a replaced state dropped", res, len(sent()), m.pending())
	}
	losses, err := spool.ReadLosses(filepath.Join(m.state, spool.Dir), time.Now())
	if err != nil || losses.Counts[LossNoDestination] != 1 {
		t.Fatalf("no_destination losses = %v, %v; want 1", losses.Counts, err)
	}
}

func TestAReleasedCLIBacklogSurvivesAFlushBeforeTheRepairConfirmsItsDefault(t *testing.T) {
	t.Parallel()
	m := newRoutedMachine(t)
	released := personalTeam()
	released.Policy.Default, released.Policy.DefaultKnown = false, false
	enr := m.createState(config.DefaultProfile, aliceLane, []routing.Team{released}, nil)
	srv, sent := recordingIngest(t, http.StatusOK)
	cfg := &config.Config{OTLPURL: srv.URL, ProfileName: config.DefaultProfile}
	signIn := &fakeSignIn{account: aliceLane, token: "tok-alice"}
	m.queueRaw(routedEvent(aliceLane, config.DefaultProfile, enr["team-personal"], "", semconv.TermaToolCallEvent),
		routedEvent(aliceLane, config.DefaultProfile, enr["team-personal"], "github.com/someone/else", semconv.TermaToolCallEvent))

	res := m.router(signIn).Flush(t.Context(), m.spool, cfg, true, 0)
	if res.Sent != 0 || res.Discarded != 0 || res.Lost() || len(sent()) != 0 || m.pending() != 2 {
		t.Fatalf("before the repair: res=%+v sent=%d pending=%d, want the backlog kept", res, len(sent()), m.pending())
	}

	m.updateState(config.DefaultProfile, aliceLane, func(s *routing.State) error {
		_, _, err := s.EnsureDefault(released.OrganizationID, released.AuthURL, personalTeam())
		return err
	})
	res = m.router(signIn).Flush(t.Context(), m.spool, cfg, true, 0)
	if got := sent(); res.Sent != 2 || len(got) == 0 || m.pending() != 0 || got[0].project != "team-personal" {
		t.Fatalf("after the repair: res=%+v sent=%v pending=%d, want the backlog delivered to the default", res, got, m.pending())
	}
}
