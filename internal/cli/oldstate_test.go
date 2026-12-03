package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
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
		filepath.Join(testApp.dir, "keys.json"):                              `{"keys":{}}`,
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

func TestStateFromTerma03IsNotSetUp(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	sandboxMachine(t)
	seeded := seedV03State(t, f)

	cfg, err := testApp.loadConfig()
	if err != nil || cfg.Project != "" || cfg.Policy.Validated() {
		t.Fatalf("config = project %q policy %+v, %v; want nothing set up", cfg.Project, cfg.Policy, err)
	}
	if p := testApp.hookProfile(); p.Routing == nil || p.Routing.Usable() {
		t.Fatalf("hook routing = %+v; want it unusable, so hooks send nothing", p.Routing)
	}
	if _, _, err := projectsJSON(t); err == nil || !strings.Contains(err.Error(), "run `terma setup`") {
		t.Fatalf("projects = %v; want it to say run `terma setup`", err)
	}
	out, _ := runTerma(t, "doctor")
	if !strings.Contains(out, "no routing state") || !strings.Contains(out, "terma setup") {
		t.Fatalf("doctor does not say to run `terma setup`:\n%s", out)
	}
	if out, err := runTerma(t, "status"); err != nil && !strings.Contains(out+err.Error(), "terma setup") {
		t.Fatalf("status = %v\n%s", err, out)
	}
	if _, err := runTerma(t, "spool", "flush"); err == nil || !strings.Contains(err.Error(), "terma setup") {
		t.Errorf("spool flush = %v; want it to say run `terma setup`", err)
	}
	_, _ = runTerma(t, "hook", "codex", "Stop")
	_, _ = runTerma(t, "spool", "await-push", filepath.Join(testApp.stateDir, "pushes", "p1.json"))
	for path, body := range seeded {
		if got, err := os.ReadFile(path); err != nil || string(got) != body {
			t.Errorf("%s changed while the machine was not set up: %v", path, err)
		}
	}
}

func stillSeeded(t *testing.T, files map[string]string) {
	t.Helper()
	for path, body := range files {
		if got, err := os.ReadFile(path); err != nil || string(got) != body {
			t.Errorf("%s changed: %v", path, err)
		}
	}
}

func TestRefusedSetupLeavesTerma03Intact(t *testing.T) {
	gateway := newFakeAuth(t)
	gateway.orgs = []organization{orgA(), orgB()}
	setupMachine(t, gateway)
	seeded := seedV03State(t, gateway)
	if _, err := runTerma(t, "setup", "--harness", "codex", "--yes"); err == nil || !strings.Contains(err.Error(), "Nothing was set up.") {
		t.Fatalf("setup = %v, want the incompatible refusal", err)
	}
	stillSeeded(t, seeded)
	if config.StateCurrent(testApp.stateDir) {
		t.Fatal("a refused setup marked the machine as set up")
	}
}

func TestSetupOverTerma03RemovesItsStateAndWritesOnlyTheNew(t *testing.T) {
	gateway := newFakeAuth(t)
	setupMachine(t, gateway)
	seeded := seedV03State(t, gateway)
	if out, _ := runTerma(t, "doctor"); !strings.Contains(out, "a previous terma left files") {
		t.Fatalf("doctor does not flag the previous terma's files:\n%s", out)
	}
	if out, err := runTerma(t, "setup", "--harness", "codex", "--yes"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	for path := range seeded {
		switch filepath.Base(path) {
		case "config.json", "keys.json":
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
	if b, err := os.ReadFile(filepath.Join(testApp.dir, "keys.json")); err != nil || strings.Join(strings.Fields(string(b)), "") != `{"keys":{}}` {
		t.Errorf("keys.json after setup = %s, %v; want its keys kept", b, err)
	}
	if b, _ := os.ReadFile(filepath.Join(testApp.dir, "config.json")); strings.Contains(string(b), `"team`) {
		t.Errorf("config.json keeps 0.3.x keys: %s", b)
	}
	if !config.StateCurrent(testApp.stateDir) || len(loadState(t).Projects) != 1 {
		t.Fatal("setup did not write the new state")
	}
	if out, _ := runTerma(t, "doctor"); strings.Contains(out, "a previous terma left files") {
		t.Fatalf("doctor still flags leftovers after setup:\n%s", out)
	}
	queued := filepath.Join(testApp.stateDir, "spool", "events.jsonl")
	if err := os.WriteFile(queued, []byte(`{"name":"queued"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := runTerma(t, "setup", "--harness", "codex", "--yes"); err != nil {
		t.Fatalf("setup again: %v\n%s", err, out)
	}
	stillSeeded(t, map[string]string{queued: `{"name":"queued"}` + "\n"})
	if _, err := runTerma(t, "teardown", "--yes"); err != nil {
		t.Fatal(err)
	}
	for _, rel := range append(append([]string{config.StateFormatFile, projectNamesDir}, sharedStatePaths...), retiredStatePaths...) {
		if _, err := os.Stat(filepath.Join(testApp.stateDir, rel)); err == nil {
			t.Errorf("teardown left %s", rel)
		}
	}
}
