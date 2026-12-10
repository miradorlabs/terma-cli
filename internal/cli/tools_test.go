package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

type cliToolsContract struct {
	HelpSubcommands        []string               `json:"helpSubcommands"`
	HelpFlags              []string               `json:"helpFlags"`
	InstallHelpSubcommands []string               `json:"installHelpSubcommands"`
	InstallSkillHelpFlags  []string               `json:"installSkillHelpFlags"`
	InstallMCPHelpFlags    []string               `json:"installMCPHelpFlags"`
	Cases                  []cliToolsContractCase `json:"cases"`
	InstallCases           []cliToolsContractCase `json:"installCases"`
	InstallMCPCases        []cliToolsContractCase `json:"installMCPCases"`
}

type cliToolsContractCase struct {
	Name     string          `json:"name"`
	Args     []string        `json:"args"`
	ExitCode int             `json:"exitCode"`
	Output   json.RawMessage `json:"output"`
}

func loadToolsContract(t *testing.T) cliToolsContract {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "cli_tools_contract.json"))
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var raw struct {
		Comment []string `json:"$comment"`
		cliToolsContract
	}
	if err := dec.Decode(&raw); err != nil {
		t.Fatal(err)
	}
	c := raw.cliToolsContract
	if len(c.Cases) == 0 || len(c.HelpSubcommands) == 0 || len(c.HelpFlags) == 0 {
		t.Fatal("tools contract fixture is incomplete")
	}
	return c
}

func sandboxToolsHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, k := range []string{
		"CLAUDE_CONFIG_DIR",
		"CODEX_HOME",
		"XDG_CONFIG_HOME",
		"PI_CODING_AGENT_DIR",
		"PI_CONFIG_DIR",
		"COPILOT_HOME",
		"GROK_HOME",
		"GROK_CLAUDE_SKILLS_ENABLED",
		"GROK_CLAUDE_MCPS_ENABLED",
		"GROK_CURSOR_SKILLS_ENABLED",
		"GROK_CURSOR_MCPS_ENABLED",
	} {
		t.Setenv(k, "")
	}
	useDirs(t, filepath.Join(home, "terma-cfg-absent"), filepath.Join(home, "terma-state-absent"))
	return home
}

func writeToolFixtureFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func findAgentTools(t *testing.T, list []agents.AgentTools, name string) agents.AgentTools {
	t.Helper()
	for _, a := range list {
		if a.Name == name {
			return a
		}
	}
	t.Fatalf("agent %q not found in %+v", name, list)
	return agents.AgentTools{}
}

func TestToolsContractFixtureDecodesAndRoundTrips(t *testing.T) {
	contract := loadToolsContract(t)
	for _, tc := range contract.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			var parsed toolsListOutput
			dec := json.NewDecoder(bytes.NewReader(tc.Output))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&parsed); err != nil {
				t.Fatalf("fixture output failed strict decode: %v", err)
			}
			if parsed.SchemaVersion != toolsSchemaVersion {
				t.Errorf("schema_version = %d, want %d", parsed.SchemaVersion, toolsSchemaVersion)
			}
			reencoded, err := json.Marshal(parsed)
			if err != nil {
				t.Fatal(err)
			}
			var wantNorm, gotNorm bytes.Buffer
			if err := json.Compact(&wantNorm, tc.Output); err != nil {
				t.Fatal(err)
			}
			if err := json.Compact(&gotNorm, reencoded); err != nil {
				t.Fatal(err)
			}
			if gotNorm.String() != wantNorm.String() {
				t.Errorf("round-trip mismatch:\n got: %s\nwant: %s", gotNorm.String(), wantNorm.String())
			}
		})
	}
}

func TestToolsHelpProbesMatchContract(t *testing.T) {
	contract := loadToolsContract(t)

	toolsHelp, stderr, err := termaRun{}.exec(t, "tools", "--help")
	if err != nil {
		t.Fatalf("terma tools --help: %v\nstderr: %s", err, stderr)
	}
	for _, sub := range contract.HelpSubcommands {
		if !strings.Contains(toolsHelp, "  "+sub+" ") {
			t.Errorf("terma tools --help missing subcommand %q:\n%s", sub, toolsHelp)
		}
	}
	for _, forbidden := range []string{"  remove "} {
		if strings.Contains(toolsHelp, forbidden) {
			t.Errorf("terma tools --help unexpectedly exposes %q:\n%s", strings.TrimSpace(forbidden), toolsHelp)
		}
	}

	installHelp, stderr, err := termaRun{}.exec(t, "tools", "install", "--help")
	if err != nil {
		t.Fatalf("terma tools install --help: %v\nstderr: %s", err, stderr)
	}
	for _, sub := range contract.InstallHelpSubcommands {
		if !strings.Contains(installHelp, "  "+sub+" ") {
			t.Errorf("terma tools install --help missing subcommand %q:\n%s", sub, installHelp)
		}
	}

	installSkillHelp, stderr, err := termaRun{}.exec(t, "tools", "install", "skill", "--help")
	if err != nil {
		t.Fatalf("terma tools install skill --help: %v\nstderr: %s", err, stderr)
	}
	for _, flag := range contract.InstallSkillHelpFlags {
		if !strings.Contains(installSkillHelp, flag) {
			t.Errorf("terma tools install skill --help missing flag %q:\n%s", flag, installSkillHelp)
		}
	}

	installMCPHelp, stderr, err := termaRun{}.exec(t, "tools", "install", "mcp", "--help")
	if err != nil {
		t.Fatalf("terma tools install mcp --help: %v\nstderr: %s", err, stderr)
	}
	for _, flag := range contract.InstallMCPHelpFlags {
		if !strings.Contains(installMCPHelp, flag) {
			t.Errorf("terma tools install mcp --help missing flag %q:\n%s", flag, installMCPHelp)
		}
	}

	listHelp, stderr, err := termaRun{}.exec(t, "tools", "list", "--help")
	if err != nil {
		t.Fatalf("terma tools list --help: %v\nstderr: %s", err, stderr)
	}
	for _, flag := range contract.HelpFlags {
		if !strings.Contains(listHelp, flag) {
			t.Errorf("terma tools list --help missing flag %q:\n%s", flag, listHelp)
		}
	}
}

