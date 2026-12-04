package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/builtin"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

type agentsContract struct {
	HelpFlags []string             `json:"helpFlags"`
	Cases     []agentsContractCase `json:"cases"`
}

type agentsContractCase struct {
	Name     string          `json:"name"`
	Args     []string        `json:"args"`
	ExitCode int             `json:"exitCode"`
	Output   json.RawMessage `json:"output"`
}

func loadAgentsContract(t *testing.T) agentsContract {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "cli_agents_contract.json"))
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var raw struct {
		Comment []string `json:"$comment"`
		agentsContract
	}
	if err := dec.Decode(&raw); err != nil {
		t.Fatal(err)
	}
	c := raw.agentsContract
	if len(c.Cases) == 0 || len(c.HelpFlags) == 0 {
		t.Fatal("agents contract has no cases")
	}
	return c
}

type stubAgent struct {
	name, display string
	installed     bool
	connected     bool
}

func (s stubAgent) Name() string                      { return s.name }
func (s stubAgent) DisplayName() string               { return s.display }
func (s stubAgent) Present() bool                     { return s.installed }
func (s stubAgent) Installed(context.Context) bool    { return s.installed }
func (s stubAgent) Events() map[string]agents.Handler { return nil }
func (s stubAgent) FlushAfter() []string              { return nil }
func (s stubAgent) HookPluginInstalled() bool         { return s.connected }

type stubHistoryAgent struct {
	stubAgent
}

func (s stubHistoryAgent) SourceSystem() string { return s.name }

func (s stubHistoryAgent) DiscoverHistory(context.Context, agents.HistoryDiscoverOptions) ([]agents.HistoryFile, error) {
	return nil, nil
}

func (s stubHistoryAgent) ReadHistory(context.Context, agents.HistoryFile, agents.HistoryReadOptions, func(agents.HistorySegment) error) error {
	return nil
}

func registryFromContractRows(rows []agentRow) *agents.Registry {
	var all, supported []agents.Agent
	for _, r := range rows {
		base := stubAgent{name: r.Name, display: r.DisplayName, installed: r.Installed, connected: r.Connected}
		var a agents.Agent = base
		if r.History {
			a = stubHistoryAgent{base}
		}
		all = append(all, a)
		if r.Supported {
			supported = append(supported, a)
		}
	}
	return agents.New(all...).Support(supported...)
}

func isolateAgentEnv(t *testing.T, homeDir, pathDir string) string {
	t.Helper()
	managedRoot := t.TempDir()
	prevManaged := testApp.managedRoot
	testApp.managedRoot = managedRoot
	t.Cleanup(func() { testApp.managedRoot = prevManaged })

	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)
	t.Setenv("APPDATA", filepath.Join(homeDir, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(homeDir, "AppData", "Local"))
	t.Setenv("PATH", pathDir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(homeDir, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(homeDir, ".local", "share"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(homeDir, ".claude"))
	t.Setenv("CODEX_HOME", filepath.Join(homeDir, ".codex"))
	t.Setenv("GROK_HOME", filepath.Join(homeDir, ".grok"))
	t.Setenv("COPILOT_HOME", filepath.Join(homeDir, ".copilot"))
	t.Setenv("VSCODE_APPDATA", filepath.Join(homeDir, ".vscode-data"))
	t.Setenv("GEMINI_CLI_HOME", homeDir)
	t.Setenv("T3CODE_HOME", filepath.Join(homeDir, ".t3"))
	t.Setenv("PI_CODING_AGENT_DIR", "")
	t.Setenv("PI_CONFIG_DIR", "")
	return managedRoot
}

var canaryBinaries = []string{
	"claude", "codex", "copilot", "opencode", "omp", "pi",
	"agy", "grok", "muse", "cursor", "hermes", "gemini", "dsh",
}

func writeCanaryBinaries(t *testing.T, binDir, markerPath string) {
	t.Helper()
	script := "#!/bin/sh\necho executed >> '" + markerPath + "'\nexit 99\n"
	for _, name := range canaryBinaries {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAgentsBuiltinAllImplementPresent(t *testing.T) {
	reg := builtin.Agents(t.TempDir())
	for _, a := range reg.All() {
		if _, ok := a.(agents.Present); !ok {
			t.Errorf("builtin agent %s does not implement agents.Present", a.Name())
		}
	}
}

func TestAgentsContractMatchesEncoderAndBuiltin(t *testing.T) {
	c := loadAgentsContract(t)
	reg := builtin.AgentsOn(t.TempDir(), "darwin")
	var wantMeta []agentRow
	for _, supported := range []bool{true, false} {
		for _, a := range reg.All() {
			if reg.IsSupported(a.Name()) != supported {
				continue
			}
			_, readsHistory := a.(agents.HistorySource)
			setupFlag := ""
			if supported {
				setupFlag = a.Name()
			}
			wantMeta = append(wantMeta, agentRow{
				Name:        a.Name(),
				DisplayName: a.DisplayName(),
				Supported:   supported,
				History:     supported && readsHistory,
				SetupFlag:   setupFlag,
			})
		}
	}

	for _, tc := range c.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			var decoded agentsView
			dec := json.NewDecoder(bytes.NewReader(tc.Output))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&decoded); err != nil {
				t.Fatalf("fixture does not decode into agentsView: %v", err)
			}
			if decoded.SchemaVersion != agentsSchemaVersion {
				t.Errorf("schema_version = %d, want %d", decoded.SchemaVersion, agentsSchemaVersion)
			}
			if decoded.Agents == nil {
				t.Fatal("agents slice is nil")
			}

			var encoded bytes.Buffer
			if err := output.Render(&encoded, output.FormatJSON, output.Table{}, decoded); err != nil {
				t.Fatal(err)
			}
			var wantCanon, gotCanon bytes.Buffer
			if err := json.Compact(&wantCanon, tc.Output); err != nil {
				t.Fatal(err)
			}
			if err := json.Compact(&gotCanon, encoded.Bytes()); err != nil {
				t.Fatal(err)
			}
			if gotCanon.String() != wantCanon.String() {
				t.Errorf("re-encoded JSON differs from fixture\n got: %s\nwant: %s", gotCanon.String(), wantCanon.String())
			}

			gotMeta := make([]agentRow, len(decoded.Agents))
			for i, r := range decoded.Agents {
				gotMeta[i] = agentRow{
					Name:        r.Name,
					DisplayName: r.DisplayName,
					Supported:   r.Supported,
					History:     r.History,
					SetupFlag:   r.SetupFlag,
				}
			}
			if !reflect.DeepEqual(gotMeta, wantMeta) {
				t.Errorf("fixture agent metadata differs from builtin.AgentsOn(darwin)\n got: %+v\nwant: %+v", gotMeta, wantMeta)
			}
		})
	}
}

