package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const (
	routedAuth = "https://auth.example"
	aliceLane  = "aaaaaaaaaaaaaaaa"
	bobLane    = "bbbbbbbbbbbbbbbb"
)

type routedMachine struct {
	t             *testing.T
	config, state string
	spool         *spool.Spool
}

func newRoutedMachine(t *testing.T) *routedMachine {
	t.Helper()
	m := &routedMachine{t: t, config: t.TempDir(), state: t.TempDir()}
	s, err := spool.Open(filepath.Join(m.state, spool.Dir))
	if err != nil {
		t.Fatal(err)
	}
	m.spool = s
	return m
}

func orgProject(org, id string, entries ...string) routing.Project {
	return routing.Project{
		OrganizationID: org, AuthURL: routedAuth, ProjectID: id,
		Policy: config.Policy{
			Mode: config.ModeRepo, ProjectID: id, OrganizationID: org, AuthURL: routedAuth,
			Repositories: entries, Wildcards: true, Revision: 1, FetchedAt: time.Now().Add(-time.Hour),
			IncludePrompts: true, IncludeToolContent: true,
		},
	}
}

func personalProject() routing.Project {
	t := orgProject("org-me", "project-personal")
	t.Personal = true
	t.Policy.Mode = config.ModeGlobal
	return t
}

func (m *routedMachine) createState(profile, account string, projects []routing.Project, change func(*routing.State, map[string]string) error) map[string]string {
	m.t.Helper()
	enrolled := map[string]string{}
	_, err := routing.Create(m.state, profile, account, func(s *routing.State) error {
		for _, tm := range projects {
			id, err := s.Select(tm)
			if err != nil {
				return err
			}
			enrolled[tm.ProjectID] = id
		}
		if change != nil {
			return change(s, enrolled)
		}
		return nil
	})
	if err != nil {
		m.t.Fatal(err)
	}
	return enrolled
}

func (m *routedMachine) updateState(profile, account string, change func(*routing.State) error) {
	m.t.Helper()
	if _, err := routing.Update(m.state, profile, routing.Expect{Account: account}, change); err != nil {
		m.t.Fatal(err)
	}
}

func (m *routedMachine) queueRaw(events ...spool.Event) {
	m.t.Helper()
	var lines []byte
	for _, e := range events {
		if e.Time.IsZero() {
			e.Time = time.Now()
		}
		line, err := json.Marshal(e)
		if err != nil {
			m.t.Fatal(err)
		}
		lines = append(append(lines, line...), '\n')
	}
	path := filepath.Join(m.state, spool.Dir, spool.EventsFile)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		m.t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(lines); err != nil {
		m.t.Fatal(err)
	}
}

func (m *routedMachine) pending() int {
	n, _, _ := m.spool.Pending()
	return n
}

func (m *routedMachine) router(signIn SignIn) Router {
	return Router{
		ConfigDir: m.config,
		StateDir:  m.state,
		SignIn:    signIn,
	}
}

func routedEvent(account, profile, enrollment, repo, name string) spool.Event {
	e := spool.Event{
		Time:       time.Now(),
		Name:       name,
		Repository: config.Repository{Origin: repo},
		Profile:    profile,
		Enrollment: enrollment,
		Attrs:      map[string]any{},
	}
	if account == sendas.NoPersonLane {
		e.NoPerson = true
	} else {
		e.Account = account
	}
	return e
}