func TestToolsListContractReplayPopulatedAndEmpty(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("contract fixture lists macOS/Linux supported agent set and POSIX tilde paths")
	}
	contract := loadToolsContract(t)

	t.Run("empty_machine", func(t *testing.T) {
		sandboxToolsHome(t)
		var tc cliToolsContractCase
		for _, c := range contract.Cases {
			if c.Name == "empty_machine" {
				tc = c
			}
		}
		stdout, stderr, err := termaRun{}.exec(t, tc.Args...)
		if err != nil {
			t.Fatalf("exec %v: %v\nstderr: %s", tc.Args, err, stderr)
		}
		if stderr != "" {
			t.Errorf("unexpected stderr: %q", stderr)
		}
		assertJSONMatchesFixture(t, stdout, tc.Output)
	})

	t.Run("populated_writable", func(t *testing.T) {
		home := sandboxToolsHome(t)
		writeToolFixtureFile(t, filepath.Join(home, ".claude", "skills", "pdf-tools", "SKILL.md"), "# pdf\n")
		writeToolFixtureFile(t, filepath.Join(home, ".claude.json"), `{
  "mcpServers": {
    "linear": {"type": "http", "url": "https://mcp.linear.app/mcp", "headers": {"Authorization": "Bearer secret"}},
    "filesystem": {"command": "npx", "args": ["-y", "@modelcontextprotocol/server-filesystem"]}
  }
}`)
		writeToolFixtureFile(t, filepath.Join(home, ".codex", "skills", "review-pr", "SKILL.md"), "# review\n")
		writeToolFixtureFile(t, filepath.Join(home, ".codex", "config.toml"), `
[mcp_servers.sentry]
url = "https://mcp.sentry.dev/mcp"

[mcp_servers.context7]
command = "npx"
args = ["-y", "@upstash/context7-mcp"]
`)
		writeToolFixtureFile(t, filepath.Join(home, ".config", "opencode", "skills", "refactor", "SKILL.md"), "# refactor\n")
		writeToolFixtureFile(t, filepath.Join(home, ".config", "opencode", "opencode.json"), `{
  "mcp": {
    "docs": {"type": "remote", "url": "https://docs.example.com/mcp"}
  }
}`)

		var tc cliToolsContractCase
		for _, c := range contract.Cases {
			if c.Name == "populated_writable" {
				tc = c
			}
		}
		stdout, stderr, err := termaRun{}.exec(t, tc.Args...)
		if err != nil {
			t.Fatalf("exec %v: %v\nstderr: %s", tc.Args, err, stderr)
		}
		if stderr != "" {
			t.Errorf("unexpected stderr: %q", stderr)
		}
		assertJSONMatchesFixture(t, stdout, tc.Output)
	})
}

func assertJSONMatchesFixture(t *testing.T, gotStdout string, wantRaw json.RawMessage) {
	t.Helper()
	var gotCompact, wantCompact bytes.Buffer
	if err := json.Compact(&gotCompact, []byte(gotStdout)); err != nil {
		t.Fatalf("stdout is not valid JSON: %v\n%s", err, gotStdout)
	}
	if err := json.Compact(&wantCompact, wantRaw); err != nil {
		t.Fatalf("fixture is not valid JSON: %v", err)
	}
	if gotCompact.String() != wantCompact.String() {
		t.Fatalf("JSON output mismatch:\n got: %s\nwant: %s", gotCompact.String(), wantCompact.String())
	}
}

func TestToolsListOfflineWorksWhenNotSetUpAndWritesNothing(t *testing.T) {
	home := sandboxToolsHome(t)
	cfgDir := filepath.Join(home, "terma-cfg-absent")
	stateDir := filepath.Join(home, "terma-state-absent")

	stdout, stderr, err := termaRun{}.exec(t, "tools", "list", "--json")
	if err != nil {
		t.Fatalf("tools list --json failed when not set up: %v\nstderr: %s", err, stderr)
	}
	if stderr != "" {
		t.Errorf("unexpected stderr: %q", stderr)
	}
	if _, statErr := os.Stat(cfgDir); !os.IsNotExist(statErr) {
		t.Errorf("tools list created config dir %s", cfgDir)
	}
	if _, statErr := os.Stat(stateDir); !os.IsNotExist(statErr) {
		t.Errorf("tools list created state dir %s", stateDir)
	}
	entries, err := os.ReadDir(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("tools list wrote files into empty home: %v", entries)
	}
	if strings.Contains(stdout, ": null") || strings.Contains(stdout, ":null") {
		t.Errorf("JSON output contains null array/field:\n%s", stdout)
	}
}

