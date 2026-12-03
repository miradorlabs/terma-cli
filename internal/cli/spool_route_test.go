package cli

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/doctor"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

const (
	routeProdProject = "aaaaaaaa-0000-4000-8000-00000000000a"
	routeDevProject  = "bbbbbbbb-0000-4000-8000-00000000000b"
)

type ingestHost struct {
	*httptest.Server
	mu   sync.Mutex
	auth []string
}

func newIngestHost(t *testing.T, key string) *ingestHost {
	t.Helper()
	h := &ingestHost{}
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get("Authorization")
		h.mu.Lock()
		h.auth = append(h.auth, got)
		h.mu.Unlock()
		if got != "Bearer "+key {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"code":7,"message":"invalid OTLP API key"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(h.Close)
	return h
}

func (h *ingestHost) keysSeen() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.auth...)
}

func routingSandbox(t *testing.T) {
	t.Helper()
	useConfigDir(t, t.TempDir())
	t.Setenv("TERMA_OTLP_URL", "")
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if err := config.UpdateProfile(testApp.dir, config.DefaultProfile, func(p *config.Profile) {
		p.OTLPURL, p.ServerKeySignIn, p.ServerKeyAuthURL = "http://127.0.0.1:1", true, cfg.AuthURL
	}); err != nil {
		t.Fatal(err)
	}
}

func serverKeyProfile(t *testing.T) {
	t.Helper()
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if err := config.UpdateProfile(testApp.dir, config.DefaultProfile, func(p *config.Profile) {
		p.SetServerKeySignIn(true, cfg.AuthURL)
	}); err != nil {
		t.Fatal(err)
	}
}

