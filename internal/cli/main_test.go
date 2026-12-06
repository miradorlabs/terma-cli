package cli

import (
	"cmp"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/builtin"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

var testApp = func() *App {
	app := New(builtin.Agents, "dev")
	app.binDirs = func() []string { return nil }
	return app
}()

func TestMain(m *testing.M) {
	os.Exit(runIsolated(m))
}

func runIsolated(m *testing.M) int {
	if out, err := exec.Command("go", "env", "GOCACHE", "GOMODCACHE", "GOPATH").Output(); err == nil {
		vals := strings.Split(strings.TrimSpace(string(out)), "\n")
		for i, k := range []string{"GOCACHE", "GOMODCACHE", "GOPATH"} {
			if i < len(vals) && vals[i] != "" {
				_ = os.Setenv(k, vals[i])
			}
		}
	}
	home, err := os.MkdirTemp("", "terma-cmd-home")
	if err != nil {
		fmt.Fprintln(os.Stderr, "private home:", err)
		return 1
	}
	defer func() { _ = os.RemoveAll(home) }()
	for k, v := range map[string]string{
		"HOME":                        home,
		"USERPROFILE":                 home,
		"APPDATA":                     filepath.Join(home, "AppData", "Roaming"),
		"LOCALAPPDATA":                filepath.Join(home, "AppData", "Local"),
		"SHELL":                       "/bin/zsh",
		"XDG_CONFIG_HOME":             home + "/.config",
		"CLAUDE_CONFIG_DIR":           home + "/.claude",
		"CODEX_HOME":                  home + "/.codex",
		"GROK_HOME":                   home + "/.grok",
		"TERMA_CONFIG_DIR":            home + "/.config/terma",
		"TERMA_STATE_DIR":             home + "/.local/state/terma",
		"GEMINI_CLI_HOME":             home,
		"T3CODE_HOME":                 home + "/.t3",
		"COPILOT_HOME":                home + "/.copilot",
		"VSCODE_APPDATA":              home + "/.vscode-data",
		"ZDOTDIR":                     home,
		"GIT_CONFIG_NOSYSTEM":         "1",
		"PI_CODING_AGENT_DIR":         "",
		"PI_CODING_AGENT_SESSION_DIR": "",
		"PI_CONFIG_DIR":               "",
		"OPENCODE_DB":                 "",
		"MUSE_SESSION_ID":             "",
		"XDG_DATA_HOME":               home + "/.local/share",
		"TERMA_POLICY_STUB":           `{"mode":"repo","repositories":["github.com/acme/app"],"include_prompts":true,"include_tool_content":true,"default_project_id":"project"}`,
	} {
		_ = os.Setenv(k, v)
	}
	if got, err := os.UserHomeDir(); err != nil || got != home {
		fmt.Fprintf(os.Stderr, "isolated home mismatch: got %q (%v), want %q\n", got, err, home)
		return 1
	}
	testApp.configure(home+"/.config/terma", home+"/.local/state/terma")
	return m.Run()
}

var appRepo = config.Repository{Origin: "github.com/acme/app"}

func selectPolicy(t *testing.T, pol config.Policy) {
	t.Helper()
	if err := config.WritePolicy(testApp.stateDir, pol); err != nil {
		t.Fatal(err)
	}
	if err := config.UpdateProfile(testApp.dir, config.DefaultProfile, func(p *config.Profile) { p.Project = pol.ProjectID }); err != nil {
		t.Fatal(err)
	}
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	lane := ""
	switch {
	case cfg.ServerKeySignIn:
		lane = sendas.NoPersonLane
	case cfg.Account != "":
		lane = cfg.Account
	default:
		lane = auth.Account(cfg.Dir, cfg.ProfileName, cfg.AuthURL)
	}
	if !routing.ValidAccount(lane) || pol.ProjectID == "" || pol.FetchedAt.IsZero() {
		return
	}
	orgID := cmp.Or(pol.OrganizationID, cfg.OrganizationID, "org-test")
	authURL := cmp.Or(pol.AuthURL, cfg.AuthURL, "https://auth.example.test")
	pol.OrganizationID, pol.AuthURL = orgID, authURL
	tm := routing.Project{
		OrganizationID: orgID,
		AuthURL:        authURL,
		ProjectID:      pol.ProjectID,
		Personal:       pol.Global(),
		Policy:         pol,
	}
	if _, err := routing.Replace(testApp.stateDir, cfg.ProfileName, nil, lane, func(s *routing.State) error {
		_, err := s.Select(tm)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	markReady(t, testApp.stateDir)
}

func markReady(t *testing.T, stateDir string) {
	t.Helper()
	if err := config.MarkStateReady(stateDir); err != nil {
		t.Fatal(err)
	}
}

func admitHere(t *testing.T, root, project string) {
	t.Helper()
	if cfg, err := testApp.loadConfig(); err == nil && !cfg.ServerKeySignIn && cfg.Account == "" && auth.Account(cfg.Dir, cfg.ProfileName, cfg.AuthURL) == "" {
		signInHereAs(t, "u-test")
	}
	pol := config.Policy{Mode: config.ModeRepo, Repositories: []string{"github.com/acme/" + filepath.Base(root)}, IncludePrompts: true, IncludeToolContent: true, GitHooks: true,
		ProjectID: project, Revision: 1, FetchedAt: time.Now()}
	selectPolicy(t, pol)
}

func signInHereAs(t *testing.T, user string) string {
	t.Helper()
	const authURL = "https://auth.example.test"
	if err := saveSignIn(testApp.dir, &auth.Credential{AccessToken: "token-of-" + user, SessionID: "s-" + user, UserID: user,
		AuthURL: authURL, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	acct := auth.AccountKey(authURL, user)
	if st, found, err := routing.Load(testApp.stateDir, config.DefaultProfile); err == nil && found && st.Account != acct {
		_, err := routing.Replace(testApp.stateDir, config.DefaultProfile, nil, acct, func(s *routing.State) error {
			for _, tm := range st.Projects {
				if _, err := s.Select(tm); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return acct
}

func newTestRelay(o relay.Options) *relay.Relay {
	o.Correlators, o.Capturers = testApp.agents.With[shape.Correlator](), testApp.agents.With[shape.Capturer]()
	return relay.New(o)
}

func harnessOf(t *testing.T, name string) harness.Harness {
	t.Helper()
	e, ok := testApp.agents.Find[agents.Exporting](name)
	if !ok {
		t.Fatalf("no exporting agent %q", name)
	}
	return e.Harness()
}

func claudeHarness(t *testing.T) struct {
	harness.Harness
	agents.StatusLiner
} {
	t.Helper()
	line, ok := testApp.agents.Find[agents.StatusLiner]("claude")
	if !ok {
		t.Fatal("claude lost its status line")
	}
	return struct {
		harness.Harness
		agents.StatusLiner
	}{harnessOf(t, "claude"), line}
}

func local(t *testing.T, h harness.Harness, root string) harness.Harness {
	t.Helper()
	l, ok := h.Local(root)
	if !ok {
		t.Fatalf("%s has no repository scope", h.Name())
	}
	return l
}