func TestToolsListJSONSchemaDeterministicOrderAndNonNullSlices(t *testing.T) {
	home := sandboxToolsHome(t)
	writeToolFixtureFile(t, filepath.Join(home, ".claude", "skills", "z-skill", "SKILL.md"), "# z\n")
	writeToolFixtureFile(t, filepath.Join(home, ".claude", "skills", "a-skill", "SKILL.md"), "# a\n")
	writeToolFixtureFile(t, filepath.Join(home, ".claude.json"), `{
  "mcpServers": {
    "z-mcp": {"type": "http", "url": "https://z.example.com/mcp"},
    "a-mcp": {"type": "stdio", "command": "z-bin"}
  }
}`)

	stdout, stderr, err := termaRun{}.exec(t, "tools", "list", "--json")
	if err != nil {
		t.Fatalf("tools list --json: %v\nstderr: %s", err, stderr)
	}

	var parsed toolsListOutput
	dec := json.NewDecoder(strings.NewReader(stdout))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&parsed); err != nil {
		t.Fatalf("strict decode failed: %v\n%s", err, stdout)
	}
	if parsed.SchemaVersion != 1 {
		t.Fatalf("schema_version = %d, want 1", parsed.SchemaVersion)
	}

	agentNames := make([]string, 0, len(parsed.Agents))
	for _, a := range parsed.Agents {
		agentNames = append(agentNames, a.Name)
		if a.Skills == nil {
			t.Errorf("%s has nil skills slice", a.Name)
		}
		if a.MCPServers == nil {
			t.Errorf("%s has nil mcp_servers slice", a.Name)
		}
	}
	if !slices.IsSorted(agentNames) {
		t.Errorf("agents not sorted deterministically: %v", agentNames)
	}

	claudeTools := findAgentTools(t, parsed.Agents, "claude")
	gotSkills := []string{claudeTools.Skills[0].Name, claudeTools.Skills[1].Name}
	if !reflect.DeepEqual(gotSkills, []string{"a-skill", "z-skill"}) {
		t.Errorf("claude skills order = %v, want [a-skill z-skill]", gotSkills)
	}
	gotMCP := []string{claudeTools.MCPServers[0].Name, claudeTools.MCPServers[1].Name}
	if !reflect.DeepEqual(gotMCP, []string{"a-mcp", "z-mcp"}) {
		t.Errorf("claude mcp order = %v, want [a-mcp z-mcp]", gotMCP)
	}
}

func TestToolsListRedactsAllMCPSecretsAcrossAgents(t *testing.T) {
	home := sandboxToolsHome(t)
	secrets := []string{
		"CLAUDE_SECRET_API_KEY_999",
		"Bearer claude-jwt-top-secret",
		"claude-basic-pass-123",
		"claude-query-token-456",
		"--claude-secret-flag=xyz",
		"CODEX_ENV_SECRET_777",
		"Bearer codex-secret-header",
		"codex-url-pass-888",
		"codex-arg-secret-val",
		"OPENCODE_ENV_SECRET_555",
		"Bearer opencode-secret-token",
		"COPILOT_SECRET_ENV_333",
		"OMP_SECRET_HEADER_222",
		"AGY_SECRET_ARG_111",
		"GROK_SECRET_ENV_000",
		"MUSE_SECRET_TOKEN_444",
	}

	writeToolFixtureFile(t, filepath.Join(home, ".claude.json"), `{
  "mcpServers": {
    "linear": {
      "type": "http",
      "url": "https://user:claude-basic-pass-123@mcp.linear.app/mcp?token=claude-query-token-456",
      "headers": {"Authorization": "Bearer claude-jwt-top-secret"}
    },
    "local": {
      "command": "node",
      "args": ["server.js", "--claude-secret-flag=xyz"],
      "env": {"SECRET": "CLAUDE_SECRET_API_KEY_999"}
    }
  }
}`)
	writeToolFixtureFile(t, filepath.Join(home, ".codex", "config.toml"), `
[mcp_servers.sentry]
url = "https://user:codex-url-pass-888@mcp.sentry.dev/mcp"
http_headers = { Authorization = "Bearer codex-secret-header" }

[mcp_servers.local]
command = "npx"
args = ["-y", "codex-arg-secret-val"]

[mcp_servers.local.env]
API_KEY = "CODEX_ENV_SECRET_777"
`)
	writeToolFixtureFile(t, filepath.Join(home, ".config", "opencode", "opencode.json"), `{
  "mcp": {
    "remote": {
      "type": "remote",
      "url": "https://mcp.example.com",
      "headers": {"Authorization": "Bearer opencode-secret-token"}
    },
    "local": {
      "type": "local",
      "command": ["npx", "pkg"],
      "environment": {"TOKEN": "OPENCODE_ENV_SECRET_555"}
    }
  }
}`)
	writeToolFixtureFile(t, filepath.Join(home, ".copilot", "mcp-config.json"), `{
  "mcpServers": {
    "gh": {"command": "gh-mcp", "env": {"GH_TOKEN": "COPILOT_SECRET_ENV_333"}}
  }
}`)
	writeToolFixtureFile(t, filepath.Join(home, ".omp", "agent", "mcp.json"), `{
  "mcpServers": {
    "omp-http": {"type": "http", "url": "https://omp.example.com", "headers": {"X-Key": "OMP_SECRET_HEADER_222"}}
  }
}`)
	writeToolFixtureFile(t, filepath.Join(home, ".gemini", "config", "mcp_config.json"), `{
  "mcpServers": {
    "agy-local": {"command": "agy-mcp", "args": ["--secret", "AGY_SECRET_ARG_111"]}
  }
}`)
	writeToolFixtureFile(t, filepath.Join(home, ".grok", "config.toml"), `
[mcp_servers.grok_tool]
command = "grok-mcp"

[mcp_servers.grok_tool.env]
KEY = "GROK_SECRET_ENV_000"
`)
	writeToolFixtureFile(t, filepath.Join(home, ".config", "muse", "settings.json"), `{
  "mcpServers": {
    "muse-mcp": {"type": "http", "url": "https://muse.example.com/mcp", "headers": {"Authorization": "Bearer MUSE_SECRET_TOKEN_444"}}
  }
}`)

	for _, args := range [][]string{
		{"tools", "list", "--json"},
		{"tools", "list"},
		{"tools", "list", "-o", "json"},
	} {
		stdout, stderr, err := termaRun{}.exec(t, args...)
		if err != nil {
			t.Fatalf("exec %v: %v\nstderr: %s", args, err, stderr)
		}
		combined := stdout + "\n" + stderr
		for _, secret := range secrets {
			if strings.Contains(combined, secret) {
				t.Errorf("%v leaked secret %q in output:\n%s", args, secret, combined)
			}
		}
	}
}