func routeProject(t *testing.T, projectID, key, endpoint string) {
	t.Helper()
	if err := keystore.Set(testApp.dir, projectID, key, keystore.Hosts{OTLP: endpoint}); err != nil {
		t.Fatal(err)
	}
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	profile := config.DefaultProfile
	if cfg.Project != "" && cfg.Project != projectID {
		profile = "srv-" + projectID
	}
	if err := config.UpdateProfile(testApp.dir, profile, func(p *config.Profile) {
		p.OTLPURL, p.ServerKeySignIn, p.ServerKeyAuthURL, p.Project = cfg.OTLPURL, true, cfg.AuthURL, projectID
	}); err != nil {
		t.Fatal(err)
	}
	orgID := "org-" + projectID
	repo := "github.com/acme/" + projectID
	tm := routing.Project{
		OrganizationID: orgID,
		AuthURL:        cfg.AuthURL,
		ProjectID:      projectID,
		Policy: config.Policy{
			Mode: config.ModeRepo, Repositories: []string{repo},
			ProjectID: projectID, OrganizationID: orgID, AuthURL: cfg.AuthURL,
			Revision: 1, FetchedAt: time.Now(),
		},
	}
	add := func(s *routing.State) error {
		for _, cur := range s.Projects {
			if cur.ProjectID == projectID {
				s.Deselect(cur.EnrollmentID)
				break
			}
		}
		_, err := s.Select(tm)
		return err
	}
	st, found, err := routing.Load(testApp.stateDir, profile)
	switch {
	case err != nil || !found || st.Account != sendas.NoPersonLane:
		_, err = routing.Replace(testApp.stateDir, profile, nil, sendas.NoPersonLane, add)
	default:
		_, err = routing.Update(testApp.stateDir, profile, st.ExpectConsent(), add)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func queuedProjects(t *testing.T) []string {
	t.Helper()
	events, err := spoolForTest(t).Peek(100)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, e := range events {
		id, _ := e.Attrs[hookrun.AttrProjectID].(string)
		ids = append(ids, id)
	}
	return ids
}

func TestSpoolFlushSendsEachProjectToItsOwnHost(t *testing.T) {
	routingSandbox(t)
	prod := newIngestHost(t, "ter_srv_prod")
	dev := newIngestHost(t, "ter_srv_dev")
	routeProject(t, routeProdProject, "ter_srv_prod", prod.URL)
	routeProject(t, routeDevProject, "ter_srv_dev", dev.URL)
	s := spoolForTest(t)
	for _, id := range []string{routeDevProject, routeProdProject, routeDevProject, routeProdProject} {
		appendEvent(t, s, id, time.Now())
	}

	out, err := runTerma(t, "spool", "flush")
	if err != nil {
		t.Fatalf("flush: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Flushed 4 events") {
		t.Fatalf("unexpected report:\n%s", out)
	}
	for host, want := range map[*ingestHost]string{prod: "Bearer ter_srv_prod", dev: "Bearer ter_srv_dev"} {
		seen := host.keysSeen()
		if len(seen) == 0 {
			t.Fatalf("host %s received nothing", host.URL)
		}
		for _, got := range seen {
			if got != want {
				t.Fatalf("host %s was sent %q; only its own project's key may reach it", host.URL, got)
			}
		}
	}
	if n, _, _ := s.Pending(); n != 0 {
		t.Fatalf("pending after delivery = %d", n)
	}
}

func TestSpoolFlushOneRefusedProjectDoesNotHoldUpAnother(t *testing.T) {
	routingSandbox(t)
	prod := newIngestHost(t, "ter_srv_prod")
	dev := newIngestHost(t, "ter_srv_dev")
	routeProject(t, routeProdProject, "ter_srv_prod", prod.URL)
	routeProject(t, routeDevProject, "ter_srv_revoked", dev.URL)
	s := spoolForTest(t)
	for _, id := range []string{routeDevProject, routeDevProject, routeProdProject} {
		appendEvent(t, s, id, time.Now())
	}

	out, err := runTerma(t, "spool", "flush")
	if err == nil {
		t.Fatalf("a refused project must fail the flush:\n%s", out)
	}
	said := out + err.Error()
	for _, want := range []string{"Flushed 1 event", "keeping 2 queued after a failed delivery", "retrying project " + routeDevProject + " after", dev.URL, "403"} {
		if !strings.Contains(said, want) {
			t.Fatalf("flush does not say %q:\n%s", want, said)
		}
	}
	queued := queuedProjects(t)
	if len(queued) != 2 || queued[0] != routeDevProject || queued[1] != routeDevProject {
		t.Fatalf("queue after flush = %v, want only the refused project's two events", queued)
	}
	if n := len(dev.keysSeen()); n != 1 {
		t.Fatalf("the refusing host was asked %d times in one pass, want 1", n)
	}
}

func TestSpoolFlushARefusedProjectWaitsAlone(t *testing.T) {
	routingSandbox(t)
	prod := newIngestHost(t, "ter_srv_prod")
	dev := newIngestHost(t, "ter_srv_dev")
	routeProject(t, routeProdProject, "ter_srv_prod", prod.URL)
	routeProject(t, routeDevProject, "ter_srv_revoked", dev.URL)
	s := spoolForTest(t)
	appendEvent(t, s, routeDevProject, time.Now())
	appendEvent(t, s, routeProdProject, time.Now())
	if out, err := runTerma(t, "spool", "flush"); err == nil {
		t.Fatalf("a refused project must fail the flush:\n%s", out)
	}
	if next := s.NextAttempt(); !next.IsZero() {
		t.Fatalf("one project's refusal opened the spool-wide window until %s", next)
	}

	appendEvent(t, s, routeProdProject, time.Now())
	out, err := runTerma(t, "spool", "flush")
	if code, ok := exitCodeOf(err); !ok || code != ExitIncomplete {
		t.Fatalf("a pass that only waited on a project must exit %d (left work), got %v:\n%s", ExitIncomplete, err, out)
	}
	for _, want := range []string{"Flushed 1 event", "keeping 1 queued after a failed delivery", "retrying project " + routeDevProject + " after"} {
		if !strings.Contains(out, want) {
			t.Fatalf("flush does not say %q:\n%s", want, out)
		}
	}
	if n := len(prod.keysSeen()); n != 2 {
		t.Fatalf("the healthy project's host was asked %d times over two flushes, want 2", n)
	}
	if n := len(dev.keysSeen()); n != 1 {
		t.Fatalf("the refusing host was asked %d times, want 1: its window was still open", n)
	}
	if queued := queuedProjects(t); len(queued) != 1 || queued[0] != routeDevProject {
		t.Fatalf("queue = %v, want the refused project's event only", queued)
	}
	_, devProject, ok := findEnrolledProject(routeDevProject)
	if !ok {
		t.Fatalf("missing enrolled project for %s", routeDevProject)
	}
	devEnr := "enrollment/" + devProject.EnrollmentID
	if windows := testApp.openSpool().RetryWindows(time.Now()); len(windows) != 1 || windows[devEnr].IsZero() {
		t.Fatalf("retry windows = %v, want only %s's (%s)", windows, routeDevProject, devEnr)
	}

	if _, err := runTerma(t, "spool", "flush", "--force"); err == nil {
		t.Fatal("the key is still refused")
	}
	if n := len(dev.keysSeen()); n != 2 {
		t.Fatalf("--force must ask the refusing host again, asked %d times", n)
	}
}

func TestSpoolFlushOverrideWinsOverTheKeysHost(t *testing.T) {
	useConfigDir(t, t.TempDir())
	override := newIngestHost(t, "ter_srv_prod")
	t.Setenv("TERMA_OTLP_URL", override.URL)
	serverKeyProfile(t)
	routeProject(t, routeProdProject, "ter_srv_prod", "http://127.0.0.1:1")
	appendEvent(t, spoolForTest(t), routeProdProject, time.Now())

	if out, err := runTerma(t, "spool", "flush"); err != nil {
		t.Fatalf("flush: %v\n%s", err, out)
	}
	if len(override.keysSeen()) != 1 {
		t.Fatal("the override host received nothing")
	}
}

func TestDoctorBackendWarnsForAnotherProjectsRefusal(t *testing.T) {
	routingSandbox(t)
	prod := newIngestHost(t, "ter_srv_prod")
	dev := newIngestHost(t, "ter_srv_dev")
	routeProject(t, routeProdProject, "ter_srv_prod", prod.URL)
	routeProject(t, routeDevProject, "ter_srv_revoked", dev.URL)
	s := spoolForTest(t)
	appendEvent(t, s, routeDevProject, time.Now())
	appendEvent(t, s, routeProdProject, time.Now())
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}

	check := doctor.BackendCheck(context.Background(), testApp.doctorProbes(cfg), routeProdProject)
	if check.Status == doctor.Fail {
		t.Fatalf("another project's refusal must not fail this repository's check: %+v", check)
	}
	for _, want := range []string{"flushed 1 event to " + prod.URL, "another project's events were not delivered", routeDevProject, dev.URL} {
		if !strings.Contains(check.Detail, want) {
			t.Fatalf("detail does not say %q: %s", want, check.Detail)
		}
	}
	if !strings.Contains(check.Fix, "was refused by "+dev.URL) {
		t.Fatalf("a refused key is not a network problem; fix = %q", check.Fix)
	}
}

func TestDoctorBackendFailsOnThisProjectsRefusal(t *testing.T) {
	routingSandbox(t)
	dev := newIngestHost(t, "ter_srv_dev")
	routeProject(t, routeDevProject, "ter_srv_revoked", dev.URL)
	appendEvent(t, spoolForTest(t), routeDevProject, time.Now())
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}

	check := doctor.BackendCheck(context.Background(), testApp.doctorProbes(cfg), routeDevProject)
	if check.Status != doctor.Fail || !strings.Contains(check.Detail, "this project's events were not delivered: refused by "+dev.URL) {
		t.Fatalf("this project's refusal must fail, naming the host: %+v", check)
	}
	if !strings.Contains(check.Fix, "project "+routeDevProject+" was refused by "+dev.URL) {
		t.Fatalf("fix = %q", check.Fix)
	}
}
