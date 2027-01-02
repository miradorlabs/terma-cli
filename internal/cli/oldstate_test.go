package cli

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func seedV03State(t *testing.T, f *fakeAuth) map[string]string {
	t.Helper()
	cred := storedSession(f)
	if err := saveSignIn(testApp.dir, cred); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	files := map[string]string{
		filepath.Join(testApp.dir, "config.json"): `{"active_profile":"default","profiles":{"default":{"account":"` + cred.Account() +
			`","organization_id":"` + orgA().ID + `","team":"proj_old","team_name":"Old"}}}`,
		filepath.Join(testApp.stateDir, "routing", "default.json"): `{"state_id":"s1","generation":1,"profile":"default","account":"` + cred.Account() +
			`","teams":[{"enrollment_id":"e1","organization_id":"` + orgA().ID + `","auth_url":"` + f.srv.URL + `","team_id":"proj_old","epoch":0,"policy":{"mode":"global","team_id":"proj_old","fetched_at":"` + now + `"}}]}`,
		filepath.Join(testApp.stateDir, "policies", "proj_old.json"): `{"mode":"global","revision":1,"team_id":"proj_old","organization_id":"` + orgA().ID +
			`","auth_url":"` + f.srv.URL + `","fetched_at":"` + now + `"}`,
		filepath.Join(testApp.stateDir, "team-names", "default.json"):        `{"teams":{"proj_old":"Old"}}`,
		filepath.Join(testApp.stateDir, "spool", "events.jsonl"):             `{"name":"older","time":"2026-11-20T00:00:00Z","account":"` + cred.Account() + `"}` + "\n",
		filepath.Join(testApp.stateDir, "pushes", "p1.json"):                 `{"id":"p1","refs":[],"event":{"name":"terma.git.push"}}`,
		filepath.Join(testApp.stateDir, "relay", "outbox", "part.bin"):       "old relay part",
		filepath.Join(testApp.stateDir, "relay", "outbox-v2", ".teams", "x"): "old team route",
		filepath.Join(testApp.stateDir, "relay", "claims", "s1.json"):        `{"project_id":"proj_old","tool":"claude","claimed_at":"` + now + `"}`,
		filepath.Join(testApp.dir, "keys.json"):                              `{"keys":{}}`,
		filepath.Join(testApp.stateDir, daemon.RetiredTokenFile): `{"token":"tok-terma03","organization_id":"` + orgA().ID + `","auth_url":"` + f.srv.URL +
			`","retired_at":"` + now + `"}`,
	}
	for path, body := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return files
}

func countingOTLP(t *testing.T) *atomic.Int32 {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("TERMA_OTLP_URL", srv.URL)
	return &n
}