func TestToolsListAntigravitySharedSkillsAndMuseDiscovery(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("antigravity, opencode, pi, and muse are macOS/Linux agents")
	}
	home := sandboxToolsHome(t)

	writeToolFixtureFile(t, filepath.Join(home, ".agents", "skills", "shared-skill", "SKILL.md"), "# shared\n")
	writeToolFixtureFile(t, filepath.Join(home, ".agents", "skills", "override-me", "SKILL.md"), "# shared fallback\n")
	writeToolFixtureFile(t, filepath.Join(home, ".codex", "skills", "override-me", "SKILL.md"), "# codex primary\n")
	writeToolFixtureFile(t, filepath.Join(home, ".claude", "skills", "claude-only", "SKILL.md"), "# claude\n")

	writeToolFixtureFile(t, filepath.Join(home, ".gemini", "config", "skills", "cfg-skill", "SKILL.md"), "# cfg\n")
	writeToolFixtureFile(t, filepath.Join(home, ".gemini", "antigravity-cli", "skills", "cli-skill", "SKILL.md"), "# cli\n")
	writeToolFixtureFile(t, filepath.Join(home, ".gemini", "skills", "gemini-skill", "SKILL.md"), "# gemini\n")
	writeToolFixtureFile(t, filepath.Join(home, ".gemini", "antigravity", "skills", "legacy-skill", "SKILL.md"), "# legacy\n")
	writeToolFixtureFile(t, filepath.Join(home, ".gemini", "antigravity-cli", "skills", "same-cli", "SKILL.md"), "# cli wins\n")
	writeToolFixtureFile(t, filepath.Join(home, ".gemini", "skills", "same-cli", "SKILL.md"), "# shared loses\n")
	writeToolFixtureFile(t, filepath.Join(home, ".gemini", "config", "skills", "same-cli", "SKILL.md"), "# cfg loses\n")
	writeToolFixtureFile(t, filepath.Join(home, ".gemini", "skills", "same-shared", "SKILL.md"), "# shared wins\n")
	writeToolFixtureFile(t, filepath.Join(home, ".gemini", "config", "skills", "same-shared", "SKILL.md"), "# cfg loses\n")
	writeToolFixtureFile(t, filepath.Join(home, ".gemini", "config", "skills", "same-cfg", "SKILL.md"), "# cfg wins\n")
	writeToolFixtureFile(t, filepath.Join(home, ".gemini", "antigravity", "skills", "same-cfg", "SKILL.md"), "# legacy loses\n")
	writeToolFixtureFile(t, filepath.Join(home, ".gemini", "config", "mcp_config.json"), `{
  "mcpServers": {
    "shared-mcp": {"type": "http", "url": "https://primary.example.com/mcp"},
    "cfg-mcp": {"type": "sse", "url": "https://cfg.example.com/sse"}
  }
}`)
	writeToolFixtureFile(t, filepath.Join(home, ".gemini", "antigravity", "mcp_config.json"), `{
  "mcpServers": {
    "shared-mcp": {"command": "legacy-should-lose"},
    "legacy-mcp": {"command": "legacy-bin"}
  }
}`)

	writeToolFixtureFile(t, filepath.Join(home, ".config", "muse", "skills", "muse-skill", "SKILL.md"), "# muse\n")
	writeToolFixtureFile(t, filepath.Join(home, ".config", "muse", "settings.json"), `{
  "schema_version": 1,
  "mcpServers": {
    "muse-settings-mcp": {"type": "http", "url": "https://muse.example.com/mcp"}
  }
}`)
	writeToolFixtureFile(t, filepath.Join(home, ".config", "muse", "mcp.json"), `{
  "mcpServers": {
    "muse-file-mcp": {"command": "muse-tool"}
  }
}`)

	stdout, stderr, err := termaRun{}.exec(t, "tools", "list", "--json")
	if err != nil {
		t.Fatalf("tools list --json: %v\nstderr: %s", err, stderr)
	}
	var parsed toolsListOutput
	if err := json.Unmarshal([]byte(stdout), &parsed); err != nil {
		t.Fatal(err)
	}

	agy := findAgentTools(t, parsed.Agents, "antigravity")
	wantAgySkills := []agents.Skill{
		{Name: "cfg-skill", Path: "~/.gemini/config/skills/cfg-skill"},
		{Name: "cli-skill", Path: "~/.gemini/antigravity-cli/skills/cli-skill"},
		{Name: "gemini-skill", Path: "~/.gemini/skills/gemini-skill"},
		{Name: "legacy-skill", Path: "~/.gemini/antigravity/skills/legacy-skill"},
		{Name: "same-cfg", Path: "~/.gemini/config/skills/same-cfg"},
		{Name: "same-cli", Path: "~/.gemini/antigravity-cli/skills/same-cli"},
		{Name: "same-shared", Path: "~/.gemini/skills/same-shared"},
	}
	if !reflect.DeepEqual(agy.Skills, wantAgySkills) {
		t.Errorf("antigravity skills = %+v, want %+v", agy.Skills, wantAgySkills)
	}
	wantAgyMCP := []agents.MCPServer{
		{Name: "cfg-mcp", Transport: agents.TransportSSE, Source: "~/.gemini/config/mcp_config.json", Writable: true},
		{Name: "legacy-mcp", Transport: agents.TransportStdio, Source: "~/.gemini/antigravity/mcp_config.json", Writable: true},
		{Name: "shared-mcp", Transport: agents.TransportHTTP, Source: "~/.gemini/config/mcp_config.json", Writable: true},
	}
	if !reflect.DeepEqual(agy.MCPServers, wantAgyMCP) {
		t.Errorf("antigravity mcp = %+v, want %+v", agy.MCPServers, wantAgyMCP)
	}

	codexTools := findAgentTools(t, parsed.Agents, "codex")
	wantCodexSkills := []agents.Skill{
		{Name: "override-me", Path: "~/.codex/skills/override-me"},
		{Name: "shared-skill", Path: "~/.agents/skills/shared-skill"},
	}
	if !reflect.DeepEqual(codexTools.Skills, wantCodexSkills) {
		t.Errorf("codex skills = %+v, want %+v", codexTools.Skills, wantCodexSkills)
	}

	for _, sharedAgent := range []string{"copilot", "pi"} {
		a := findAgentTools(t, parsed.Agents, sharedAgent)
		wantSkills := []agents.Skill{
			{Name: "override-me", Path: "~/.agents/skills/override-me"},
			{Name: "shared-skill", Path: "~/.agents/skills/shared-skill"},
		}
		if !reflect.DeepEqual(a.Skills, wantSkills) {
			t.Errorf("%s skills = %+v, want %+v", sharedAgent, a.Skills, wantSkills)
		}
	}

	oc := findAgentTools(t, parsed.Agents, "opencode")
	wantOCSkills := []agents.Skill{
		{Name: "claude-only", Path: "~/.claude/skills/claude-only"},
		{Name: "override-me", Path: "~/.agents/skills/override-me"},
		{Name: "shared-skill", Path: "~/.agents/skills/shared-skill"},
	}
	if !reflect.DeepEqual(oc.Skills, wantOCSkills) {
		t.Errorf("opencode skills = %+v, want %+v", oc.Skills, wantOCSkills)
	}

	museTools := findAgentTools(t, parsed.Agents, "muse")
	wantMuseSkills := []agents.Skill{
		{Name: "claude-only", Path: "~/.claude/skills/claude-only"},
		{Name: "muse-skill", Path: "~/.config/muse/skills/muse-skill"},
		{Name: "override-me", Path: "~/.agents/skills/override-me"},
		{Name: "shared-skill", Path: "~/.agents/skills/shared-skill"},
	}
	if !reflect.DeepEqual(museTools.Skills, wantMuseSkills) {
		t.Errorf("muse skills = %+v, want %+v", museTools.Skills, wantMuseSkills)
	}
	wantMuseMCP := []agents.MCPServer{
		{Name: "muse-settings-mcp", Transport: agents.TransportHTTP, Source: "~/.config/muse/settings.json", Writable: true},
	}
	if !reflect.DeepEqual(museTools.MCPServers, wantMuseMCP) {
		t.Errorf("muse mcp = %+v, want %+v", museTools.MCPServers, wantMuseMCP)
	}
}