func TestAgentsContractCasesReplayAgainstCommand(t *testing.T) {
	c := loadAgentsContract(t)
	for _, tc := range c.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			var want agentsView
			if err := json.Unmarshal(tc.Output, &want); err != nil {
				t.Fatal(err)
			}
			reg := registryFromContractRows(want.Agents)
			app := New(func(string) *agents.Registry { return reg }, "dev")
			app.managedRoot = t.TempDir()
			app.configure(filepath.Join(t.TempDir(), "missing-cfg"), filepath.Join(t.TempDir(), "missing-state"))

			root := app.NewRootCommand()
			var out, errOut bytes.Buffer
			root.SetOut(&out)
			root.SetErr(&errOut)
			root.SetArgs(tc.Args)
			err := root.ExecuteContext(context.Background())
			code := 0
			if err != nil {
				var ok bool
				if code, ok = exitCodeOf(err); !ok {
					t.Fatalf("unexpected error: %v\nstderr: %s", err, errOut.String())
				}
			}
			if code != tc.ExitCode {
				t.Errorf("exit = %d, want %d", code, tc.ExitCode)
			}
			if errOut.Len() != 0 {
				t.Errorf("unexpected stderr: %q", errOut.String())
			}

			var wantRendered bytes.Buffer
			if err := output.Render(&wantRendered, output.FormatJSON, output.Table{}, want); err != nil {
				t.Fatal(err)
			}
			if out.String() != wantRendered.String() {
				t.Errorf("stdout differs from contract fixture\n got:\n%s\nwant:\n%s", out.String(), wantRendered.String())
			}
		})
	}
}

func TestAgentsHelpListsContractFlags(t *testing.T) {
	out, stderr, err := termaRun{}.exec(t, "agents", "--help")
	if err != nil {
		t.Fatalf("agents --help failed: %v\nstderr: %s", err, stderr)
	}
	for _, f := range loadAgentsContract(t).HelpFlags {
		if !strings.Contains(out, "  "+f+" ") {
			t.Errorf("`terma agents --help` does not list %s:\n%s", f, out)
		}
	}
}