func TestWithoutTheFormatMarkerNothingRunsOrSends(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	sandboxMachine(t)
	sent := countingOTLP(t)
	seeded := seedV03State(t, f)

	if _, _, err := projectsJSON(t); err == nil || !strings.Contains(err.Error(), "run `terma setup`") {
		t.Errorf("projects = %v; want it to say run `terma setup`", err)
	}
	if _, err := runTerma(t, "history", "upload", "--dry-run"); err == nil || !strings.Contains(err.Error(), "run `terma setup`") {
		t.Errorf("history upload = %v; want it to say run `terma setup`", err)
	}
	if out, _ := runTerma(t, "doctor"); !strings.Contains(out, "not set up for this version of terma") || !strings.Contains(out, "terma setup") {
		t.Errorf("doctor does not fail the missing format marker with `terma setup`:\n%s", out)
	} else if strings.Contains(out, "event spool") || strings.Contains(out, "projects") {
		t.Errorf("doctor probed the previous terma's state:\n%s", out)
	}
	if _, err := runTerma(t, "spool", "flush"); err == nil || !strings.Contains(err.Error(), "run `terma setup`") {
		t.Errorf("spool flush = %v; want it to say run `terma setup`", err)
	}
	if _, err := runTerma(t, "relay", "run", "--idle", "0", "--quiet"); err == nil || !strings.Contains(err.Error(), "run `terma setup`") {
		t.Errorf("relay run = %v; want it to refuse with run `terma setup`", err)
	}
	if err := os.WriteFile(claim.TokenPath(testApp.stateDir), []byte("tok-terma03"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := runTerma(t, "relay", "auth-header"); err != nil || out != "{}\n" {
		t.Errorf("relay auth-header = %q, %v; want {} without the format marker", out, err)
	}
	for _, args := range [][]string{{"route", "explain", testApp.stateDir}, {"status"}, {"relay", "setup", "--no-start"}, {"update", "--refresh"}} {
		if _, err := runTerma(t, args...); err == nil || err.Error() != errTornDown.Error() {
			t.Errorf("%v = %v; want %q", args, err, errTornDown)
		}
	}
	if _, err := runTerma(t, "relay", "run", "--service", "--idle", "0", "--quiet"); err != nil {
		t.Errorf("relay run --service = %v; want a clean exit so the service manager does not restart it", err)
	}
	before := treeOf(t, testApp.dir, testApp.stateDir)
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "c0c0c0c0-0000-4000-8000-0000000000aa")
	for _, event := range [][]string{{"codex", "Stop"}, {"statusline"}, {"antigravity-statusline"}, {"antigravity-stop"}, {"post-commit"}} {
		_, _ = runTerma(t, append([]string{"hook"}, event...)...)
	}
	after := treeOf(t, testApp.dir, testApp.stateDir)
	for path, body := range after {
		if before[path] != body {
			t.Errorf("a hook without the format marker wrote %s", path)
		}
	}
	for path := range before {
		if _, ok := after[path]; !ok {
			t.Errorf("a hook without the format marker removed %s", path)
		}
	}
	_, _ = runTerma(t, "spool", "await-push", filepath.Join(testApp.stateDir, "pushes", "p1.json"))
	if n := sent.Load(); n != 0 {
		t.Errorf("%d requests were sent from a machine without the format marker", n)
	}
	stillSeeded(t, seeded)
}

func stillSeeded(t *testing.T, files map[string]string) {
	t.Helper()
	for path, body := range files {
		if got, err := os.ReadFile(path); err != nil || string(got) != body {
			t.Errorf("%s changed: %v", path, err)
		}
	}
}

func TestTeardownDoesNotCountWhatAnEarlierTermaQueued(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	sandboxMachine(t)
	seedV03State(t, f)
	out, err := runTerma(t, "teardown", "--yes")
	if err != nil {
		t.Fatalf("teardown: %v\n%s", err, out)
	}
	if strings.Contains(out, "Not sent yet") || strings.Contains(out, "had not been sent") {
		t.Fatalf("teardown read an earlier terma's queue, and offered to send it:\n%s", out)
	}
}

func TestRefusedSetupLeavesTerma03Intact(t *testing.T) {
	for _, tc := range []struct {
		name             string
		previousInsecure bool
		requestInsecure  bool
	}{
		{name: "keep storage"},
		{name: "request file storage", requestInsecure: true},
		{name: "request keychain storage", previousInsecure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gateway := newFakeAuth(t)
			gateway.orgs = []organization{orgB()}
			setupMachine(t, gateway)
			seeded := seedV03State(t, gateway)
			if tc.previousInsecure {
				path := config.Path(testApp.dir)
				seeded[path] = strings.Replace(seeded[path], "{", `{"insecure_storage":true,`, 1)
				if err := os.WriteFile(path, []byte(seeded[path]), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			before := treeOf(t, testApp.dir, testApp.stateDir)
			args := []string{"setup", "--harness", "codex", "--yes", "--no-browser"}
			if tc.requestInsecure {
				args = append(args, "--insecure-storage")
			}
			if _, err := runTerma(t, args...); err == nil || !strings.Contains(err.Error(), "Nothing was set up. "+olderLeftAsIs) {
				t.Fatalf("setup = %v, want the incompatible refusal saying the previous setup was left as it was", err)
			}
			stillSeeded(t, seeded)
			after := treeOf(t, testApp.dir, testApp.stateDir)
			for path, body := range after {
				if before[path] != body {
					t.Errorf("a refused setup wrote %s", path)
				}
			}
			for path := range before {
				if _, ok := after[path]; !ok {
					t.Errorf("a refused setup removed %s", path)
				}
			}
		})
	}
}

func treeOf(t *testing.T, dirs ...string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, dir := range dirs {
		_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				b, _ := os.ReadFile(p)
				out[p] = string(b)
			}
			return nil
		})
	}
	return out
}