func TestToolsListMuseLegacyDualKeyAndForeignSkillsToggle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("muse is a macOS/Linux agent")
	}

	t.Run("legacy mcp_servers accepted", func(t *testing.T) {
		home := sandboxToolsHome(t)
		writeToolFixtureFile(t, filepath.Join(home, ".config", "muse", "settings.json"), `{
  "schema_version": 1,
  "mcp_servers": {
    "legacy-http": {"transport": "streamable_http", "url": "https://legacy.example.com/mcp"},
    "legacy-stdio": {"transport": "stdio", "command": "muse-bin"}
  }
}`)
		stdout, stderr, err := termaRun{}.exec(t, "tools", "list", "--json")
		if err != nil {
			t.Fatalf("tools list --json: %v\nstderr: %s", err, stderr)
		}
		var parsed toolsListOutput
		if err := json.Unmarshal([]byte(stdout), &parsed); err != nil {
			t.Fatal(err)
		}
		m := findAgentTools(t, parsed.Agents, "muse")
		want := []agents.MCPServer{
			{Name: "legacy-http", Transport: agents.TransportHTTP, Source: "~/.config/muse/settings.json", Writable: true},
			{Name: "legacy-stdio", Transport: agents.TransportStdio, Source: "~/.config/muse/settings.json", Writable: true},
		}
		if !reflect.DeepEqual(m.MCPServers, want) {
			t.Fatalf("muse legacy mcp_servers = %+v, want %+v", m.MCPServers, want)
		}
	})

	t.Run("both mcpServers and mcp_servers reports malformed", func(t *testing.T) {
		home := sandboxToolsHome(t)
		writeToolFixtureFile(t, filepath.Join(home, ".config", "muse", "settings.json"), `{
  "schema_version": 1,
  "mcpServers": {
    "canonical": {"type": "http", "url": "https://a.example.com/mcp"}
  },
  "mcp_servers": {
    "legacy": {"transport": "stdio", "command": "bin"}
  }
}`)
		stdout, stderr, err := termaRun{}.exec(t, "tools", "list", "--json")
		if err != nil {
			t.Fatalf("tools list --json: %v\nstderr: %s", err, stderr)
		}
		var parsed toolsListOutput
		if err := json.Unmarshal([]byte(stdout), &parsed); err != nil {
			t.Fatal(err)
		}
		m := findAgentTools(t, parsed.Agents, "muse")
		if len(m.MCPServers) != 0 || m.ConfigStatus != agents.ConfigStatusMalformed {
			t.Fatalf("muse dual-key = (%+v, %q), want (empty, malformed)", m.MCPServers, m.ConfigStatus)
		}
	})

	t.Run("foreign_personal_skills false hides claude and codex roots", func(t *testing.T) {
		home := sandboxToolsHome(t)
		writeToolFixtureFile(t, filepath.Join(home, ".config", "muse", "skills", "muse-own", "SKILL.md"), "# own\n")
		writeToolFixtureFile(t, filepath.Join(home, ".agents", "skills", "agents-shared", "SKILL.md"), "# agents\n")
		writeToolFixtureFile(t, filepath.Join(home, ".claude", "skills", "claude-skill", "SKILL.md"), "# claude\n")
		writeToolFixtureFile(t, filepath.Join(home, ".codex", "skills", "codex-skill", "SKILL.md"), "# codex\n")
		writeToolFixtureFile(t, filepath.Join(home, ".config", "muse", "settings.json"), `{
  "schema_version": 1,
  "context": {
    "foreign_personal_skills": false
  }
}`)
		stdout, stderr, err := termaRun{}.exec(t, "tools", "list", "--json")
		if err != nil {
			t.Fatalf("tools list --json: %v\nstderr: %s", err, stderr)
		}
		var parsed toolsListOutput
		if err := json.Unmarshal([]byte(stdout), &parsed); err != nil {
			t.Fatal(err)
		}
		m := findAgentTools(t, parsed.Agents, "muse")
		want := []agents.Skill{
			{Name: "agents-shared", Path: "~/.agents/skills/agents-shared"},
			{Name: "muse-own", Path: "~/.config/muse/skills/muse-own"},
		}
		if !reflect.DeepEqual(m.Skills, want) {
			t.Fatalf("muse skills with foreign_personal_skills=false = %+v, want %+v", m.Skills, want)
		}
	})

	t.Run("non-absolute CODEX_HOME drops codex root", func(t *testing.T) {
		home := sandboxToolsHome(t)
		t.Setenv("CODEX_HOME", "relative-codex")
		writeToolFixtureFile(t, filepath.Join(home, ".codex", "skills", "codex-default", "SKILL.md"), "# default\n")
		writeToolFixtureFile(t, filepath.Join(home, ".claude", "skills", "claude-ok", "SKILL.md"), "# claude\n")
		stdout, stderr, err := termaRun{}.exec(t, "tools", "list", "--json")
		if err != nil {
			t.Fatalf("tools list --json: %v\nstderr: %s", err, stderr)
		}
		var parsed toolsListOutput
		if err := json.Unmarshal([]byte(stdout), &parsed); err != nil {
			t.Fatal(err)
		}
		m := findAgentTools(t, parsed.Agents, "muse")
		want := []agents.Skill{
			{Name: "claude-ok", Path: "~/.claude/skills/claude-ok"},
		}
		if !reflect.DeepEqual(m.Skills, want) {
			t.Fatalf("muse skills with relative CODEX_HOME = %+v, want %+v", m.Skills, want)
		}
	})
}