func TestRoutedLaneGateRunsBeforeRoutingStateAndPolicy(t *testing.T) {
	t.Parallel()
	m := newRoutedMachine(t)
	statePath, err := routing.StatePath(m.state, config.DefaultProfile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(statePath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}

	srv, sent := recordingIngest(t, http.StatusOK)
	var stateReads atomic.Int32
	r := m.router(&fakeSignIn{account: aliceLane, token: "tok-alice"})
	r.loadState = func(dir, profile string) (routing.State, bool, error) {
		stateReads.Add(1)
		return routing.Load(dir, profile)
	}

	bobEv := routedEvent(bobLane, config.DefaultProfile, "enr-bob", "github.com/acme/app", semconv.TermaToolCallEvent)
	bobEv.SessionID = "sess-bob"
	bobNoDest := routedEvent(bobLane, config.DefaultProfile, "", "github.com/acme/app", semconv.TermaToolCallEvent)
	serverEv := routedEvent(sendas.NoPersonLane, config.DefaultProfile, "enr-srv", "github.com/acme/app", semconv.TermaToolCallEvent)
	expiredBob := routedEvent(bobLane, config.DefaultProfile, "enr-bob", "github.com/acme/app", semconv.TermaToolCallEvent)
	expiredBob.Time = time.Now().Add(-spool.MaxAge - time.Minute)
	m.queueRaw(bobEv, bobNoDest, serverEv, expiredBob)

	res := r.Flush(t.Context(), m.spool, &config.Config{OTLPURL: srv.URL, ProfileName: config.DefaultProfile}, true, 0)
	if !res.Routed || res.Sent != 0 || res.Held != 3 || res.Expired != 1 || res.Unrouted != 0 || res.Unroutable != 0 || res.Discarded != 0 || res.Err != nil {
		t.Fatalf("Flush = %+v", res)
	}
	if stateReads.Load() != 0 || len(sent()) != 0 {
		t.Fatalf("wrong-lane events touched state=%d sent=%d", stateReads.Load(), len(sent()))
	}
	losses, err := spool.ReadLosses(filepath.Join(m.state, spool.Dir), time.Now())
	if err != nil || losses.Counts[LossNoDestination] != 0 {
		t.Fatalf("losses = %+v, err = %v", losses, err)
	}
	if m.pending() != 3 {
		t.Fatalf("pending = %d, want 3 held events untouched", m.pending())
	}

	for _, tc := range []struct {
		name      string
		serverKey bool
		account   string
	}{
		{"signed-out", false, ""},
		{"unreadable", false, sendas.AccountUnreadable},
		{"mode-skew", false, sendas.NoPersonLane},
	} {
		r2 := m.router(&fakeSignIn{account: tc.account, token: "tok"})
		r2.loadState = func(dir, profile string) (routing.State, bool, error) {
			stateReads.Add(1)
			return routing.Load(dir, profile)
		}
		res2 := r2.Flush(t.Context(), m.spool, &config.Config{OTLPURL: srv.URL, ProfileName: config.DefaultProfile, ServerKeySignIn: tc.serverKey}, true, 0)
		if res2.Sent != 0 || res2.Held != 3 || res2.Unrouted != 0 || stateReads.Load() != 0 {
			t.Fatalf("%s: res=%+v stateReads=%d", tc.name, res2, stateReads.Load())
		}
	}
}

func TestRoutedStateAccountPairingFailsClosed(t *testing.T) {
	t.Parallel()

	t.Run("wrong-account user state fails closed", func(t *testing.T) {
		t.Parallel()
		m := newRoutedMachine(t)
		enr := m.createState(config.DefaultProfile, bobLane, []routing.Project{orgProject("org-a", "project-a", "github.com/acme/app")}, nil)
		srv, sent := recordingIngest(t, http.StatusOK)
		ev := routedEvent(aliceLane, config.DefaultProfile, enr["project-a"], "github.com/acme/app", semconv.TermaToolCallEvent)
		ev.Attrs[hookrun.AttrProjectID] = "project-fallback"
		m.queueRaw(ev)

		res := m.router(&fakeSignIn{account: aliceLane, token: "tok-alice"}).Flush(
			t.Context(), m.spool, &config.Config{OTLPURL: srv.URL, ProfileName: config.DefaultProfile, Project: "project-fallback"}, true, 0)
		if !res.Routed || res.Sent != 0 || res.Held != 1 || res.Unrouted != 1 || res.Discarded != 0 || len(sent()) != 0 {
			t.Fatalf("wrong-account user state: res=%+v sent=%d", res, len(sent()))
		}
	})

	t.Run("user event against no_person state fails closed", func(t *testing.T) {
		t.Parallel()
		m := newRoutedMachine(t)
		enr := m.createState(config.DefaultProfile, sendas.NoPersonLane, []routing.Project{orgProject("org-a", "project-a", "github.com/acme/app")}, nil)
		srv, sent := recordingIngest(t, http.StatusOK)
		m.queueRaw(routedEvent(aliceLane, config.DefaultProfile, enr["project-a"], "github.com/acme/app", semconv.TermaToolCallEvent))

		res := m.router(&fakeSignIn{account: aliceLane, token: "tok-alice"}).Flush(
			t.Context(), m.spool, &config.Config{OTLPURL: srv.URL, ProfileName: config.DefaultProfile}, true, 0)
		if !res.Routed || res.Sent != 0 || res.Held != 1 || res.Unrouted != 1 || len(sent()) != 0 {
			t.Fatalf("user vs no_person state: res=%+v sent=%d", res, len(sent()))
		}
	})

	t.Run("server-key event against user state fails closed", func(t *testing.T) {
		t.Parallel()
		m := newRoutedMachine(t)
		enr := m.createState(config.DefaultProfile, aliceLane, []routing.Project{orgProject("org-a", "project-a", "github.com/acme/app")}, nil)
		if err := keystore.Set(m.config, "project-a", testKey, keystore.Hosts{}); err != nil {
			t.Fatal(err)
		}
		srv, sent := recordingIngest(t, http.StatusOK)
		m.queueRaw(routedEvent(sendas.NoPersonLane, config.DefaultProfile, enr["project-a"], "github.com/acme/app", semconv.TermaToolCallEvent))

		res := m.router(nil).Flush(
			t.Context(), m.spool, &config.Config{OTLPURL: srv.URL, ProfileName: config.DefaultProfile, ServerKeySignIn: true}, true, 0)
		if !res.Routed || res.Sent != 0 || res.Held != 1 || res.Unrouted != 1 || len(sent()) != 0 {
			t.Fatalf("server-key vs user state: res=%+v sent=%d", res, len(sent()))
		}
	})

	t.Run("missing state for event profile fails closed", func(t *testing.T) {
		t.Parallel()
		m := newRoutedMachine(t)
		m.createState("other", aliceLane, []routing.Project{personalProject()}, nil)
		srv, sent := recordingIngest(t, http.StatusOK)
		ev := routedEvent(aliceLane, "missing", "enr-1", "github.com/acme/app", semconv.TermaToolCallEvent)
		ev.Attrs[hookrun.AttrProjectID] = "project-fallback"
		m.queueRaw(ev)

		res := m.router(&fakeSignIn{account: aliceLane, token: "tok-alice"}).Flush(
			t.Context(), m.spool, &config.Config{OTLPURL: srv.URL, ProfileName: "missing", Project: "project-fallback"}, true, 0)
		if !res.Routed || res.Sent != 0 || res.Held != 1 || res.Unrouted != 1 || len(sent()) != 0 {
			t.Fatalf("missing profile state: res=%+v sent=%d", res, len(sent()))
		}
	})

	t.Run("missing all routing states still fails closed for routed event", func(t *testing.T) {
		t.Parallel()
		m := newRoutedMachine(t)
		srv, sent := recordingIngest(t, http.StatusOK)
		ev := routedEvent(aliceLane, config.DefaultProfile, "enr-deleted", "github.com/acme/app", semconv.TermaToolCallEvent)
		ev.Attrs[hookrun.AttrProjectID] = "project-fallback"
		m.queueRaw(ev)

		res := m.router(&fakeSignIn{account: aliceLane, token: "tok-alice"}).Flush(
			t.Context(), m.spool, &config.Config{OTLPURL: srv.URL, ProfileName: config.DefaultProfile, Project: "project-fallback"}, true, 0)
		if res.Sent != 0 || res.Held != 1 || res.Unrouted != 1 || res.Unroutable != 0 || len(sent()) != 0 {
			t.Fatalf("deleted state for routed event: res=%+v sent=%d", res, len(sent()))
		}
	})

	t.Run("corrupt state fails closed", func(t *testing.T) {
		t.Parallel()
		m := newRoutedMachine(t)
		statePath, err := routing.StatePath(m.state, config.DefaultProfile)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(statePath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(statePath, []byte(`{"profile":"default","account":"bad"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		srv, sent := recordingIngest(t, http.StatusOK)
		ev := routedEvent(aliceLane, config.DefaultProfile, "enr-1", "github.com/acme/app", semconv.TermaToolCallEvent)
		ev.Attrs[hookrun.AttrProjectID] = "project-fallback"
		m.queueRaw(ev)

		res := m.router(&fakeSignIn{account: aliceLane, token: "tok-alice"}).Flush(
			t.Context(), m.spool, &config.Config{OTLPURL: srv.URL, ProfileName: config.DefaultProfile, Project: "project-fallback"}, true, 0)
		if !res.Routed || res.Sent != 0 || res.Held != 1 || res.Unrouted != 1 || len(sent()) != 0 {
			t.Fatalf("corrupt state: res=%+v sent=%d", res, len(sent()))
		}
	})
}

func TestRoutedDestinationLessEventsDroppedAndCounted(t *testing.T) {
	t.Parallel()
	m := newRoutedMachine(t)
	m.createState(config.DefaultProfile, aliceLane, []routing.Project{personalProject()}, nil)
	srv, sent := recordingIngest(t, http.StatusOK)

	preAct := spool.Event{
		Time: time.Now(), Name: semconv.TermaCommitEvent, Repository: config.Repository{Origin: "github.com/acme/app"},
		Account: aliceLane, Attrs: map[string]any{hookrun.AttrProjectID: "project-legacy"},
	}
	parked := routedEvent(aliceLane, config.DefaultProfile, "", "github.com/acme/app", semconv.TermaCommitEvent)
	noProfile := routedEvent(aliceLane, "", "enr-orphan", "github.com/acme/app", semconv.TermaCommitEvent)
	m.queueRaw(preAct, parked, noProfile)

	res := m.router(&fakeSignIn{account: aliceLane, token: "tok-alice"}).Flush(
		t.Context(), m.spool, &config.Config{OTLPURL: srv.URL, ProfileName: config.DefaultProfile, Project: "project-legacy"}, true, 0)
	if !res.Routed || res.Sent != 0 || res.Unroutable != 3 || !res.Lost() || res.Held != 0 || len(sent()) != 0 {
		t.Fatalf("Flush = %+v, sent = %d", res, len(sent()))
	}
	if m.pending() != 0 {
		t.Fatalf("pending = %d, want 0", m.pending())
	}
	losses, err := spool.ReadLosses(filepath.Join(m.state, spool.Dir), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if losses.Counts[LossNoDestination] != 3 {
		t.Fatalf("no_destination losses = %d, want 3 (all: %v)", losses.Counts[LossNoDestination], losses.Counts)
	}
}

func TestRoutedRecheckNeverReroutes(t *testing.T) {
	t.Parallel()
	m := newRoutedMachine(t)
	enr := m.createState(config.DefaultProfile, aliceLane, []routing.Project{
		orgProject("org-a", "project-a", "github.com/acme/*"),
		orgProject("org-b", "project-b", "github.com/beta/*"),
		personalProject(),
	}, nil)

	srv, sent := recordingIngest(t, http.StatusOK)
	signIn := &fakeSignIn{account: aliceLane, token: "tok-alice"}
	r := m.router(signIn)
	cfg := &config.Config{OTLPURL: srv.URL, ProfileName: config.DefaultProfile, AuthURL: routedAuth}

	activeEv := routedEvent(aliceLane, config.DefaultProfile, enr["project-a"], "github.com/acme/api", semconv.TermaToolCallEvent)
	endedEv := routedEvent(aliceLane, config.DefaultProfile, "enr-deselected", "github.com/acme/api", semconv.TermaToolCallEvent)
	outsideEv := routedEvent(aliceLane, config.DefaultProfile, enr["project-a"], "", semconv.TermaToolCallEvent)
	m.queueRaw(activeEv, endedEv, outsideEv)

	res := r.Flush(t.Context(), m.spool, cfg, true, 0)
	if res.Sent != 1 || res.Blocked != 0 || res.Held != 0 || res.Discarded != 2 || res.Lost() {
		t.Fatalf("pass 1 = %+v", res)
	}
	if got := sent(); len(got) != 1 || got[0].project != "project-a" {
		t.Fatalf("pass 1 sent = %+v, want only project-a", got)
	}

	m.updateState(config.DefaultProfile, aliceLane, func(s *routing.State) error {
		_, err := s.ApplyRefresh(routing.Refresh{EnrollmentID: enr["project-a"], Epoch: 0, Failure: routing.OrgAccessLost})
		if err != nil {
			return err
		}
		_, err = s.ApplyRefresh(routing.Refresh{EnrollmentID: enr["project-b"], Epoch: 0, Failure: routing.Terminal})
		return err
	})
	m.queueRaw(
		routedEvent(aliceLane, config.DefaultProfile, enr["project-a"], "github.com/acme/api", semconv.TermaToolCallEvent),
		routedEvent(aliceLane, config.DefaultProfile, enr["project-b"], "github.com/beta/repo", semconv.TermaToolCallEvent),
	)
	res4 := r.Flush(t.Context(), m.spool, cfg, true, 0)
	if res4.Sent != 0 || res4.Discarded != 1 || res4.Blocked != 1 || res4.Held != 1 {
		t.Fatalf("pass 4 refused+suspended = %+v", res4)
	}

	m.updateState(config.DefaultProfile, aliceLane, func(s *routing.State) error {
		pol := s.Projects[len(s.Projects)-1].Policy
		pol.Revision = 2
		pol.IncludePrompts, pol.IncludeToolContent = false, false
		_, err := s.ApplyRefresh(routing.Refresh{EnrollmentID: enr["project-personal"], Epoch: 0, Policy: &pol})
		return err
	})
	toolResultEv := routedEvent(aliceLane, config.DefaultProfile, enr["project-personal"], "", semconv.TermaToolResultEvent)
	toolEv := routedEvent(aliceLane, config.DefaultProfile, enr["project-personal"], "", semconv.TermaToolCallEvent)
	toolEv.Attrs[semconv.GenAIToolCallArgumentsKey] = "secret-args"
	toolEv.Attrs[semconv.UserEmailKey] = "alice@example.com"
	m.queueRaw(toolResultEv, toolEv)
	res5 := r.Flush(t.Context(), m.spool, cfg, true, 0)
	if res5.Sent != 1 || res5.Withheld != 1 {
		t.Fatalf("pass 5 content policy = %+v", res5)
	}
	lastBody := sent()[len(sent())-1].body
	if strings.Contains(lastBody, "secret-args") || strings.Contains(lastBody, "alice@example.com") {
		t.Fatalf("withheld attributes leaked: %s", lastBody)
	}
}

func TestRoutedAuthHeadersUserTokenVsServerKey(t *testing.T) {
	t.Parallel()

	t.Run("user token sends X-Mirador-Project and EnrolledUser", func(t *testing.T) {
		t.Parallel()
		m := newRoutedMachine(t)
		enr := m.createState(config.DefaultProfile, aliceLane, []routing.Project{
			orgProject("org-a", "project-a", "github.com/acme/app"),
			personalProject(),
		}, nil)
		srv, sent := recordingIngest(t, http.StatusOK)
		signIn := &fakeSignIn{account: aliceLane, token: "user-tok-1"}
		r := m.router(signIn)
		var userCalls []string
		r.EnrolledUser = func(profile string, project routing.Project, _ string, account string) string {
			userCalls = append(userCalls, profile+"/"+project.ProjectID+"/"+account)
			return "user-alice"
		}
		m.queueRaw(
			routedEvent(aliceLane, config.DefaultProfile, enr["project-a"], "github.com/acme/app", semconv.TermaToolCallEvent),
			routedEvent(aliceLane, config.DefaultProfile, enr["project-personal"], "", semconv.TermaToolCallEvent),
		)

		res := r.Flush(t.Context(), m.spool, &config.Config{OTLPURL: srv.URL, ProfileName: config.DefaultProfile, AuthURL: routedAuth}, true, 0)
		if res.Sent != 2 || res.Err != nil {
			t.Fatalf("user-token Flush = %+v", res)
		}
		reqs := sent()
		if len(reqs) != 2 {
			t.Fatalf("sent %d requests, want 2", len(reqs))
		}
		var projects []string
		for _, req := range reqs {
			if req.auth != "Bearer user-tok-1" {
				t.Errorf("auth = %q, want Bearer user-tok-1", req.auth)
			}
			if !strings.Contains(req.body, `"stringValue":"user-alice"`) {
				t.Errorf("missing terma.user.id in %s", req.body)
			}
			projects = append(projects, req.project)
		}
		slices.Sort(projects)
		if !slices.Equal(projects, []string{"project-a", "project-personal"}) {
			t.Fatalf("X-Mirador-Project headers = %v", projects)
		}
		if len(userCalls) != 2 {
			t.Fatalf("EnrolledUser calls = %v", userCalls)
		}

		m.queueRaw(routedEvent(aliceLane, config.DefaultProfile, enr["project-a"], "github.com/acme/app", semconv.TermaToolCallEvent))
		resOtherEnv := r.Flush(t.Context(), m.spool, &config.Config{OTLPURL: srv.URL, ProfileName: config.DefaultProfile, AuthURL: "https://other-env.example"}, true, 0)
		if resOtherEnv.Sent != 0 || resOtherEnv.Held != 1 || len(sent()) != 2 {
			t.Fatalf("cross-env should hold without sending: res=%+v sent=%d", resOtherEnv, len(sent()))
		}
	})

	t.Run("server key sends keys.json key and NO X-Mirador-Project", func(t *testing.T) {
		t.Parallel()
		m := newRoutedMachine(t)
		enr := m.createState(config.DefaultProfile, sendas.NoPersonLane, []routing.Project{
			orgProject("org-a", "project-srv", "github.com/acme/app"),
		}, nil)
		keyHost, keySent := recordingIngest(t, http.StatusOK)
		if err := keystore.Set(m.config, "project-srv", testKey, keystore.Hosts{OTLP: keyHost.URL}); err != nil {
			t.Fatal(err)
		}
		r := m.router(nil)
		r.EnrolledUser = func(string, routing.Project, string, string) string {
			t.Error("server-key delivery must never ask for EnrolledUser")
			return "should-not-appear"
		}
		m.queueRaw(routedEvent(sendas.NoPersonLane, config.DefaultProfile, enr["project-srv"], "github.com/acme/app", semconv.TermaToolCallEvent))

		res := r.Flush(t.Context(), m.spool, &config.Config{
			OTLPURL: "http://127.0.0.1:1", ProfileName: config.DefaultProfile, AuthURL: routedAuth,
			ServerKeySignIn: true, Project: "project-srv", ServerKeyAuthURL: routedAuth,
		}, true, 0)
		if res.Sent != 1 || res.Err != nil {
			t.Fatalf("server-key Flush = %+v", res)
		}
		reqs := keySent()
		if len(reqs) != 1 {
			t.Fatalf("sent %d requests, want 1", len(reqs))
		}
		if reqs[0].auth != "Bearer "+testKey {
			t.Errorf("auth = %q, want server key", reqs[0].auth)
		}
		if reqs[0].project != "" {
			t.Errorf("server-key delivery must omit X-Mirador-Project, got %q", reqs[0].project)
		}
		if strings.Contains(reqs[0].body, semconv.TermaUserIDKey) {
			t.Errorf("server-key delivery must not stamp terma.user.id: %s", reqs[0].body)
		}

		m.queueRaw(routedEvent(sendas.NoPersonLane, config.DefaultProfile, enr["project-srv"], "github.com/acme/app", semconv.TermaToolCallEvent))
		resWrongSrvAuth := r.Flush(t.Context(), m.spool, &config.Config{
			OTLPURL: keyHost.URL, ProfileName: config.DefaultProfile, AuthURL: routedAuth,
			ServerKeySignIn: true, Project: "project-srv", ServerKeyAuthURL: "https://other-env.example",
		}, true, 0)
		if resWrongSrvAuth.Sent != 0 || resWrongSrvAuth.Held != 1 || len(keySent()) != 1 {
			t.Fatalf("mismatched ServerKeyAuthURL should hold: res=%+v sent=%d", resWrongSrvAuth, len(keySent()))
		}
		resWrongEnv := r.Flush(t.Context(), m.spool, &config.Config{
			OTLPURL: keyHost.URL, ProfileName: config.DefaultProfile, AuthURL: "https://other-env.example",
			ServerKeySignIn: true, Project: "project-srv", ServerKeyAuthURL: "https://other-env.example",
		}, true, 0)
		if resWrongEnv.Sent != 0 || resWrongEnv.Held != 1 || len(keySent()) != 1 {
			t.Fatalf("mismatched project.AuthURL should hold: res=%+v sent=%d", resWrongEnv, len(keySent()))
		}
		resWrongProject := r.Flush(t.Context(), m.spool, &config.Config{
			OTLPURL: keyHost.URL, ProfileName: config.DefaultProfile, AuthURL: routedAuth,
			ServerKeySignIn: true, Project: "project-other", ServerKeyAuthURL: routedAuth,
		}, true, 0)
		if resWrongProject.Sent != 0 || resWrongProject.Held != 1 || len(keySent()) != 1 {
			t.Fatalf("changed server-key cfg.Project should hold: res=%+v sent=%d", resWrongProject, len(keySent()))
		}
		resEmptyProject := r.Flush(t.Context(), m.spool, &config.Config{
			OTLPURL: keyHost.URL, ProfileName: config.DefaultProfile, AuthURL: routedAuth,
			ServerKeySignIn: true, ServerKeyAuthURL: routedAuth,
		}, true, 0)
		if resEmptyProject.Sent != 0 || resEmptyProject.Held != 1 || len(keySent()) != 1 {
			t.Fatalf("empty server-key cfg.Project should hold: res=%+v sent=%d", resEmptyProject, len(keySent()))
		}
	})
}

func TestRoutedIngest403OrgNotAccessibleBacksOffOnlyFailingEnrollment(t *testing.T) {
	t.Parallel()
	m := newRoutedMachine(t)
	enr := m.createState(config.DefaultProfile, aliceLane, []routing.Project{
		orgProject("org-a", "project-a", "github.com/acme/app"),
		orgProject("org-b", "project-b", "github.com/beta/app"),
	}, nil)

	var mu sync.Mutex
	hits := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		project := r.Header.Get(sendas.ProjectHeader)
		mu.Lock()
		hits[project]++
		mu.Unlock()
		if project == "project-a" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"code":7,"message":"no access","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"ORG_NOT_ACCESSIBLE"}]}`)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	signIn := &fakeSignIn{account: aliceLane, token: "shared-tok"}
	r := m.router(signIn)
	cfg := &config.Config{OTLPURL: srv.URL, ProfileName: config.DefaultProfile, AuthURL: routedAuth}

	m.queueRaw(
		routedEvent(aliceLane, config.DefaultProfile, enr["project-a"], "github.com/acme/app", semconv.TermaToolCallEvent),
		routedEvent(aliceLane, config.DefaultProfile, enr["project-b"], "github.com/beta/app", semconv.TermaToolCallEvent),
	)
	res1 := r.Flush(t.Context(), m.spool, cfg, false, 0)
	if res1.Sent != 1 || res1.Failed != 1 || len(res1.Failures) != 1 || res1.Failures[0].ProjectID != "project-a" || res1.Failures[0].RetryAt.IsZero() {
		t.Fatalf("pass 1 = %+v", res1)
	}
	if len(signIn.refused) != 0 || signIn.retired {
		t.Fatalf("403 ORG_NOT_ACCESSIBLE must not rotate or retire user token: refused=%v retired=%v", signIn.refused, signIn.retired)
	}
	if !m.spool.NextAttempt().IsZero() {
		t.Fatalf("per-enrollment 403 must not open spool-wide backoff: %s", m.spool.NextAttempt())
	}
	if windows := m.spool.RetryWindows(time.Now()); len(windows) != 1 || windows[retryDest(enr["project-a"])].IsZero() {
		t.Fatalf("retry windows = %v, want only enrollment/%s", windows, enr["project-a"])
	}

	m.queueRaw(routedEvent(aliceLane, config.DefaultProfile, enr["project-b"], "github.com/beta/app", semconv.TermaToolCallEvent))
	res2 := r.Flush(t.Context(), m.spool, cfg, false, 0)
	if res2.Sent != 1 || res2.Failed != 1 || res2.Err != nil || len(res2.Waiting) != 1 || res2.Waiting[0].ProjectID != "project-a" {
		t.Fatalf("pass 2 = %+v", res2)
	}
	mu.Lock()
	aHits, bHits := hits["project-a"], hits["project-b"]
	mu.Unlock()
	if aHits != 1 || bHits != 2 {
		t.Fatalf("hits = project-a:%d project-b:%d, want 1 and 2", aHits, bHits)
	}

	m.updateState(config.DefaultProfile, aliceLane, func(s *routing.State) error {
		s.ApplyOrgAccessLost("org-a", routedAuth, map[string]int64{enr["project-a"]: 0}, time.Now())
		return nil
	})
	res3 := r.Flush(t.Context(), m.spool, cfg, false, 0)
	if res3.Sent != 0 || res3.Discarded != 1 || res3.Failed != 0 || m.pending() != 0 {
		t.Fatalf("pass 3 after Refused = %+v, pending=%d", res3, m.pending())
	}
}

func TestRouted401RotatesAndSignInRetiredRetires(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		status      int
		body        string
		wantRefused bool
		wantRetired bool
	}{
		{"401 rotates", http.StatusUnauthorized, "", true, false},
		{"403 SIGN_IN_RETIRED retires", http.StatusForbidden, `{"code":7,"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"SIGN_IN_RETIRED"}]}`, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newRoutedMachine(t)
			enr := m.createState(config.DefaultProfile, aliceLane, []routing.Project{personalProject()}, nil)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(srv.Close)
			signIn := &fakeSignIn{account: aliceLane, token: "tok-1"}
			m.queueRaw(routedEvent(aliceLane, config.DefaultProfile, enr["project-personal"], "", semconv.TermaToolCallEvent))
			res := m.router(signIn).Flush(t.Context(), m.spool, &config.Config{OTLPURL: srv.URL, ProfileName: config.DefaultProfile, AuthURL: routedAuth}, true, 0)
			if res.Sent != 0 || len(res.Failures) != 1 {
				t.Fatalf("Flush = %+v", res)
			}
			if gotRefused := len(signIn.refused) == 1; gotRefused != tc.wantRefused || signIn.retired != tc.wantRetired {
				t.Fatalf("refused=%v retired=%v, want %v %v", signIn.refused, signIn.retired, tc.wantRefused, tc.wantRetired)
			}
		})
	}
}

func TestRoutedRevalidatesBeforePostWhenRoutingChangesMidPass(t *testing.T) {
	t.Parallel()

	t.Run("deselected mid-pass discards instead of posting", func(t *testing.T) {
		t.Parallel()
		m := newRoutedMachine(t)
		enr := m.createState(config.DefaultProfile, aliceLane, []routing.Project{
			orgProject("org-a", "project-a", "github.com/acme/app"),
			orgProject("org-b", "project-b", "github.com/beta/app"),
		}, nil)
		secondEnr := enr["project-b"]
		firstProject, secondProject := "project-a", "project-b"
		if enr["project-b"] < enr["project-a"] {
			secondEnr = enr["project-a"]
			firstProject, secondProject = secondProject, firstProject
		}

		var mu sync.Mutex
		var posted []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			project := r.Header.Get(sendas.ProjectHeader)
			mu.Lock()
			posted = append(posted, project)
			mu.Unlock()
			if project == firstProject {
				m.updateState(config.DefaultProfile, aliceLane, func(s *routing.State) error {
					if !s.Deselect(secondEnr) {
						return errors.New("deselect failed")
					}
					return nil
				})
			}
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)

		m.queueRaw(
			routedEvent(aliceLane, config.DefaultProfile, enr["project-a"], "github.com/acme/app", semconv.TermaToolCallEvent),
			routedEvent(aliceLane, config.DefaultProfile, enr["project-b"], "github.com/beta/app", semconv.TermaToolCallEvent),
		)
		r := m.router(&fakeSignIn{account: aliceLane, token: "tok"})
		r.maxConcurrency = 1
		res := r.Flush(
			t.Context(), m.spool, &config.Config{OTLPURL: srv.URL, ProfileName: config.DefaultProfile, AuthURL: routedAuth}, true, 0,
		)
		if res.Sent != 1 || res.Discarded != 1 || res.Err != nil {
			t.Fatalf("Flush = %+v, want Sent=1 Discarded=1", res)
		}
		mu.Lock()
		defer mu.Unlock()
		if !slices.Equal(posted, []string{firstProject}) {
			t.Fatalf("posted = %v, want only [%s] (deselected %s must not POST)", posted, firstProject, secondProject)
		}
	})

	t.Run("content policy tightened mid-pass strips content before posting", func(t *testing.T) {
		t.Parallel()
		m := newRoutedMachine(t)
		enr := m.createState(config.DefaultProfile, aliceLane, []routing.Project{
			orgProject("org-a", "project-a", "github.com/acme/app"),
			orgProject("org-b", "project-b", "github.com/beta/app"),
		}, nil)
		firstEnr, secondEnr := enr["project-a"], enr["project-b"]
		firstProject, secondProject := "project-a", "project-b"
		secondRepo := "github.com/beta/app"
		firstRepo := "github.com/acme/app"
		if secondEnr < firstEnr {
			firstEnr, secondEnr = secondEnr, firstEnr
			firstProject, secondProject = secondProject, firstProject
			firstRepo, secondRepo = secondRepo, firstRepo
		}

		var mu sync.Mutex
		bodies := map[string]string{}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			project := r.Header.Get(sendas.ProjectHeader)
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			bodies[project] = string(b)
			mu.Unlock()
			if project == firstProject {
				m.updateState(config.DefaultProfile, aliceLane, func(s *routing.State) error {
					t2, ok := s.Project(secondEnr)
					if !ok {
						return errors.New("missing second project")
					}
					pol := t2.Policy
					pol.Revision++
					pol.IncludeToolContent = false
					_, err := s.ApplyRefresh(routing.Refresh{EnrollmentID: secondEnr, Epoch: t2.Epoch, Policy: &pol})
					return err
				})
			}
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)

		ev1 := routedEvent(aliceLane, config.DefaultProfile, firstEnr, firstRepo, semconv.TermaToolCallEvent)
		ev2 := routedEvent(aliceLane, config.DefaultProfile, secondEnr, secondRepo, semconv.TermaToolCallEvent)
		ev2.Attrs[semconv.GenAIToolCallArgumentsKey] = "must-be-stripped-mid-pass"
		m.queueRaw(ev1, ev2)

		r := m.router(&fakeSignIn{account: aliceLane, token: "tok"})
		r.maxConcurrency = 1
		res := r.Flush(
			t.Context(), m.spool, &config.Config{OTLPURL: srv.URL, ProfileName: config.DefaultProfile, AuthURL: routedAuth}, true, 0,
		)
		if res.Sent != 2 || res.Err != nil {
			t.Fatalf("Flush = %+v, want Sent=2", res)
		}
		mu.Lock()
		defer mu.Unlock()
		if strings.Contains(bodies[secondProject], "must-be-stripped-mid-pass") {
			t.Fatalf("tightened tool content leaked in second parcel: %s", bodies[secondProject])
		}
	})

	t.Run("policy expires during credential refresh holds instead of posting", func(t *testing.T) {
		t.Parallel()
		m := newRoutedMachine(t)
		var clockMu sync.Mutex
		now := time.Now()
		tm := orgProject("org-a", "project-a", "github.com/acme/app")
		tm.Policy.FetchedAt = now.Add(-config.MaxPolicyAge + 5*time.Second)
		enr := m.createState(config.DefaultProfile, aliceLane, []routing.Project{tm}, nil)
		ev := routedEvent(aliceLane, config.DefaultProfile, enr["project-a"], "github.com/acme/app", semconv.TermaToolCallEvent)
		ev.Time = now
		m.queueRaw(ev)

		srv, sent := recordingIngest(t, http.StatusOK)
		signIn := &hookSignIn{
			inner: &fakeSignIn{account: aliceLane, token: "tok-refreshed"},
			onToken: func() {
				clockMu.Lock()
				now = now.Add(10 * time.Second)
				clockMu.Unlock()
			},
		}
		r := m.router(signIn)
		r.now = func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		res := r.Flush(
			t.Context(), m.spool, &config.Config{OTLPURL: srv.URL, ProfileName: config.DefaultProfile, AuthURL: routedAuth}, true, 0,
		)
		if res.Sent != 0 || res.Blocked != 1 || res.Held != 1 || res.Err != nil || len(sent()) != 0 {
			t.Fatalf("expired policy during credential refresh must hold without posting: res=%+v sent=%d", res, len(sent()))
		}
	})
}

type hookSignIn struct {
	inner   SignIn
	onToken func()
}

func (h *hookSignIn) Account() string { return h.inner.Account() }
func (h *hookSignIn) Token(ctx context.Context, account string) (string, error) {
	if h.onToken != nil {
		h.onToken()
	}
	return h.inner.Token(ctx, account)
}
func (h *hookSignIn) Refused(ctx context.Context, token string) { h.inner.Refused(ctx, token) }
func (h *hookSignIn) Retired(token string)                      { h.inner.Retired(token) }

func TestRoutedSlowEnrollmentsDoNotStarveHealthySibling(t *testing.T) {
	t.Parallel()
	m := newRoutedMachine(t)
	enr := m.createState(config.DefaultProfile, aliceLane, []routing.Project{
		orgProject("org-a", "project-slow", "github.com/acme/slow"),
		orgProject("org-b", "project-fast-1", "github.com/acme/fast1"),
		orgProject("org-c", "project-fast-2", "github.com/acme/fast2"),
		orgProject("org-d", "project-fast-3", "github.com/acme/fast3"),
		orgProject("org-e", "project-fast-4", "github.com/acme/fast4"),
	}, nil)

	var mu sync.Mutex
	var fastHits, inFlight, peakInFlight int
	allFastDone := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		inFlight++
		if inFlight > peakInFlight {
			peakInFlight = inFlight
		}
		mu.Unlock()
		defer func() {
			mu.Lock()
			inFlight--
			mu.Unlock()
		}()

		project := r.Header.Get(sendas.ProjectHeader)
		if project != "project-slow" {
			mu.Lock()
			fastHits++
			done := fastHits == 4
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			if done {
				close(allFastDone)
			}
			return
		}
		select {
		case <-allFastDone:
			w.WriteHeader(http.StatusGatewayTimeout)
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(func() {
		close(release)
		srv.Close()
	})

	m.queueRaw(
		routedEvent(aliceLane, config.DefaultProfile, enr["project-slow"], "github.com/acme/slow", semconv.TermaToolCallEvent),
		routedEvent(aliceLane, config.DefaultProfile, enr["project-fast-1"], "github.com/acme/fast1", semconv.TermaToolCallEvent),
		routedEvent(aliceLane, config.DefaultProfile, enr["project-fast-2"], "github.com/acme/fast2", semconv.TermaToolCallEvent),
		routedEvent(aliceLane, config.DefaultProfile, enr["project-fast-3"], "github.com/acme/fast3", semconv.TermaToolCallEvent),
		routedEvent(aliceLane, config.DefaultProfile, enr["project-fast-4"], "github.com/acme/fast4", semconv.TermaToolCallEvent),
	)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	res := m.router(&fakeSignIn{account: aliceLane, token: "shared-tok"}).Flush(
		ctx, m.spool, &config.Config{OTLPURL: srv.URL, ProfileName: config.DefaultProfile, AuthURL: routedAuth}, true, 0,
	)
	mu.Lock()
	gotFast, gotPeak := fastHits, peakInFlight
	mu.Unlock()
	if res.Sent != 4 || res.Failed != 1 || len(res.Failures) != 1 || gotFast != 4 || m.pending() != 1 {
		t.Fatalf("healthy siblings must deliver under saturation despite stalled enrollment: res=%+v fastHits=%d pending=%d", res, gotFast, m.pending())
	}
	if gotPeak > maxParcelConcurrency {
		t.Fatalf("peak concurrent parcel sends = %d, exceeds maxParcelConcurrency=%d", gotPeak, maxParcelConcurrency)
	}
}

func TestRoutedCountLostFailureRetainsDestinationLessEvents(t *testing.T) {
	t.Parallel()
	m := newRoutedMachine(t)
	m.createState(config.DefaultProfile, aliceLane, []routing.Project{personalProject()}, nil)

	if err := os.WriteFile(filepath.Join(m.state, spool.Dir, "losses"), []byte("blocker"), 0o600); err != nil {
		t.Fatal(err)
	}
	ev := routedEvent(aliceLane, config.DefaultProfile, "", "github.com/acme/app", semconv.TermaToolCallEvent)
	m.queueRaw(ev)

	srv, sent := recordingIngest(t, http.StatusOK)
	res := m.router(&fakeSignIn{account: aliceLane, token: "tok"}).Flush(
		t.Context(), m.spool, &config.Config{OTLPURL: srv.URL, ProfileName: config.DefaultProfile, AuthURL: routedAuth}, true, 0,
	)
	if res.Err == nil || res.Unroutable != 0 || res.Failed != 1 || m.pending() != 1 || len(sent()) != 0 {
		t.Fatalf("CountLost failure must retain event and return error: res=%+v pending=%d sent=%d", res, m.pending(), len(sent()))
	}
}

func TestRoutedCrossProfileUsesEventProfileEndpoint(t *testing.T) {
	t.Parallel()
	m := newRoutedMachine(t)
	defaultSrv, defaultSent := recordingIngest(t, http.StatusOK)
	workSrv, workSent := recordingIngest(t, http.StatusOK)
	pinnedSrv, pinnedSent := recordingIngest(t, http.StatusOK)

	if err := config.UpdateProfile(m.config, "work", func(p *config.Profile) {
		p.AuthURL = routedAuth
		p.OTLPURL = workSrv.URL
	}); err != nil {
		t.Fatal(err)
	}
	enrDefault := m.createState(config.DefaultProfile, aliceLane, []routing.Project{
		orgProject("org-a", "project-default", "github.com/acme/default"),
	}, nil)
	enrWork := m.createState("work", aliceLane, []routing.Project{
		orgProject("org-b", "project-work", "github.com/acme/work"),
	}, nil)
	enrMissing := m.createState("deleted", aliceLane, []routing.Project{
		orgProject("org-c", "project-deleted", "github.com/acme/deleted"),
	}, nil)

	m.queueRaw(
		routedEvent(aliceLane, config.DefaultProfile, enrDefault["project-default"], "github.com/acme/default", semconv.TermaToolCallEvent),
		routedEvent(aliceLane, "work", enrWork["project-work"], "github.com/acme/work", semconv.TermaToolCallEvent),
		routedEvent(aliceLane, "deleted", enrMissing["project-deleted"], "github.com/acme/deleted", semconv.TermaToolCallEvent),
	)

	cfg := &config.Config{OTLPURL: defaultSrv.URL, ProfileName: config.DefaultProfile, AuthURL: routedAuth}
	res := m.router(&fakeSignIn{account: aliceLane, token: "tok"}).Flush(t.Context(), m.spool, cfg, true, 0)
	if res.Sent != 2 || res.Held != 1 || res.Err != nil {
		t.Fatalf("cross-profile Flush = %+v, want Sent=2 Held=1", res)
	}
	if len(defaultSent()) != 1 || defaultSent()[0].project != "project-default" {
		t.Fatalf("default endpoint received %+v, want only project-default", defaultSent())
	}
	if len(workSent()) != 1 || workSent()[0].project != "project-work" {
		t.Fatalf("work endpoint received %+v, want only project-work", workSent())
	}

	m.queueRaw(routedEvent(aliceLane, "work", enrWork["project-work"], "github.com/acme/work", semconv.TermaToolCallEvent))
	rPinned := m.router(&fakeSignIn{account: aliceLane, token: "tok"})
	rPinned.OTLPPinned = true
	resPinned := rPinned.Flush(t.Context(), m.spool, &config.Config{
		OTLPURL: pinnedSrv.URL, ProfileName: config.DefaultProfile, AuthURL: routedAuth,
	}, true, 0)
	if resPinned.Sent != 1 || len(pinnedSent()) != 1 || len(workSent()) != 1 {
		t.Fatalf("OTLPPinned Flush = %+v, pinned=%d work=%d", resPinned, len(pinnedSent()), len(workSent()))
	}
}

func TestPreActivationFailsClosedOnProfileOnlyRoutedEvent(t *testing.T) {
	t.Parallel()
	m := newRoutedMachine(t)
	ev := routedEvent(aliceLane, config.DefaultProfile, "", "github.com/acme/app", semconv.TermaToolCallEvent)
	ev.Attrs[hookrun.AttrProjectID] = "legacy-project"
	enrolled := routedEvent(aliceLane, config.DefaultProfile, "enr-missing", "github.com/acme/app", semconv.TermaToolCallEvent)
	enrolled.Attrs[hookrun.AttrProjectID] = "legacy-project"
	m.queueRaw(ev, enrolled)

	srv, sent := recordingIngest(t, http.StatusOK)
	r := m.router(&fakeSignIn{account: aliceLane, token: "tok"})
	res := r.Flush(t.Context(), m.spool, &config.Config{
		OTLPURL: srv.URL, ProfileName: config.DefaultProfile, AuthURL: routedAuth,
	}, true, 0)
	if !res.Routed || res.Sent != 0 || res.Unroutable != 1 || res.Unrouted != 1 || res.Held != 1 || len(sent()) != 0 {
		t.Fatalf("missing routing state must fail closed: res=%+v sent=%d", res, len(sent()))
	}
}

func TestRoutedNoDestinationLossIsIdempotentOnCanceledFlush(t *testing.T) {
	t.Parallel()
	m := newRoutedMachine(t)
	enr := m.createState(config.DefaultProfile, aliceLane, []routing.Project{
		orgProject("org-a", "project-slow", "github.com/acme/app"),
	}, nil)

	release := make(chan struct{})
	stalledEntered := make(chan struct{}, 1)
	var stall atomic.Bool
	stall.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if stall.Load() {
			select {
			case stalledEntered <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(func() {
		close(release)
		srv.Close()
	})

	evA := routedEvent(aliceLane, config.DefaultProfile, "", "github.com/acme/app", semconv.TermaToolCallEvent)
	m.queueRaw(
		routedEvent(aliceLane, config.DefaultProfile, enr["project-slow"], "github.com/acme/app", semconv.TermaToolCallEvent),
		evA,
	)

	ctx1, cancel1 := context.WithCancel(t.Context())
	go func() {
		<-stalledEntered
		cancel1()
	}()
	cfg := &config.Config{OTLPURL: srv.URL, ProfileName: config.DefaultProfile, AuthURL: routedAuth}
	r := m.router(&fakeSignIn{account: aliceLane, token: "tok"})
	res1 := r.Flush(ctx1, m.spool, cfg, true, 0)
	if res1.Err == nil || m.pending() != 2 {
		t.Fatalf("canceled pass 1 = %+v, pending=%d", res1, m.pending())
	}
	spoolDir := filepath.Join(m.state, spool.Dir)
	if losses, err := spool.ReadLosses(spoolDir, time.Now()); err != nil || losses.Counts[LossNoDestination] != 0 {
		t.Fatalf("canceled pass must not record premature no_destination loss: losses=%+v err=%v", losses, err)
	}

	crashed := &pass{r: r, s: m.spool}
	if err := crashed.recordNoDestination(t.Context(), []spool.Event{evA}); err != nil {
		t.Fatalf("simulated pre-crash recordNoDestination: %v", err)
	}
	if preTaken, err := spool.TakeNewLosses(spoolDir); err != nil || preTaken[LossNoDestination] != 1 {
		t.Fatalf("pre-crash TakeNewLosses = %v (err=%v), want 1", preTaken, err)
	}
	evB := routedEvent(aliceLane, config.DefaultProfile, "", "github.com/acme/other", semconv.TermaToolCallEvent)
	m.queueRaw(evB, evA)

	stalePath := filepath.Join(spoolDir, "losses", "imported~nodest-stale.jsonl")
	if err := os.WriteFile(stalePath, spool.EncodeLoss(LossNoDestination, 1, time.Now().Add(-spool.LossWindow-48*time.Hour)), 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-spool.LossWindow - 48*time.Hour)
	if err := os.Chtimes(stalePath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	stall.Store(false)
	res2 := r.Flush(t.Context(), m.spool, cfg, true, 0)
	if res2.Sent != 1 || res2.Unroutable != 3 || res2.Err != nil || m.pending() != 0 {
		t.Fatalf("recovery pass 2 = %+v, pending=%d", res2, m.pending())
	}
	if losses, err := spool.ReadLosses(spoolDir, time.Now()); err != nil || losses.Counts[LossNoDestination] != 3 {
		t.Fatalf("ReadLosses after intervening-append replay = %+v (err=%v), want 3", losses, err)
	}
	if taken, err := spool.TakeNewLosses(spoolDir); err != nil || taken[LossNoDestination] != 2 {
		t.Fatalf("TakeNewLosses after intervening-append replay = %v (err=%v), want 2 (1 already taken pre-crash)", taken, err)
	}
	if _, err := os.Stat(stalePath); !os.IsNotExist(err) {
		t.Fatalf("expired imported~nodest-* loss file must be pruned, stat err = %v", err)
	}

	beforeFiles, _ := filepath.Glob(filepath.Join(spoolDir, "losses", "imported~nodest-*.jsonl"))
	identicalBatch := make([]spool.Event, 201)
	for i := range identicalBatch {
		identicalBatch[i] = evA
	}
	m.queueRaw(identicalBatch...)
	res3 := r.Flush(t.Context(), m.spool, cfg, true, 0)
	if res3.Unroutable != 201 || res3.Err != nil || m.pending() != 0 {
		t.Fatalf("multi-batch identical pass 3 = %+v, pending=%d", res3, m.pending())
	}
	if taken, err := spool.TakeNewLosses(spoolDir); err != nil || taken[LossNoDestination] != 201 {
		t.Fatalf("TakeNewLosses for 201 identical events across batches = %v (err=%v), want 201", taken, err)
	}
	afterFiles, _ := filepath.Glob(filepath.Join(spoolDir, "losses", "imported~nodest-*.jsonl"))
	if created := len(afterFiles) - len(beforeFiles); created > 2 {
		t.Fatalf("201 events across 2 batches created %d loss files, want <= 2", created)
	}

	m.queueRaw(evA)
	res4 := r.Flush(t.Context(), m.spool, cfg, true, 0)
	if res4.Unroutable != 1 || res4.Err != nil || m.pending() != 0 {
		t.Fatalf("separate-flush identical pass 4 = %+v, pending=%d", res4, m.pending())
	}
	if taken, err := spool.TakeNewLosses(spoolDir); err != nil || taken[LossNoDestination] != 1 {
		t.Fatalf("TakeNewLosses for separate-flush identical event = %v (err=%v), want 1", taken, err)
	}
	if losses, err := spool.ReadLosses(spoolDir, time.Now()); err != nil || losses.Counts[LossNoDestination] != 205 {
		t.Fatalf("total ReadLosses = %+v (err=%v), want 205 (3+201+1)", losses, err)
	}
}

func TestRoutedFullSlotSaturationAndEarly403Backoff(t *testing.T) {
	t.Parallel()

	t.Run("full-slot saturation under sub-second deadline progresses queued healthy parcel", func(t *testing.T) {
		t.Parallel()
		m := newRoutedMachine(t)
		projects := []routing.Project{
			orgProject("org-1", "project-1", "github.com/acme/r1"),
			orgProject("org-2", "project-2", "github.com/acme/r2"),
			orgProject("org-3", "project-3", "github.com/acme/r3"),
			orgProject("org-4", "project-4", "github.com/acme/r4"),
			orgProject("org-5", "project-5", "github.com/acme/r5"),
		}
		enr := m.createState(config.DefaultProfile, aliceLane, projects, nil)
		fastProject := ""
		maxEnr := ""
		for _, tm := range projects {
			if enr[tm.ProjectID] > maxEnr {
				maxEnr = enr[tm.ProjectID]
				fastProject = tm.ProjectID
			}
		}

		var mu sync.Mutex
		var stalledNow, maxStalled int
		allSaturated := make(chan struct{})
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			if r.Header.Get(sendas.ProjectHeader) == fastProject {
				w.WriteHeader(http.StatusOK)
				return
			}
			mu.Lock()
			stalledNow++
			if stalledNow > maxStalled {
				maxStalled = stalledNow
			}
			if stalledNow == maxParcelConcurrency {
				select {
				case <-allSaturated:
				default:
					close(allSaturated)
				}
			}
			mu.Unlock()
			defer func() {
				mu.Lock()
				stalledNow--
				mu.Unlock()
			}()
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}))
		t.Cleanup(func() {
			close(release)
			srv.Close()
		})

		for i, tm := range projects {
			m.queueRaw(routedEvent(aliceLane, config.DefaultProfile, enr[tm.ProjectID], fmt.Sprintf("github.com/acme/r%d", i+1), semconv.TermaToolCallEvent))
		}

		ctx, cancel := context.WithTimeout(t.Context(), 800*time.Millisecond)
		defer cancel()
		res := m.router(&fakeSignIn{account: aliceLane, token: "shared-tok"}).Flush(
			ctx, m.spool, &config.Config{OTLPURL: srv.URL, ProfileName: config.DefaultProfile, AuthURL: routedAuth}, true, 0,
		)
		mu.Lock()
		gotMaxStalled := maxStalled
		mu.Unlock()
		if gotMaxStalled != maxParcelConcurrency {
			t.Fatalf("expected all %d worker slots saturated by stalled parcels, got peak %d", maxParcelConcurrency, gotMaxStalled)
		}
		if res.Sent != 1 || res.Failed != 4 || m.pending() != 4 {
			t.Fatalf("full-slot saturation must durably commit queued healthy parcel: res=%+v pending=%d", res, m.pending())
		}
	})

	t.Run("early 403 keeps retry backoff despite sibling context cancellation", func(t *testing.T) {
		t.Parallel()
		m := newRoutedMachine(t)
		enr := m.createState(config.DefaultProfile, aliceLane, []routing.Project{
			orgProject("org-403", "project-403", "github.com/acme/denied"),
			orgProject("org-stall", "project-stall", "github.com/acme/stall"),
		}, nil)

		got403 := make(chan struct{}, 1)
		stallEntered := make(chan struct{}, 1)
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			if r.Header.Get(sendas.ProjectHeader) == "project-403" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":"ORG_NOT_ACCESSIBLE"}`))
				select {
				case got403 <- struct{}{}:
				default:
				}
				return
			}
			select {
			case stallEntered <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}))
		t.Cleanup(func() {
			close(release)
			srv.Close()
		})

		m.queueRaw(
			routedEvent(aliceLane, config.DefaultProfile, enr["project-403"], "github.com/acme/denied", semconv.TermaToolCallEvent),
			routedEvent(aliceLane, config.DefaultProfile, enr["project-stall"], "github.com/acme/stall", semconv.TermaToolCallEvent),
		)

		si := &fakeSignIn{account: aliceLane, token: "shared-tok"}
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			<-got403
			<-stallEntered
			time.Sleep(30 * time.Millisecond)
			cancel()
		}()
		r := m.router(si)
		res := r.Flush(ctx, m.spool, &config.Config{OTLPURL: srv.URL, ProfileName: config.DefaultProfile, AuthURL: routedAuth}, true, 0)
		var retry403 time.Time
		for _, f := range res.Failures {
			if f.ProjectID == "project-403" {
				retry403 = f.RetryAt
			}
		}
		if retry403.IsZero() {
			t.Fatalf("early 403 must still record per-enrollment RetryAt when sibling cancels ctx: failures=%+v", res.Failures)
		}
		if len(si.refused) != 0 || si.retired {
			t.Fatalf("403 ORG_NOT_ACCESSIBLE must not call Refused/Retired: refused=%v retired=%v", si.refused, si.retired)
		}
		if m.spool.RetryAt(retryDest(enr["project-403"])).IsZero() {
			t.Fatalf("project-403 retry window was not persisted in spool")
		}
	})
}
