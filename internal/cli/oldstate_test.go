package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
)

func seedV03State(t *testing.T, f *fakeAuth) {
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
	}
	for path, body := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStateFromTerma03IsNotSetUp(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	sandboxMachine(t)
	seedV03State(t, f)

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
	if _, err := os.Stat(filepath.Join(testApp.stateDir, config.PoliciesDir)); !os.IsNotExist(err) {
		t.Fatalf("reading 0.3.x state wrote new policies: %v", err)
	}
}