func TestToolsListPiNestedSkillsAndMCPDiscovery(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("pi is a macOS/Linux agent")
	}

	t.Run("default agent dir nested skills and mcp.json", func(t *testing.T) {
		home := sandboxToolsHome(t)
		writeToolFixtureFile(t, filepath.Join(home, ".pi", "agent", "skills", "team", "release", "SKILL.md"), "# release\n")
		writeToolFixtureFile(t, filepath.Join(home, ".pi", "agent", "mcp.json"), `{
  "mcpServers": {
    "pi-http": {"type": "http", "url": "https://pi.example.com/mcp"},
    "pi-stdio": {"command": "npx", "args": ["-y", "pi-mcp"]}
  }
}`)
		stdout, stderr, err := termaRun{}.exec(t, "tools", "list", "--json")
		if err != nil {
			t.Fatalf("tools list --json: %v\nstderr: %s", err, stderr)
		}
		var parsed toolsListOutput
		if err := json.Unmarshal([]byte(stdout), &parsed); err != nil {
			t.Fatal(err)
		}
		p := findAgentTools(t, parsed.Agents, "pi")
		wantSkills := []agents.Skill{
			{Name: "release", Path: "~/.pi/agent/skills/team/release"},
		}
		if !reflect.DeepEqual(p.Skills, wantSkills) {
			t.Fatalf("pi skills = %+v, want %+v", p.Skills, wantSkills)
		}
		want := []agents.MCPServer{
			{Name: "pi-http", Transport: agents.TransportHTTP, Source: "~/.pi/agent/mcp.json", Writable: true},
			{Name: "pi-stdio", Transport: agents.TransportStdio, Source: "~/.pi/agent/mcp.json", Writable: true},
		}
		if !reflect.DeepEqual(p.MCPServers, want) {
			t.Fatalf("pi mcp = %+v, want %+v", p.MCPServers, want)
		}
	})

	t.Run("PI_CODING_AGENT_DIR override", func(t *testing.T) {
		sandboxToolsHome(t)
		custom := filepath.Join(t.TempDir(), "custom-pi")
		t.Setenv("PI_CODING_AGENT_DIR", custom)
		writeToolFixtureFile(t, filepath.Join(custom, "skills", "pi-skill", "SKILL.md"), "# pi\n")
		writeToolFixtureFile(t, filepath.Join(custom, "mcp.json"), `{
  "mcpServers": {
    "custom-pi-mcp": {"type": "sse", "url": "https://pi.example.com/sse"}
  }
}`)
		stdout, stderr, err := termaRun{}.exec(t, "tools", "list", "--json")
		if err != nil {
			t.Fatalf("tools list --json: %v\nstderr: %s", err, stderr)
		}
		var parsed toolsListOutput
		if err := json.Unmarshal([]byte(stdout), &parsed); err != nil {
			t.Fatal(err)
		}
		p := findAgentTools(t, parsed.Agents, "pi")
		if !p.SkillsWritable || !p.MCPWritable || len(p.Skills) != 1 || p.Skills[0].Name != "pi-skill" {
			t.Errorf("pi skills with override = %+v", p)
		}
		wantMCP := []agents.MCPServer{{Name: "custom-pi-mcp", Transport: agents.TransportSSE, Source: filepath.Join(custom, "mcp.json"), Writable: true}}
		if !reflect.DeepEqual(p.MCPServers, wantMCP) {
			t.Errorf("pi mcp with override = %+v, want %+v", p.MCPServers, wantMCP)
		}
	})
}