func TestAgentsJSONOfflineUnconfiguredAndReadOnly(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "network forbidden", http.StatusTeapot)
	}))
	defer srv.Close()

	base := t.TempDir()
	cfgDir := filepath.Join(base, "no-config-dir")
	stateDir := filepath.Join(base, "no-state-dir")
	homeDir := filepath.Join(base, "empty-home")
	binDir := filepath.Join(base, "empty-bin")
	for _, d := range []string{homeDir, binDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	useDirs(t, cfgDir, stateDir)
	isolateAgentEnv(t, homeDir, binDir)
	t.Setenv("TERMA_API_URL", srv.URL)
	t.Setenv("TERMA_AUTH_URL", srv.URL)
	t.Setenv("TERMA_APP_URL", srv.URL)
	t.Setenv("TERMA_OTLP_URL", srv.URL)

	stdout, stderr, err := termaRun{}.exec(t, "agents", "--json")
	if err != nil {
		t.Fatalf("terma agents --json failed: %v\nstderr: %s", err, stderr)
	}
	if stderr != "" {
		t.Errorf("unexpected stderr: %q", stderr)
	}
	if hits.Load() != 0 {
		t.Errorf("made %d HTTP requests, want 0", hits.Load())
	}
	for _, p := range []string{cfgDir, stateDir} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("command created %s (err=%v)", p, err)
		}
	}
	entries, err := os.ReadDir(homeDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("command wrote into HOME: %v", entries)
	}

	var got agentsView
	dec := json.NewDecoder(strings.NewReader(stdout))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&got); err != nil {
		t.Fatalf("decode output: %v\n%s", err, stdout)
	}
	if got.SchemaVersion != 1 {
		t.Errorf("schema_version = %d, want 1", got.SchemaVersion)
	}
	if len(got.Agents) != len(testApp.agents.All()) {
		t.Fatalf("len(agents) = %d, want %d", len(got.Agents), len(testApp.agents.All()))
	}

	seenUnsupported := false
	for _, a := range got.Agents {
		if a.Name == "" || a.DisplayName == "" {
			t.Errorf("empty name/display_name in %+v", a)
		}
		if a.Connected {
			t.Errorf("unconfigured agent %s reported connected=true", a.Name)
		}
		if a.Supported {
			if seenUnsupported {
				t.Errorf("supported agent %s appeared after an unsupported agent", a.Name)
			}
			if a.SetupFlag != a.Name {
				t.Errorf("supported agent %s has setup_flag=%q, want %q", a.Name, a.SetupFlag, a.Name)
			}
		} else {
			seenUnsupported = true
			if a.SetupFlag != "" {
				t.Errorf("unsupported agent %s has setup_flag=%q, want empty", a.Name, a.SetupFlag)
			}
			if a.History {
				t.Errorf("unsupported agent %s has history=true, want false", a.Name)
			}
		}
	}

	stdout2, _, err := termaRun{}.exec(t, "agents", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if stdout2 != stdout {
		t.Errorf("non-deterministic output between consecutive runs")
	}

	if runtime.GOOS != "windows" {
		marker := filepath.Join(base, "canary-executed")
		writeCanaryBinaries(t, binDir, marker)

		canaryOut, canaryErr, err := termaRun{}.exec(t, "agents", "--json")
		if err != nil {
			t.Fatalf("agents --json with canary PATH failed: %v\nstderr: %s", err, canaryErr)
		}
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("discovery executed an installed agent binary on PATH (marker %s exists)", marker)
		}
		var withCanaries agentsView
		if err := json.Unmarshal([]byte(canaryOut), &withCanaries); err != nil {
			t.Fatal(err)
		}
		for _, a := range withCanaries.Agents {
			if !a.Installed {
				t.Errorf("agent %s reported installed=false despite canary binary on PATH", a.Name)
			}
			if a.Connected {
				t.Errorf("unconfigured agent %s with canary binary reported connected=true", a.Name)
			}
		}
	}

	cmd := commandNamed(testApp.NewRootCommand(), "agents")
	if testApp.humanFacing(cmd, true) {
		t.Error("agents must not be humanFacing (PersistentPostRun must never trigger updates or writes)")
	}
	if !worksWithoutDirs(cmd) {
		t.Error("agents must work even when config/state dir resolution fails")
	}
	noDirApp := New(builtin.Agents, "dev")
	noDirApp.managedRoot = t.TempDir()
	noDirApp.configure("", "")
	noDirApp.dirErr = errors.New("cannot resolve dirs")
	noDirRoot := noDirApp.NewRootCommand()
	var noDirOut bytes.Buffer
	noDirRoot.SetOut(&noDirOut)
	noDirRoot.SetArgs([]string{"agents", "--json"})
	if err := noDirRoot.ExecuteContext(context.Background()); err != nil {
		t.Fatalf("agents --json failed with dirErr: %v", err)
	}
}

