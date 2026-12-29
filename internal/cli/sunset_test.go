package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func failOnAnyBackendRequest(t *testing.T) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		t.Errorf("unexpected backend request: %s %s", r.Method, r.URL.String())
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func seedActiveSetup(t *testing.T, srv *httptest.Server) (configDir, stateDir string) {
	t.Helper()
	configDir, stateDir = t.TempDir(), t.TempDir()
	useDirs(t, configDir, stateDir)
	if err := config.UpdateProfile(configDir, config.DefaultProfile, func(p *config.Profile) {
		p.APIURL = srv.URL
		p.AuthURL = srv.URL
		p.AppURL = srv.URL
		p.OTLPURL = srv.URL
		p.OrganizationID = "org-1"
		p.Team = "team-1"
		p.Harnesses = testApp.agents.Names()
	}); err != nil {
		t.Fatal(err)
	}
	if err := config.WritePolicy(stateDir, config.Policy{
		Mode:      config.ModeGlobal,
		TeamID:    "team-1",
		Revision:  1,
		FetchedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(claim.TokenPath(stateDir)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claim.TokenPath(stateDir), []byte("tok-0123456789abcdef\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := spool.Open(filepath.Join(stateDir, spool.Dir))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Append(spool.Event{
		Time:  time.Now(),
		Name:  "terma.session.start",
		Attrs: map[string]any{"terma.project.id": "team-1"},
	}); err != nil {
		t.Fatal(err)
	}
	return configDir, stateDir
}

func TestDoctorAndStatusReportSunsetWithoutBackendCalls(t *testing.T) {
	srv, hits := failOnAnyBackendRequest(t)
	seedActiveSetup(t, srv)

	for _, cmd := range []string{"doctor", "status"} {
		out, err := runTerma(t, cmd)
		if code, ok := exitCodeOf(err); !ok || code != 1 {
			t.Fatalf("terma %s: err = %v, want exit code 1\n%s", cmd, err, out)
		}
		for _, want := range []string{
			"0.3.x",
			"deprecated",
			"telemetry is disabled",
			"upgrade to the latest terma CLI for personal orgs",
			"terma setup",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("terma %s output missing %q:\n%s", cmd, want, out)
			}
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("backend received %d requests, want 0", hits.Load())
	}
}

func TestSunsetCommandsFailWithoutBackendCalls(t *testing.T) {
	srv, hits := failOnAnyBackendRequest(t)
	seedActiveSetup(t, srv)

	cases := [][]string{
		{"setup", "--yes", "--no-browser"},
		{"login", "--yes", "--no-browser"},
		{"switch", "--yes", "--no-browser"},
		{"update"},
		{"update", "--check"},
		{"update", "--force"},
		{"update", "--auto", "on"},
		{"relay", "setup", "--no-start"},
		{"relay", "daemon", "install"},
	}
	for _, args := range cases {
		_, err := runTerma(t, args...)
		if err == nil {
			t.Errorf("terma %v succeeded, want deprecation error", args)
			continue
		}
		if !strings.Contains(err.Error(), "upgrade to the latest terma CLI for personal orgs") {
			t.Errorf("terma %v error = %q, want upgrade notice", args, err.Error())
		}
	}

	stdout, _, err := termaRun{}.exec(t, "auth", "token", "--json")
	if code, ok := exitCodeOf(err); !ok || code != 1 {
		t.Fatalf("terma auth token --json: err = %v, want exit code 1", err)
	}
	var payload struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(stdout), &payload); err != nil {
		t.Fatalf("auth token json: %v\n%s", err, stdout)
	}
	if payload.Error.Code != tokenUnavailable || !strings.Contains(payload.Error.Message, "upgrade to the latest terma CLI for personal orgs") {
		t.Fatalf("auth token error = %+v", payload.Error)
	}
	if hits.Load() != 0 {
		t.Fatalf("backend received %d requests, want 0", hits.Load())
	}
}

func TestNoOpBackgroundCommandsEmitNothingAndExitZero(t *testing.T) {
	srv, hits := failOnAnyBackendRequest(t)
	_, stateDir := seedActiveSetup(t, srv)

	for _, args := range [][]string{
		{"spool", "flush"},
		{"spool", "flush", "--force", "--quiet"},
		{"spool", "await-push", filepath.Join(stateDir, "push.json")},
		{"relay", "run", "--service", "--idle", "0", "--quiet"},
		{"relay", "supervise"},
	} {
		out, err := within(5*time.Second).combined(t, args...)
		if err != nil || out != "" {
			t.Errorf("terma %v = %v, output %q, want silent success", args, err, out)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("backend received %d requests, want 0", hits.Load())
	}
}

func TestHooksAreNoOpsAcrossAllHarnessesAndGitHooks(t *testing.T) {
	srv, hits := failOnAnyBackendRequest(t)
	_, stateDir := seedActiveSetup(t, srv)

	// Fresh spool so we verify hooks append zero events.
	spoolPath := filepath.Join(stateDir, spool.Dir)
	if err := os.RemoveAll(spoolPath); err != nil {
		t.Fatal(err)
	}

	repo := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", repo},
		{"-C", repo, "config", "user.email", "dev@example.com"},
		{"-C", repo, "config", "user.name", "Dev"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	t.Chdir(repo)

	// Every registered agent event across all harnesses must be an exit-0 no-op.
	payload := `{"session_id":"sess-1","cwd":"` + filepath.ToSlash(repo) + `","tool_name":"Write","tool_input":{"file_path":"a.go"}}`
	for _, a := range testApp.agents.All() {
		for event := range a.Events() {
			out, err := termaRun{stdin: strings.NewReader(payload)}.combined(t, "hook", event)
			if err != nil {
				t.Errorf("terma hook %s (%s) = %v\n%s", event, a.Name(), err, out)
			}
		}
	}

	// Git hooks: prepare-commit-msg must not modify the commit message; post-commit and pre-push must be no-ops.
	msgFile := filepath.Join(repo, "COMMIT_EDITMSG")
	const origMsg = "feat: human commit\n"
	if err := os.WriteFile(msgFile, []byte(origMsg), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"hook", "prepare-commit-msg", msgFile},
		{"hook", "post-commit"},
		{"hook", "pre-push", "origin", "https://github.com/acme/repo.git"},
	} {
		if out, err := (termaRun{stdin: strings.NewReader("")}).combined(t, args...); err != nil {
			t.Errorf("terma %v = %v\n%s", args, err, out)
		}
	}
	gotMsg, err := os.ReadFile(msgFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotMsg) != origMsg {
		t.Fatalf("prepare-commit-msg modified commit message:\ngot:  %q\nwant: %q", string(gotMsg), origMsg)
	}

	// Render hooks (statusline) still exit 0 without spooling or emitting anything.
	if out, err := (termaRun{stdin: strings.NewReader(`{"session_id":"sess-1","cwd":"` + filepath.ToSlash(repo) + `"}`)}).combined(t, "hook", "statusline"); err != nil {
		t.Errorf("terma hook statusline = %v\n%s", err, out)
	}

	// No spool events, no claims, no backend traffic.
	if _, err := os.Stat(spoolPath); !os.IsNotExist(err) {
		t.Errorf("hooks created spool directory %s", spoolPath)
	}
	if _, ok := claim.Read(stateDir, "sess-1", time.Now()); ok {
		t.Error("hooks recorded a session claim")
	}
	if hits.Load() != 0 {
		t.Fatalf("backend received %d requests, want 0", hits.Load())
	}
}

func TestUpdateRefreshStopsRelayAndClearsLocalTelemetry(t *testing.T) {
	srv, hits := failOnAnyBackendRequest(t)
	_, stateDir := seedActiveSetup(t, srv)
	prevVersion := testApp.version
	testApp.version = "v0.3.4"
	t.Cleanup(func() { testApp.version = prevVersion })

	out, err := runTerma(t, "update", "--refresh")
	if err != nil {
		t.Fatalf("terma update --refresh: %v\n%s", err, out)
	}
	if !strings.Contains(out, "upgrade to the latest terma CLI for personal orgs") {
		t.Errorf("update --refresh output missing upgrade notice:\n%s", out)
	}
	if claim.Enabled(stateDir) {
		t.Error("update --refresh left relay token active")
	}
	if _, err := os.Stat(claim.Dir(stateDir)); !os.IsNotExist(err) {
		t.Errorf("update --refresh left relay state dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, spool.Dir)); !os.IsNotExist(err) {
		t.Errorf("update --refresh left spool dir: %v", err)
	}
	if selfupdate.NeedsRefresh(stateDir, testApp.version) {
		t.Error("update --refresh did not record refreshed version")
	}
	if hits.Load() != 0 {
		t.Fatalf("backend received %d requests, want 0", hits.Load())
	}
}

func TestUpdateRefreshUnconfiguresTokenDependentExportersBeforeRetiringToken(t *testing.T) {
	srv, hits := failOnAnyBackendRequest(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GEMINI_CLI_HOME", home)
	_, stateDir := seedActiveSetup(t, srv)
	seedRelayExporters(t, stateDir, "gemini")
	prevVersion := testApp.version
	testApp.version = "v0.3.4"
	t.Cleanup(func() { testApp.version = prevVersion })

	geminiSettings := filepath.Join(home, ".gemini", "settings.json")
	if data, err := os.ReadFile(geminiSettings); err != nil || !strings.Contains(string(data), "otlpEndpoint") {
		t.Fatalf("expected seeded Gemini settings with otlpEndpoint: err=%v\n%s", err, data)
	}

	if out, err := runTerma(t, "update", "--refresh"); err != nil {
		t.Fatalf("update --refresh: %v\n%s", err, out)
	}
	if data, _ := os.ReadFile(geminiSettings); strings.Contains(string(data), "otlpEndpoint") {
		t.Errorf("Gemini settings retained otlpEndpoint after update --refresh:\n%s", data)
	}
	if _, err := os.Stat(filepath.Join(home, ".gemini", "extensions", "terma")); !os.IsNotExist(err) {
		t.Errorf("Gemini extension survived update --refresh: %v", err)
	}
	if out, err := runTerma(t, "teardown", "--yes"); err != nil {
		t.Fatalf("subsequent teardown failed: %v\n%s", err, out)
	}
	if hits.Load() != 0 {
		t.Fatalf("backend received %d requests, want 0", hits.Load())
	}
}

func TestDoctorRunsSunsetCleanupDespiteNonZeroExit(t *testing.T) {
	srv, hits := failOnAnyBackendRequest(t)
	_, stateDir := seedActiveSetup(t, srv)
	prevVersion := testApp.version
	testApp.version = "v0.3.4"
	t.Cleanup(func() { testApp.version = prevVersion })

	out, err := runTerma(t, "doctor")
	if code, ok := exitCodeOf(err); !ok || code != 1 {
		t.Fatalf("terma doctor: err = %v, want exit code 1\n%s", err, out)
	}
	if claim.Enabled(stateDir) {
		t.Error("terma doctor left relay token active after external upgrade")
	}
	if _, err := os.Stat(claim.Dir(stateDir)); !os.IsNotExist(err) {
		t.Errorf("terma doctor left relay state dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, spool.Dir)); !os.IsNotExist(err) {
		t.Errorf("terma doctor left spool dir: %v", err)
	}
	if selfupdate.NeedsRefresh(stateDir, testApp.version) {
		t.Error("terma doctor did not record refreshed version")
	}
	if hits.Load() != 0 {
		t.Fatalf("backend received %d requests, want 0", hits.Load())
	}
}

func TestSunsetLeavesPersonalOrgSetupAlone(t *testing.T) {
	srv, _ := failOnAnyBackendRequest(t)
	_, stateDir := seedActiveSetup(t, srv)
	if err := os.WriteFile(filepath.Join(stateDir, "format"), []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	prevVersion := testApp.version
	testApp.version = "0.3.4"
	t.Cleanup(func() { testApp.version = prevVersion })
	for _, args := range [][]string{
		{"doctor"}, {"update", "--refresh"}, {"teardown", "--yes"},
		{"config", "use", "other"}, {"config", "set", "--api-url", srv.URL}, {"relay", "daemon", "remove"},
	} {
		if _, err := runTerma(t, args...); err == nil {
			t.Fatalf("%v succeeded against a newer setup", args)
		}
		if _, err := os.Stat(filepath.Join(stateDir, spool.Dir)); err != nil || !claim.Enabled(stateDir) || !selfupdate.NeedsRefresh(stateDir, testApp.version) {
			t.Fatalf("%v changed personal-org state", args)
		}
	}
}

func TestSunsetCleanupRetriesWhenExporterFails(t *testing.T) {
	srv, hits := failOnAnyBackendRequest(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GEMINI_CLI_HOME", home)
	_, stateDir := seedActiveSetup(t, srv)
	seedRelayExporters(t, stateDir, "gemini")
	prevVersion := testApp.version
	testApp.version = "v0.3.4"
	t.Cleanup(func() { testApp.version = prevVersion })

	// Corrupt settings while retaining the token substring so UnconfigureRelay fails.
	geminiSettings := filepath.Join(home, ".gemini", "settings.json")
	validData, err := os.ReadFile(geminiSettings)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(geminiSettings, []byte("{/tok-0123456789abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}

	if out, err := runTerma(t, "update", "--refresh"); err == nil || strings.Contains(out, "Stopped") {
		t.Fatalf("expected update --refresh to report exporter failure: %v\n%s", err, out)
	}
	if !selfupdate.NeedsRefresh(stateDir, testApp.version) {
		t.Error("refreshed marker was saved despite exporter failure; retry would be skipped")
	}
	if claim.Enabled(stateDir) {
		t.Error("partial cleanup left the old relay enabled")
	}
	if _, err := os.Stat(filepath.Join(stateDir, spool.Dir)); !os.IsNotExist(err) {
		t.Errorf("spool dir was not cleared during partial cleanup: %v", err)
	}

	// Once the settings file is readable again, the next command retries and finishes cleanup.
	if err := os.WriteFile(geminiSettings, validData, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runTerma(t, "doctor")
	if code, ok := exitCodeOf(err); !ok || code != 1 {
		t.Fatalf("terma doctor: err = %v, want exit code 1\n%s", err, out)
	}
	if data, _ := os.ReadFile(geminiSettings); strings.Contains(string(data), "otlpEndpoint") {
		t.Errorf("retry did not remove otlpEndpoint from Gemini settings:\n%s", data)
	}
	if claim.Enabled(stateDir) {
		t.Error("relay token remained active after retry succeeded")
	}
	if selfupdate.NeedsRefresh(stateDir, testApp.version) {
		t.Error("refreshed marker was not saved after retry succeeded")
	}
	if hits.Load() != 0 {
		t.Fatalf("backend received %d requests, want 0", hits.Load())
	}
}

func TestTeardownSignOutMakesNoBackendCalls(t *testing.T) {
	srv, hits := failOnAnyBackendRequest(t)
	_, configDir, stateDir, _ := nateTestEnvironment(t)
	if err := config.UpdateProfile(configDir, config.DefaultProfile, func(p *config.Profile) {
		p.APIURL = srv.URL
		p.AuthURL = srv.URL
		p.AppURL = srv.URL
		p.OTLPURL = srv.URL
		p.OrganizationID = "org-1"
		p.Team = "team-1"
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.SaveCredential(configDir, config.DefaultProfile, &auth.Credential{
		AccessToken:    "tok-access",
		RefreshToken:   "tok-refresh",
		OrganizationID: "org-1",
		AuthURL:        srv.URL,
		ExpiresAt:      time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(claim.Dir(stateDir), 0o700); err != nil {
		t.Fatal(err)
	}
	out, err := runTerma(t, "teardown", "--sign-out", "--yes")
	if err != nil {
		t.Fatalf("teardown --sign-out: %v\n%s", err, out)
	}
	if hits.Load() != 0 {
		t.Fatalf("teardown --sign-out made %d backend requests, want 0", hits.Load())
	}
	creds, err := auth.Credentials(configDir, config.DefaultProfile)
	if err != nil {
		t.Fatal(err)
	}
	if len(creds) != 0 {
		t.Fatalf("credentials survived teardown --sign-out: %+v", creds)
	}
}

func TestUpgradeCommandByInstallMethod(t *testing.T) {
	cases := []struct {
		name, exe, goos, want string
	}{
		{"macos install script", "/Users/dev/.local/bin/terma", "darwin", "curl -fsSL https://terma.ai/install.sh | bash"},
		{"linux install script", "/home/dev/.local/bin/terma", "linux", "curl -fsSL https://terma.ai/install.sh | bash"},
		{"windows install script", `C:\Users\dev\AppData\Local\Programs\terma\terma.exe`, "windows", "irm https://terma.ai/install.ps1 | iex"},
		{"homebrew cask", "/opt/homebrew/Caskroom/terma/0.3.4/terma", "darwin", "brew upgrade terma"},
		{"homebrew cellar", "/opt/homebrew/Cellar/terma/0.3.4/bin/terma", "darwin", "brew upgrade terma"},
		{"npm project", "/work/app/node_modules/@miradorlabs/terma/bin/terma", "darwin", "npm install @miradorlabs/terma@latest"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := upgradeCommand(tc.exe, "0.3.4", tc.goos); got != tc.want {
				t.Errorf("upgradeCommand(%q, 0.3.4, %q) = %q, want %q", tc.exe, tc.goos, got, tc.want)
			}
		})
	}
}

func TestSunsetBinaryDoesNotImportBackendOrDeliveryPackages(t *testing.T) {
	out, err := exec.Command("go", "list", "-f", "{{range .Deps}}{{println .}}{{end}}", "github.com/miradorlabs/terma-cli/cmd/terma").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}
	deps := string(out)
	for _, forbidden := range []string{
		"github.com/miradorlabs/terma-cli/internal/account/api",
		"github.com/miradorlabs/terma-cli/internal/delivery",
		"github.com/miradorlabs/terma-cli/internal/policy",
		"github.com/miradorlabs/terma-cli/internal/setup",
	} {
		if strings.Contains(deps, forbidden) {
			t.Errorf("cmd/terma still links %s", forbidden)
		}
	}
}