func TestToolsListOpenCodePermissiveMCPNamesAndMalformedStatus(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("opencode is a macOS/Linux agent")
	}

	t.Run("allows spaces and scoped MCP server names", func(t *testing.T) {
		home := sandboxToolsHome(t)
		writeToolFixtureFile(t, filepath.Join(home, ".config", "opencode", "opencode.json"), `{
  "mcp": {
    "plain": {"type": "remote", "url": "https://plain.example.com/mcp"},
    "has space": {"type": "local", "command": ["npx", "pkg"]},
    "@scope/srv": {"type": "remote", "url": "https://scoped.example.com/mcp"}
  }
}`)
		stdout, stderr, err := termaRun{}.exec(t, "tools", "list", "--json")
		if err != nil {
			t.Fatalf("tools list --json: %v\nstderr: %s", err, stderr)
		}
		var parsed toolsListOutput
		if err := json.Unmarshal([]byte(stdout), &parsed); err != nil {
			t.Fatal(err)
		}
		oc := findAgentTools(t, parsed.Agents, "opencode")
		want := []agents.MCPServer{
			{Name: "@scope/srv", Transport: agents.TransportHTTP, Source: "~/.config/opencode/opencode.json", Writable: true},
			{Name: "has space", Transport: agents.TransportStdio, Source: "~/.config/opencode/opencode.json", Writable: true},
			{Name: "plain", Transport: agents.TransportHTTP, Source: "~/.config/opencode/opencode.json", Writable: true},
		}
		if oc.ConfigStatus != agents.ConfigStatusOK || !reflect.DeepEqual(oc.MCPServers, want) {
			t.Fatalf("opencode = (%+v, %q), want (%+v, ok)", oc.MCPServers, oc.ConfigStatus, want)
		}
	})

	t.Run("cut-off opencode.json reports malformed config_status", func(t *testing.T) {
		home := sandboxToolsHome(t)
		writeToolFixtureFile(t, filepath.Join(home, ".config", "opencode", "opencode.json"), `{"mcp": {"docs": {"type": "remote"`)
		stdout, stderr, err := termaRun{}.exec(t, "tools", "list", "--json")
		if err != nil {
			t.Fatalf("tools list --json: %v\nstderr: %s", err, stderr)
		}
		var parsed toolsListOutput
		if err := json.Unmarshal([]byte(stdout), &parsed); err != nil {
			t.Fatal(err)
		}
		oc := findAgentTools(t, parsed.Agents, "opencode")
		if oc.ConfigStatus != agents.ConfigStatusMalformed || len(oc.MCPServers) != 0 {
			t.Fatalf("opencode on cut-off json = (%+v, %q), want (empty, malformed)", oc.MCPServers, oc.ConfigStatus)
		}
		human, _, err := termaRun{}.exec(t, "tools", "list")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(human, "Config: malformed") {
			t.Errorf("human output missing Config: malformed warning:\n%s", human)
		}
	})
}

func TestToolsListOMPRelativeConfigDirResolvesUnderHomeNotCWD(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("omp is a macOS/Linux agent")
	}
	home := sandboxToolsHome(t)
	cwd := t.TempDir()
	t.Chdir(cwd)
	t.Setenv("PI_CONFIG_DIR", "custom-omp")

	cwdDecoySkill := filepath.Join(cwd, "custom-omp", "agent", "skills", "cwd-decoy")
	writeToolFixtureFile(t, filepath.Join(cwdDecoySkill, "SKILL.md"), "# cwd decoy\n")
	writeToolFixtureFile(t, filepath.Join(cwd, "custom-omp", "agent", "mcp.json"), `{
  "mcpServers": {"cwd-mcp": {"command": "decoy"}}
}`)

	homeAgentDir := filepath.Join(home, "custom-omp", "agent")
	writeToolFixtureFile(t, filepath.Join(homeAgentDir, "skills", "omp-home-skill", "SKILL.md"), "# home\n")
	writeToolFixtureFile(t, filepath.Join(homeAgentDir, "mcp.json"), `{
  "mcpServers": {"omp-home-mcp": {"type": "http", "url": "https://omp.example.com/mcp"}}
}`)

	stdout, stderr, err := termaRun{}.exec(t, "tools", "list", "--json")
	if err != nil {
		t.Fatalf("tools list --json: %v\nstderr: %s", err, stderr)
	}
	var parsed toolsListOutput
	if err := json.Unmarshal([]byte(stdout), &parsed); err != nil {
		t.Fatal(err)
	}
	o := findAgentTools(t, parsed.Agents, "omp")
	if !o.SkillsWritable || !o.MCPWritable {
		t.Errorf("omp writable = (%v, %v), want (true, true)", o.SkillsWritable, o.MCPWritable)
	}
	wantSkills := []agents.Skill{
		{Name: "omp-home-skill", Path: "~/custom-omp/agent/skills/omp-home-skill"},
	}
	if !reflect.DeepEqual(o.Skills, wantSkills) {
		t.Errorf("omp skills = %+v, want %+v", o.Skills, wantSkills)
	}
	wantMCP := []agents.MCPServer{
		{Name: "omp-home-mcp", Transport: agents.TransportHTTP, Source: "~/custom-omp/agent/mcp.json", Writable: true},
	}
	if !reflect.DeepEqual(o.MCPServers, wantMCP) {
		t.Errorf("omp mcp = %+v, want %+v", o.MCPServers, wantMCP)
	}
}