func TestSetupOverTerma03RemovesItsStateAndWritesOnlyTheNew(t *testing.T) {
	for _, tc := range []struct {
		name string
		orgs []organization
	}{
		{"a single personal workspace", nil},
		{"an account also in a shared organization", []organization{orgB(), orgA()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gateway := newFakeAuth(t)
			if tc.orgs != nil {
				gateway.orgs = tc.orgs
			}
			setupMachine(t, gateway)
			seeded := seedV03State(t, gateway)
			if out, _ := runTerma(t, "doctor"); !strings.Contains(out, "a previous terma's files are still here") {
				t.Fatalf("doctor does not name the previous terma's files:\n%s", out)
			}
			out, err := runTerma(t, "setup", "--harness", "codex", "--yes", "--no-browser")
			if err != nil {
				t.Fatalf("setup: %v\n%s", err, out)
			}
			if warned := strings.Contains(out, "Routing"); warned != (tc.orgs != nil) {
				t.Errorf("routing warning shown = %v, want %v:\n%s", warned, tc.orgs != nil, out)
			}
			org := orgA()
			project := projectsIn(org.ID)[0]
			names := loadProjectNames(testApp.stateDir, config.DefaultProfile)
			if names.Orgs[org.ID] != org.Name || names.Projects[project.ID] != project.Name {
				t.Errorf("setup cached org %q and project %q, want %q and %q", names.Orgs[org.ID], names.Projects[project.ID], org.Name, project.Name)
			}
			for path := range seeded {
				switch filepath.Base(path) {
				case "config.json", "keys.json", daemon.RetiredTokenFile:
					continue
				case "default.json":
					if filepath.Base(filepath.Dir(path)) == routing.StatesDir {
						if b, _ := os.ReadFile(path); strings.Contains(string(b), `"teams"`) {
							t.Errorf("routing state still in the 0.3.x format: %s", b)
						}
						continue
					}
				}
				if _, err := os.Stat(path); err == nil {
					t.Errorf("%s is still there after setup", path)
				}
			}
			if b, _ := os.ReadFile(filepath.Join(testApp.dir, "config.json")); strings.Contains(string(b), `"team`) {
				t.Errorf("config.json keeps 0.3.x keys: %s", b)
			}
			if b, err := os.ReadFile(filepath.Join(testApp.stateDir, config.StateFormatFile)); err != nil || string(b) != "1\n" {
				t.Fatalf("format marker = %q, %v; want 1", b, err)
			}
			if token, err := daemon.Token(testApp.stateDir); err != nil || token == "" || token == "tok-terma03" {
				t.Errorf("relay token after setup = %q, %v; want a new one, not terma 0.3's retired token", token, err)
			}
			if st := loadState(t); len(st.Projects) != 1 || st.Projects[0].ProjectID != project.ID || !st.Projects[0].Personal {
				t.Fatalf("new state projects = %+v, want only the personal default project", st.Projects)
			}
			if out, _ := runTerma(t, "doctor"); strings.Contains(out, "not set up for this version") {
				t.Fatalf("doctor still fails the format after setup:\n%s", out)
			}
			if _, err := runTerma(t, "teardown", "--yes"); err != nil {
				t.Fatal(err)
			}
			if left := testApp.stateEntries(relayIdentity...); len(left) > 0 {
				t.Errorf("teardown left %v in the state dir", left)
			}
		})
	}
}

func TestSetupAgainKeepsAndDeliversWhatIsQueued(t *testing.T) {
	gateway := newFakeAuth(t)
	gateway.orgs = []organization{orgPersonal()}
	gateway.projects = map[string][]project{projectsPersonalOrg: {{ID: projectsPersonalProject, Name: "Personal", OrganizationID: projectsPersonalOrg, IsDefault: true}}}
	gateway.policyBodies = map[string]string{projectsPersonalProject: globalBody}
	setupMachine(t, gateway)
	if out, err := runTerma(t, "setup", "--harness", "codex", "--yes"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	s, err := spool.Open(filepath.Join(testApp.stateDir, spool.Dir))
	if err != nil {
		t.Fatal(err)
	}
	appendEvent(t, s, enrolledProjects(t)[0], time.Now())
	push := filepath.Join(testApp.stateDir, "pushes", "p2.json")
	if err := os.MkdirAll(filepath.Dir(push), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(push, []byte(`{"id":"p2"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := runTerma(t, "setup", "--harness", "codex", "--yes"); err != nil {
		t.Fatalf("setup again: %v\n%s", err, out)
	}
	stillSeeded(t, map[string]string{push: `{"id":"p2"}`})
	sent := countingOTLP(t)
	if out, err := runTerma(t, "spool", "flush", "--force"); err != nil || !strings.Contains(out, "Flushed 1 event") {
		t.Fatalf("flush after setup again: %v\n%s", err, out)
	}
	if sent.Load() == 0 {
		t.Fatal("the event queued between the setups was not delivered")
	}
}

func TestSetupInterruptedBeforeTheMarkerWipesAgain(t *testing.T) {
	gateway := newFakeAuth(t)
	setupMachine(t, gateway)
	seedV03State(t, gateway)
	partial := filepath.Join(testApp.stateDir, "spool", "events.jsonl")
	if err := os.WriteFile(partial, []byte(`{"name":"from the interrupted setup"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if config.StateReady(testApp.stateDir) {
		t.Fatal("the interrupted setup must have left no marker")
	}
	if out, err := runTerma(t, "setup", "--harness", "codex", "--yes"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	if _, err := os.Stat(partial); err == nil {
		t.Error("the rerun kept what the interrupted setup queued")
	}
	if _, err := os.Stat(filepath.Join(testApp.stateDir, "team-names")); err == nil {
		t.Error("the rerun kept the previous terma's state")
	}
	if !config.StateReady(testApp.stateDir) || len(loadState(t).Projects) != 1 {
		t.Fatal("the rerun did not complete")
	}
}
