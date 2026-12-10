package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestToolsInstallMCPContractReplayAndDiscovery(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("contract fixture uses POSIX tilde paths")
	}
	home := sandboxToolsHome(t)
	t.Setenv("TERMA_ENV", "dev")
	t.Setenv("TERMA_MCP_URL", "")
	writeToolFixtureFile(t, filepath.Join(home, ".claude.json"), "{\n  \"numStartups\": 3\n}\n")

	contract := loadToolsContract(t)
	if len(contract.InstallMCPCases) == 0 {
		t.Fatal("expected at least one installMCPCases entry in tools contract fixture")
	}
	tc := contract.InstallMCPCases[0]

	stdout, stderr, err := termaRun{}.exec(t, tc.Args...)
	if err != nil {
		t.Fatalf("exec %v: %v\nstderr: %s", tc.Args, err, stderr)
	}
	if stderr != "" {
		t.Errorf("unexpected stderr: %q", stderr)
	}
	assertJSONMatchesFixture(t, stdout, tc.Output)

	claudeConfig, err := os.ReadFile(filepath.Join(home, ".claude.json"))
	if err != nil {
		t.Fatal(err)
	}
	wantClaude := "{\n  \"numStartups\": 3,\n  \"mcpServers\": {\n    \"terma\": {\n      \"type\": \"http\",\n      \"url\": \"https://mcp-dev.terma.ai/mcp\"\n    }\n  }\n}\n"
	if string(claudeConfig) != wantClaude {
		t.Fatalf("claude config = %q, want %q", claudeConfig, wantClaude)
	}
	codexConfig, err := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "[mcp_servers.terma]\nurl = \"https://mcp-dev.terma.ai/mcp\"\n"; string(codexConfig) != want {
		t.Fatalf("codex config = %q, want %q", codexConfig, want)
	}

	listStdout, listStderr, err := termaRun{}.exec(t, "tools", "list", "--json")
	if err != nil {
		t.Fatalf("tools list --json after install: %v\nstderr: %s", err, listStderr)
	}
	var listed toolsListOutput
	if err := json.Unmarshal([]byte(listStdout), &listed); err != nil {
		t.Fatal(err)
	}
	for _, agentName := range []string{"claude", "codex"} {
		a := findAgentTools(t, listed.Agents, agentName)
		if len(a.MCPServers) != 1 || a.MCPServers[0].Name != "terma" || a.MCPServers[0].Transport != "http" {
			t.Fatalf("%s MCP servers = %+v, want the terma http server", agentName, a.MCPServers)
		}
	}

	again, _, err := termaRun{}.exec(t, tc.Args...)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(again, `"status": "already_installed"`) != 2 {
		t.Fatalf("second run = %s, want both agents already_installed", again)
	}
}

func TestToolsInstallMCPEveryListedAgentTakesTheServer(t *testing.T) {
	sandboxToolsHome(t)
	t.Setenv("TERMA_ENV", "dev")
	t.Setenv("TERMA_MCP_URL", "")

	listStdout, _, err := termaRun{}.exec(t, "tools", "list", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var listed toolsListOutput
	if err := json.Unmarshal([]byte(listStdout), &listed); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, a := range testApp.agents.DiscoverTools() {
		if a.MCPInstall != nil {
			names = append(names, a.Name)
		}
	}
	if len(names) < 8 {
		t.Fatalf("agents with an MCP install target = %v, want at least eight", names)
	}
	if _, stderr, err := (termaRun{}).exec(t, "tools", "install", "mcp", "--agent", strings.Join(names, ",")); err != nil {
		t.Fatalf("install for %v: %v\nstderr: %s", names, err, stderr)
	}
	listStdout, _, err = termaRun{}.exec(t, "tools", "list", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(listStdout), &listed); err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		a := findAgentTools(t, listed.Agents, name)
		found := false
		for _, m := range a.MCPServers {
			found = found || (m.Name == "terma" && m.Transport == "http")
		}
		if !found {
			t.Errorf("%s does not list the terma http server after install: %+v", name, a.MCPServers)
		}
	}
}

func TestToolsInstallMCPErrorsAndHumanOutput(t *testing.T) {
	home := sandboxToolsHome(t)
	t.Setenv("TERMA_ENV", "dev")
	t.Setenv("TERMA_MCP_URL", "")

	_, _, err := termaRun{}.exec(t, "tools", "install", "mcp")
	if err == nil || !strings.Contains(err.Error(), "--agent") {
		t.Fatalf("expected missing --agent error, got %v", err)
	}
	_, _, err = termaRun{}.exec(t, "tools", "install", "mcp", "--agent", "unknown-agent")
	if err == nil || !strings.Contains(err.Error(), "unsupported agent") {
		t.Fatalf("expected unsupported agent error, got %v", err)
	}
	_, _, err = termaRun{}.exec(t, "tools", "install", "mcp", "--agent", "codex", "--output", "yaml")
	if err == nil || !strings.Contains(err.Error(), "table and json") {
		t.Fatalf("expected unsupported format error, got %v", err)
	}

	writeToolFixtureFile(t, filepath.Join(home, ".claude.json"), `{"mcpServers":{"terma":{"type":"http","url":"https://elsewhere.example.test/mcp"}}}`)
	_, _, err = termaRun{}.exec(t, "tools", "install", "mcp", "--agent", "codex,claude")
	if err == nil || !strings.Contains(err.Error(), "different MCP server") {
		t.Fatalf("expected a refusal to replace a different server, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(home, ".codex", "config.toml")); statErr == nil {
		t.Fatal("codex was written although claude was refused")
	}

	t.Setenv("TERMA_MCP_URL", "http://mcp.example.test/mcp")
	_, _, err = termaRun{}.exec(t, "tools", "install", "mcp", "--agent", "codex")
	if err == nil || !strings.Contains(err.Error(), "mcp URL") {
		t.Fatalf("expected a refusal of a cleartext MCP URL, got %v", err)
	}
	t.Setenv("TERMA_MCP_URL", "")

	stdout, stderr, err := termaRun{}.exec(t, "tools", "install", "mcp", "--agent", "codex")
	if err != nil {
		t.Fatalf("human install failed: %v\nstderr: %s", err, stderr)
	}
	for _, want := range []string{"https://mcp-dev.terma.ai/mcp", "codex", "added", "sign in: codex mcp login terma"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("human output missing %q:\n%s", want, stdout)
		}
	}
}