func TestToolsListRejectsUNCEnvOverridesOffline(t *testing.T) {
	sandboxToolsHome(t)
	t.Setenv("CODEX_HOME", `\\server\share\codex`)
	t.Setenv("XDG_CONFIG_HOME", `//server/share/xdg`)

	stdout, stderr, err := termaRun{}.exec(t, "tools", "list", "--json")
	if err != nil {
		t.Fatalf("tools list --json: %v\nstderr: %s", err, stderr)
	}
	var parsed toolsListOutput
	if err := json.Unmarshal([]byte(stdout), &parsed); err != nil {
		t.Fatal(err)
	}
	codexTools := findAgentTools(t, parsed.Agents, "codex")
	if codexTools.SkillsWritable || codexTools.MCPWritable || codexTools.SkillsReadOnlyKind != agents.ReadOnlyKindNetworkPath || codexTools.MCPReadOnlyKind != agents.ReadOnlyKindNetworkPath {
		t.Errorf("codex with UNC CODEX_HOME = %+v, want network_path non-writable", codexTools)
	}
	if runtime.GOOS != "windows" {
		oc := findAgentTools(t, parsed.Agents, "opencode")
		if oc.SkillsWritable || oc.MCPWritable || oc.SkillsReadOnlyKind != agents.ReadOnlyKindNetworkPath {
			t.Errorf("opencode with UNC XDG_CONFIG_HOME = %+v, want network_path non-writable", oc)
		}
		m := findAgentTools(t, parsed.Agents, "muse")
		if m.SkillsWritable || m.MCPWritable || m.SkillsReadOnlyKind != agents.ReadOnlyKindNetworkPath {
			t.Errorf("muse with UNC XDG_CONFIG_HOME = %+v, want network_path non-writable", m)
		}
	}
}

func TestToolsListClaudeConfigDirOverride(t *testing.T) {
	home := sandboxToolsHome(t)
	custom := filepath.Join(home, "custom-claude")
	t.Setenv("CLAUDE_CONFIG_DIR", custom)

	writeToolFixtureFile(t, filepath.Join(custom, "skills", "custom-skill", "SKILL.md"), "# custom\n")
	writeToolFixtureFile(t, filepath.Join(custom, ".claude.json"), `{
  "mcpServers": {
    "custom-mcp": {"type": "http", "url": "https://example.com/mcp"}
  }
}`)

	stdout, stderr, err := termaRun{}.exec(t, "tools", "list", "--json")
	if err != nil {
		t.Fatalf("tools list --json: %v\nstderr: %s", err, stderr)
	}
	var parsed toolsListOutput
	if err := json.Unmarshal([]byte(stdout), &parsed); err != nil {
		t.Fatal(err)
	}
	c := findAgentTools(t, parsed.Agents, "claude")
	if len(c.Skills) != 1 || c.Skills[0].Name != "custom-skill" {
		t.Errorf("claude skills with CLAUDE_CONFIG_DIR = %+v", c.Skills)
	}
	if len(c.MCPServers) != 1 || c.MCPServers[0].Name != "custom-mcp" || c.MCPServers[0].Transport != "http" || !c.MCPServers[0].Writable {
		t.Errorf("claude mcp with CLAUDE_CONFIG_DIR = %+v", c.MCPServers)
	}
}

func TestToolsListHandlesCorruptConfigsGracefully(t *testing.T) {
	home := sandboxToolsHome(t)
	writeToolFixtureFile(t, filepath.Join(home, ".claude.json"), `{corrupt json`)
	writeToolFixtureFile(t, filepath.Join(home, ".codex", "config.toml"), `[mcp_servers.broken`)
	writeToolFixtureFile(t, filepath.Join(home, ".config", "opencode", "opencode.json"), `not json`)

	stdout, stderr, err := termaRun{}.exec(t, "tools", "list", "--json")
	if err != nil {
		t.Fatalf("tools list --json failed on corrupt configs: %v\nstderr: %s", err, stderr)
	}
	var parsed toolsListOutput
	if err := json.Unmarshal([]byte(stdout), &parsed); err != nil {
		t.Fatalf("invalid json output: %v\n%s", err, stdout)
	}
	c := findAgentTools(t, parsed.Agents, "claude")
	if len(c.MCPServers) != 0 || c.ConfigStatus != agents.ConfigStatusMalformed {
		t.Errorf("claude on corrupt file = (%+v, %q), want (empty, malformed)", c.MCPServers, c.ConfigStatus)
	}
	x := findAgentTools(t, parsed.Agents, "codex")
	if len(x.MCPServers) != 0 || x.ConfigStatus != agents.ConfigStatusMalformed {
		t.Errorf("codex on corrupt file = (%+v, %q), want (empty, malformed)", x.MCPServers, x.ConfigStatus)
	}
}

func TestToolsListHumanOutputFormat(t *testing.T) {
	home := sandboxToolsHome(t)
	writeToolFixtureFile(t, filepath.Join(home, ".claude", "skills", "pdf-tools", "SKILL.md"), "# pdf\n")
	writeToolFixtureFile(t, filepath.Join(home, ".claude.json"), `{
  "mcpServers": {
    "linear": {"type": "http", "url": "https://mcp.linear.app/mcp"}
  }
}`)

	stdout, stderr, err := termaRun{}.exec(t, "tools", "list")
	if err != nil {
		t.Fatalf("tools list: %v\nstderr: %s", err, stderr)
	}
	if stderr != "" {
		t.Errorf("unexpected stderr: %q", stderr)
	}
	for _, want := range []string{
		"claude (writable)",
		"Skills (1):",
		"pdf-tools",
		"MCP servers (1):",
		"linear (http)  " + filepath.Join("~", ".claude.json"),
		"codex (writable)",
		"Skills: none",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("human output missing %q:\n%s", want, stdout)
		}
	}
}

func TestToolsListRejectsUnsupportedOutputFormat(t *testing.T) {
	sandboxToolsHome(t)
	_, _, err := termaRun{}.exec(t, "tools", "list", "-o", "csv")
	if err == nil {
		t.Fatal("expected error for -o csv, got nil")
	}
}