func TestAgentsJSONDetectsInstalledAndConnectedRealAgents(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX executable shims and unix hook paths")
	}
	base := t.TempDir()
	homeDir := filepath.Join(base, "home")
	claudeDir := filepath.Join(homeDir, ".claude")
	ompDir := filepath.Join(homeDir, ".omp", "agent")
	binDir := filepath.Join(base, "bin")
	cfgDir := filepath.Join(base, "cfg")
	stateDir := filepath.Join(base, "state")
	for _, d := range []string{homeDir, claudeDir, ompDir, binDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	useDirs(t, cfgDir, stateDir)
	managedRoot := isolateAgentEnv(t, homeDir, binDir)

	marker := filepath.Join(base, "canary-executed")
	writeCanaryBinaries(t, binDir, marker)

	termaBin := filepath.Join(binDir, "terma")
	if err := os.WriteFile(termaBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	prevExe := testApp.hookExecutable
	testApp.hookExecutable = func() (string, error) { return termaBin, nil }
	t.Cleanup(func() { testApp.hookExecutable = prevExe })

	claudeTelemetryOnly := `{"env":{"CLAUDE_CODE_ENABLE_TELEMETRY":"1","OTEL_EXPORTER_OTLP_ENDPOINT":"http://` + claim.DefaultAddr + `"}}`
	if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(claudeTelemetryOnly), 0o600); err != nil {
		t.Fatal(err)
	}
	ompEnvOnly := "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=http://" + claim.DefaultAddr + "/tok/v1/traces\n"
	if err := os.WriteFile(filepath.Join(ompDir, ".env"), []byte(ompEnvOnly), 0o600); err != nil {
		t.Fatal(err)
	}

	readByName := func() map[string]agentRow {
		t.Helper()
		stdout, stderr, err := termaRun{}.exec(t, "agents", "--json")
		if err != nil {
			t.Fatalf("terma agents --json failed: %v\nstderr: %s", err, stderr)
		}
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("discovery executed an installed agent binary (marker %s exists)", marker)
		}
		var got agentsView
		if err := json.Unmarshal([]byte(stdout), &got); err != nil {
			t.Fatal(err)
		}
		byName := map[string]agentRow{}
		for _, r := range got.Agents {
			byName[r.Name] = r
		}
		return byName
	}

	telemetryOnly := readByName()
	if telemetryOnly["claude"].Connected {
		t.Errorf("claude with telemetry-only settings (zero hooks) reported connected=true: %+v", telemetryOnly["claude"])
	}
	if telemetryOnly["omp"].Connected {
		t.Errorf("omp with .env telemetry only (no extension) reported connected=true: %+v", telemetryOnly["omp"])
	}

	hookEnv := hookmgr.HookEnv(cfgDir, stateDir, os.Getenv)
	installHooks := func(name string) {
		t.Helper()
		u, ok := testApp.agents.Find[agents.UserHooks](name)
		if !ok {
			t.Fatalf("%s missing from UserHooks", name)
		}
		p, err := u.UserHooksPath()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		plan, err := agents.PlanUserHooksStatic(u, filepath.Dir(p), agents.HookCommand(u, termaBin, hookEnv), true)
		if err != nil {
			t.Fatal(err)
		}
		if err := hookmgr.Apply(filepath.Dir(p), plan); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.Remove(filepath.Join(claudeDir, "settings.json")); err != nil {
		t.Fatal(err)
	}
	installHooks("claude")
	installHooks("antigravity")
	installHooks("grok")
	installHooks("muse")

	codexManaged, ok := testApp.agents.Find[agents.ManagedHooks]("codex")
	if !ok {
		t.Fatal("codex missing from ManagedHooks")
	}
	_, codexCfg, err := codexManaged.ManagedConfig(hookmgr.ManagedHookCommand(termaBin))
	if err != nil {
		t.Fatal(err)
	}
	codexManagedPath := codexManaged.ManagedHookFiles(managedRoot)[0]
	if err := os.MkdirAll(filepath.Dir(codexManagedPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codexManagedPath, codexCfg, 0o600); err != nil {
		t.Fatal(err)
	}

	writeDeclarative := func(name, targetPath string) {
		t.Helper()
		d, ok := testApp.agents.Find[agents.Declarative](name)
		if !ok {
			t.Fatalf("%s missing from Declarative", name)
		}
		cfg, err := d.DeclarativeConfig(agents.DeclarativeRequest{
			Terma:    termaBin,
			Endpoint: "http://" + claim.DefaultAddr,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(targetPath, []byte(cfg.Files[0].Content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeDeclarative("omp", filepath.Join(ompDir, "extensions", "terma-omp.ts"))
	writeDeclarative("pi", filepath.Join(homeDir, ".pi", "agent", "extensions", "terma.ts"))

	ocExp, ok := testApp.agents.Find[agents.Exporting]("opencode")
	if !ok {
		t.Fatal("opencode missing from Exporting")
	}
	if err := ocExp.Harness().Connect(harness.Exporter{
		Endpoint: "http://" + claim.DefaultAddr,
		APIKey:   "tok",
		Signals:  harness.AllSignals,
	}, true); err != nil {
		t.Fatal(err)
	}

	byName := readByName()
	for _, name := range []string{"claude", "codex", "antigravity", "grok", "muse", "omp", "pi", "opencode"} {
		r := byName[name]
		if !r.Supported || !r.Installed || !r.Connected || !r.History || r.SetupFlag != name {
			t.Errorf("%s = %+v, want supported+installed+connected+history with setup_flag=%q", name, r, name)
		}
	}
	if byName["muse"].DisplayName != "Muse Code" {
		t.Errorf("muse display_name = %q, want Muse Code", byName["muse"].DisplayName)
	}
	if byName["copilot"].Connected {
		t.Errorf("unconfigured copilot reported connected=true: %+v", byName["copilot"])
	}
	cur := byName["cursor"]
	if cur.Supported || !cur.Installed || cur.Connected || cur.History || cur.SetupFlag != "" {
		t.Errorf("cursor = %+v, want unsupported+installed+not connected+no history+empty setup_flag", cur)
	}
}

func queryAgentsJSON(t *testing.T, marker string) map[string]agentRow {
	t.Helper()
	stdout, stderr, err := termaRun{}.exec(t, "agents", "--json")
	if err != nil {
		t.Fatalf("agents --json failed: %v\nstderr: %s", err, stderr)
	}
	if marker != "" {
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("discovery executed an installed agent binary (marker %s exists)", marker)
		}
	}
	var got agentsView
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatal(err)
	}
	out := map[string]agentRow{}
	for _, r := range got.Agents {
		out[r.Name] = r
	}
	return out
}

func TestAgentsJSONPluginsUnaffectedByRelayState(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX executable shim")
	}
	base := t.TempDir()
	homeDir := filepath.Join(base, "home")
	ompDir := filepath.Join(homeDir, ".omp", "agent")
	binDir := filepath.Join(base, "bin")
	cfgDir := filepath.Join(base, "cfg")
	stateDir := filepath.Join(base, "state")
	for _, d := range []string{homeDir, ompDir, binDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	useDirs(t, cfgDir, stateDir)
	isolateAgentEnv(t, homeDir, binDir)

	marker := filepath.Join(base, "canary-executed")
	writeCanaryBinaries(t, binDir, marker)

	termaBin := filepath.Join(binDir, "terma")
	if err := os.WriteFile(termaBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	writeExt := func(name, endpoint, targetPath string) {
		t.Helper()
		d, ok := testApp.agents.Find[agents.Declarative](name)
		if !ok {
			t.Fatalf("%s missing from Declarative", name)
		}
		cfg, err := d.DeclarativeConfig(agents.DeclarativeRequest{Terma: termaBin, Endpoint: endpoint})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(targetPath, []byte(cfg.Files[0].Content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeExt("pi", "http://127.0.0.1:44111", filepath.Join(homeDir, ".pi", "agent", "extensions", "terma.ts"))
	writeExt("omp", "http://127.0.0.1:44222", filepath.Join(ompDir, "extensions", "terma-omp.ts"))
	if err := os.WriteFile(filepath.Join(ompDir, ".env"), []byte("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=http://127.0.0.1:44222/old-token/v1/traces\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ocExp, ok := testApp.agents.Find[agents.Exporting]("opencode")
	if !ok {
		t.Fatal("opencode missing from Exporting")
	}
	if err := ocExp.Harness().Connect(harness.Exporter{
		Endpoint: "http://127.0.0.1:44333",
		APIKey:   "old-token",
		Signals:  harness.AllSignals,
	}, true); err != nil {
		t.Fatal(err)
	}

	relayDir := claim.Dir(stateDir)
	if err := os.MkdirAll(relayDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(relayDir, daemon.AddrFile), []byte("127.0.0.1:49999\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claim.TokenPath(stateDir), []byte("new-rotated-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	checkConnected := func(label string) {
		t.Helper()
		byName := queryAgentsJSON(t, marker)
		for _, name := range []string{"omp", "pi", "opencode"} {
			if !byName[name].Connected {
				t.Errorf("%s: %s with intact hook plugin reported connected=false despite stale relay state", label, name)
			}
		}
	}

	checkConnected("missing state marker")
	if err := os.WriteFile(filepath.Join(stateDir, config.StateFormatFile), []byte("0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	checkConnected("invalid state marker")
	if err := config.MarkStateReady(stateDir); err != nil {
		t.Fatal(err)
	}
	checkConnected("ready state with rotated addr and token")
}

func TestAgentsJSONAntigravityClientOnlyLayout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX executable shim")
	}
	base := t.TempDir()
	homeDir := filepath.Join(base, "home")
	binDir := filepath.Join(base, "bin")
	cfgDir := filepath.Join(base, "cfg")
	stateDir := filepath.Join(base, "state")
	client1 := filepath.Join(homeDir, ".t3", "userdata", "providers", "antigravity", "a1")
	for _, d := range []string{homeDir, binDir, filepath.Join(client1, "antigravity-acp")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	useDirs(t, cfgDir, stateDir)
	isolateAgentEnv(t, homeDir, binDir)

	marker := filepath.Join(base, "canary-executed")
	writeCanaryBinaries(t, binDir, marker)

	termaBin := filepath.Join(binDir, "terma")
	if err := os.WriteFile(termaBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	prevExe := testApp.hookExecutable
	testApp.hookExecutable = func() (string, error) { return termaBin, nil }
	t.Cleanup(func() { testApp.hookExecutable = prevExe })

	before := queryAgentsJSON(t, marker)["antigravity"]
	if !before.Installed || before.Connected {
		t.Fatalf("antigravity before client install = %+v, want installed=true connected=false", before)
	}

	ag, ok := testApp.agents.Find[agents.UserHooks]("antigravity")
	if !ok {
		t.Fatal("antigravity missing from UserHooks")
	}
	installIn := func(clientHome string) {
		t.Helper()
		dir := filepath.Join(clientHome, "config")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		plan, err := agents.PlanUserHooksStatic(ag, dir, hookmgr.UserHookCommand(termaBin), true)
		if err != nil {
			t.Fatal(err)
		}
		if err := hookmgr.Apply(dir, plan); err != nil {
			t.Fatal(err)
		}
	}

	installIn(client1)
	clientOnly := queryAgentsJSON(t, marker)["antigravity"]
	if !clientOnly.Installed || !clientOnly.Connected {
		t.Fatalf("antigravity with client-only hooks = %+v, want installed=true connected=true", clientOnly)
	}

	client2 := filepath.Join(homeDir, ".t3", "userdata", "providers", "antigravity", "a2")
	if err := os.MkdirAll(filepath.Join(client2, "antigravity-acp"), 0o755); err != nil {
		t.Fatal(err)
	}
	if partial := queryAgentsJSON(t, marker)["antigravity"]; partial.Connected {
		t.Fatalf("antigravity with second unconfigured client reported connected=true: %+v", partial)
	}

	installIn(client2)
	if both := queryAgentsJSON(t, marker)["antigravity"]; !both.Connected {
		t.Fatalf("antigravity with all clients configured reported connected=false: %+v", both)
	}

	geminiCfg := filepath.Join(homeDir, ".gemini", "config")
	if err := os.MkdirAll(geminiCfg, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(geminiCfg, "hooks.json"), []byte(`{"terma":{"enabled":false}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if disabledDefault := queryAgentsJSON(t, marker)["antigravity"]; disabledDefault.Connected {
		t.Fatalf("antigravity with disabled ~/.gemini terma hook reported connected=true: %+v", disabledDefault)
	}
}

func TestAgentsJSONManagedConfigIgnoresCommentedHooks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX executable shim")
	}
	base := t.TempDir()
	homeDir := filepath.Join(base, "home")
	binDir := filepath.Join(base, "bin")
	cfgDir := filepath.Join(base, "cfg")
	stateDir := filepath.Join(base, "state")
	for _, d := range []string{homeDir, binDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	useDirs(t, cfgDir, stateDir)
	managedRoot := isolateAgentEnv(t, homeDir, binDir)

	marker := filepath.Join(base, "canary-executed")
	writeCanaryBinaries(t, binDir, marker)

	termaBin := filepath.Join(binDir, "terma")
	if err := os.WriteFile(termaBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	codexManaged, ok := testApp.agents.Find[agents.ManagedHooks]("codex")
	if !ok {
		t.Fatal("codex missing from ManagedHooks")
	}
	managedPath := codexManaged.ManagedHookFiles(managedRoot)[0]
	if err := os.MkdirAll(filepath.Dir(managedPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(managedPath, []byte("# terma hook --user codex-stop\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := queryAgentsJSON(t, marker)["codex"]; got.Connected {
		t.Fatalf("codex with commented-out requirements.toml reported connected=true: %+v", got)
	}

	_, activeCfg, err := codexManaged.ManagedConfig(hookmgr.ManagedHookCommand(termaBin))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(managedPath, activeCfg, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := queryAgentsJSON(t, marker)["codex"]; !got.Connected {
		t.Fatalf("codex with active requirements.toml reported connected=false: %+v", got)
	}

	prevExe := testApp.hookExecutable
	testApp.hookExecutable = func() (string, error) { return termaBin, nil }
	t.Cleanup(func() { testApp.hookExecutable = prevExe })

	claudeHooks, ok := testApp.agents.Find[agents.UserHooks]("claude")
	if !ok {
		t.Fatal("claude missing from UserHooks")
	}
	claudeManaged, ok := testApp.agents.Find[agents.ManagedHooks]("claude")
	if !ok {
		t.Fatal("claude missing from ManagedHooks")
	}
	claudeUserPath, err := claudeHooks.UserHooksPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(claudeUserPath), 0o700); err != nil {
		t.Fatal(err)
	}
	claudePlan, err := claudeHooks.PlanUserHooks(filepath.Dir(claudeUserPath), hookmgr.UserHookCommand(termaBin), true)
	if err != nil {
		t.Fatal(err)
	}
	if err := hookmgr.Apply(filepath.Dir(claudeUserPath), claudePlan); err != nil {
		t.Fatal(err)
	}
	if got := queryAgentsJSON(t, marker)["claude"]; !got.Connected {
		t.Fatalf("claude with intact user hooks reported connected=false: %+v", got)
	}

	claudeManagedPath := claudeManaged.ManagedHookFiles(managedRoot)[0]
	if err := os.MkdirAll(filepath.Dir(claudeManagedPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claudeManagedPath, []byte(`{"disableAllHooks":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := queryAgentsJSON(t, marker)["claude"]; got.Connected {
		t.Fatalf("claude with managed disableAllHooks=true alongside user hooks reported connected=true: %+v", got)
	}

	if err := os.WriteFile(claudeManagedPath, []byte(`{"allowManagedHooksOnly":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := queryAgentsJSON(t, marker)["claude"]; got.Connected {
		t.Fatalf("claude with managed allowManagedHooksOnly=true alongside user hooks reported connected=true: %+v", got)
	}

	if err := os.Remove(claudeUserPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claudeManagedPath, []byte(`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo hook --user stop"}]}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := queryAgentsJSON(t, marker)["claude"]; got.Connected {
		t.Fatalf("claude with non-terma echo managed command reported connected=true: %+v", got)
	}

	_, claudeHomeCfg, err := claudeManaged.ManagedConfig(hookmgr.ManagedHookCommand("$HOME/.local/bin/terma"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claudeManagedPath, claudeHomeCfg, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := queryAgentsJSON(t, marker)["claude"]; got.Connected {
		t.Fatalf("claude with managed $HOME/.local/bin/terma missing on disk reported connected=true: %+v", got)
	}
	homeTerma := filepath.Join(homeDir, ".local", "bin", "terma")
	if err := os.MkdirAll(filepath.Dir(homeTerma), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(homeTerma, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := queryAgentsJSON(t, marker)["claude"]; !got.Connected {
		t.Fatalf("claude with runnable managed $HOME/.local/bin/terma reported connected=false: %+v", got)
	}

	execManagedPayload, err := json.Marshal(map[string]any{
		"allowManagedHooksOnly": true,
		"hooks": map[string]any{
			"Stop": []any{
				map[string]any{"hooks": []any{map[string]any{"type": "command", "command": termaBin, "args": []string{"hook", "--user", "stop"}}}},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claudeManagedPath, execManagedPayload, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := queryAgentsJSON(t, marker)["claude"]; !got.Connected {
		t.Fatalf("claude with exec-form managed hooks reported connected=false: %+v", got)
	}
}

func TestAgentsJSONCodexUserHooksTrustTransitions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX executable shim")
	}
	base := t.TempDir()
	homeDir := filepath.Join(base, "home")
	binDir := filepath.Join(base, "bin")
	cfgDir := filepath.Join(base, "cfg")
	stateDir := filepath.Join(base, "state")
	for _, d := range []string{homeDir, binDir, cfgDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	useDirs(t, cfgDir, stateDir)
	isolateAgentEnv(t, homeDir, binDir)

	marker := filepath.Join(base, "canary-executed")
	writeCanaryBinaries(t, binDir, marker)

	termaBin := filepath.Join(binDir, "terma")
	if err := os.WriteFile(termaBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	prevExe := testApp.hookExecutable
	testApp.hookExecutable = func() (string, error) { return termaBin, nil }
	t.Cleanup(func() { testApp.hookExecutable = prevExe })

	codexHooks, ok := testApp.agents.Find[agents.UserHooks]("codex")
	if !ok {
		t.Fatal("codex missing from UserHooks")
	}
	codexTrusting, ok := testApp.agents.Find[agents.HookTrusting]("codex")
	if !ok {
		t.Fatal("codex missing from HookTrusting")
	}
	hooksPath, err := codexHooks.UserHooksPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(hooksPath), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := hookmgr.UserHookCommand(termaBin)
	plan, err := codexHooks.PlanUserHooks(filepath.Dir(hooksPath), cmd, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := hookmgr.Apply(filepath.Dir(hooksPath), plan); err != nil {
		t.Fatal(err)
	}

	if awaiting := queryAgentsJSON(t, marker)["codex"]; !awaiting.Installed || awaiting.Connected {
		t.Fatalf("codex awaiting hook approval = %+v, want installed=true connected=false", awaiting)
	}

	if _, err := codexTrusting.SyncHookTrust(hooksPath, cmd, agents.TrustInstall); err != nil {
		t.Fatal(err)
	}
	if approved := queryAgentsJSON(t, marker)["codex"]; !approved.Connected {
		t.Fatalf("codex after hook approval = %+v, want connected=true", approved)
	}

	configPath := filepath.Join(filepath.Dir(hooksPath), "config.toml")
	origConfig, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	disabledConfig := strings.Replace(string(origConfig), "trusted_hash = ", "enabled = false\ntrusted_hash = ", 1)
	if disabledConfig == string(origConfig) {
		t.Fatalf("could not find trusted_hash entry in %s:\n%s", configPath, origConfig)
	}
	if err := os.WriteFile(configPath, []byte(disabledConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	if disabled := queryAgentsJSON(t, marker)["codex"]; disabled.Connected {
		t.Fatalf("codex with disabled user hook = %+v, want connected=false", disabled)
	}

	if err := os.WriteFile(configPath, origConfig, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := codexTrusting.SyncHookTrust(hooksPath, cmd, agents.TrustWithdraw); err != nil {
		t.Fatal(err)
	}
	if revoked := queryAgentsJSON(t, marker)["codex"]; revoked.Connected {
		t.Fatalf("codex with revoked hook trust = %+v, want connected=false", revoked)
	}
}

func TestAgentsTableAndOutputFlag(t *testing.T) {
	reg := registryFromContractRows([]agentRow{
		{Name: "alpha", DisplayName: "Alpha", Supported: true, Installed: true, Connected: true, History: true, SetupFlag: "alpha"},
		{Name: "beta", DisplayName: "Beta", Supported: true, Installed: false, Connected: false, History: false, SetupFlag: "beta"},
		{Name: "gamma", DisplayName: "Gamma", Supported: false, Installed: true, Connected: false, History: false, SetupFlag: ""},
	})
	app := New(func(string) *agents.Registry { return reg }, "dev")
	app.managedRoot = t.TempDir()
	app.configure(t.TempDir(), t.TempDir())

	run := func(args ...string) (string, error) {
		t.Helper()
		defer func() { app.flags = globalFlags{} }()
		root := app.NewRootCommand()
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetArgs(args)
		err := root.ExecuteContext(context.Background())
		return out.String(), err
	}

	table, err := run("agents")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"AGENT", "NAME", "STATUS", "INSTALLED", "HISTORY", "Alpha", "connected", "Beta", "not connected", "Gamma", "coming soon"} {
		if !strings.Contains(table, want) {
			t.Errorf("table output missing %q:\n%s", want, table)
		}
	}

	tableExplicit, err := run("agents", "-o", "table")
	if err != nil {
		t.Fatal(err)
	}
	if tableExplicit != table {
		t.Errorf("-o table differs from default table:\n%s\nvs\n%s", tableExplicit, table)
	}

	jsonFlag, err := run("agents", "--json")
	if err != nil {
		t.Fatal(err)
	}
	jsonOutput, err := run("agents", "-o", "json")
	if err != nil {
		t.Fatal(err)
	}
	if jsonOutput != jsonFlag {
		t.Errorf("-o json differs from --json:\n%s\nvs\n%s", jsonOutput, jsonFlag)
	}

	if _, err := run("agents", "-o", "yaml"); err == nil {
		t.Error("-o yaml succeeded, want error")
	}
}

func TestAgentsWindowsSupportSemantics(t *testing.T) {
	reg := builtin.AgentsOn(t.TempDir(), "windows")
	app := New(func(string) *agents.Registry { return reg }, "dev")
	app.managedRoot = t.TempDir()
	app.configure(filepath.Join(t.TempDir(), "no-cfg"), filepath.Join(t.TempDir(), "no-state"))
	v := app.discoverAgents()

	var supportedNames []string
	byName := map[string]agentRow{}
	for _, r := range v.Agents {
		byName[r.Name] = r
		if r.Supported {
			supportedNames = append(supportedNames, r.Name)
			if r.SetupFlag != r.Name {
				t.Errorf("windows supported %s: setup_flag=%q", r.Name, r.SetupFlag)
			}
		} else {
			if r.SetupFlag != "" || r.Connected || r.History {
				t.Errorf("windows unsupported %s: want empty setup_flag and false connected/history, got %+v", r.Name, r)
			}
		}
	}
	wantSupported := []string{"claude", "codex", "copilot", "omp"}
	if !slices.Equal(supportedNames, wantSupported) {
		t.Errorf("windows supported = %v, want %v", supportedNames, wantSupported)
	}
	museRow, ok := byName["muse"]
	if !ok || museRow.Supported || museRow.History || museRow.SetupFlag != "" || museRow.DisplayName != "Muse Code" {
		t.Errorf("windows muse = %+v (present=%v), want unsupported Muse Code with empty setup_flag and history=false", museRow, ok)
	}
}
