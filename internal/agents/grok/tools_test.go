package grok

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func writeGrokFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func setupGrokEnv(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, k := range []string{
		homeEnv,
		envClaudeSkillsEnabled,
		envClaudeMCPsEnabled,
		envCursorSkillsEnabled,
		envCursorMCPsEnabled,
	} {
		t.Setenv(k, "")
	}
	return home
}

func TestGrokDiscoverToolsSharedSkillsCompatMCPAndPrecedence(t *testing.T) {
	home := setupGrokEnv(t)

	writeGrokFixture(t, filepath.Join(home, ".grok", "skills", "grok-own", "SKILL.md"), "# own\n")
	writeGrokFixture(t, filepath.Join(home, ".grok", "skills", "team", "nested-deploy", "SKILL.md"), "# nested\n")
	writeGrokFixture(t, filepath.Join(home, ".grok", "skills", "shared-name", "SKILL.md"), "# grok wins\n")
	writeGrokFixture(t, filepath.Join(home, ".agents", "skills", "agents-skill", "SKILL.md"), "# agents\n")
	writeGrokFixture(t, filepath.Join(home, ".agents", "skills", "shared-name", "SKILL.md"), "# agents loses\n")
	writeGrokFixture(t, filepath.Join(home, ".claude", "skills", "claude-skill", "SKILL.md"), "# claude\n")
	writeGrokFixture(t, filepath.Join(home, ".cursor", "skills", "cursor-skill", "SKILL.md"), "# cursor\n")

	writeGrokFixture(t, filepath.Join(home, ".grok", "config.toml"), `
[mcp_servers.grok_mcp]
command = "grok-bin"

[mcp_servers.shared_mcp]
command = "grok-wins"
`)
	writeGrokFixture(t, filepath.Join(home, ".claude.json"), `{
  "mcpServers": {
    "shared_mcp": {"type": "http", "url": "https://claude.example.com/mcp"},
    "claude_mcp": {"type": "http", "url": "https://claude.example.com/mcp"}
  }
}`)
	writeGrokFixture(t, filepath.Join(home, ".cursor", "mcp.json"), `{
  "mcpServers": {
    "cursor_mcp": {"type": "sse", "url": "https://cursor.example.com/sse"}
  }
}`)

	got := (Agent{}).DiscoverTools()
	if !got.SkillsWritable || !got.MCPWritable || got.ConfigStatus != agents.ConfigStatusOK {
		t.Fatalf("grok status = %+v, want writable+ok", got)
	}

	wantSkills := []agents.Skill{
		{Name: "agents-skill", Path: filepath.Join("~", ".agents", "skills", "agents-skill")},
		{Name: "claude-skill", Path: filepath.Join("~", ".claude", "skills", "claude-skill")},
		{Name: "cursor-skill", Path: filepath.Join("~", ".cursor", "skills", "cursor-skill")},
		{Name: "grok-own", Path: filepath.Join("~", ".grok", "skills", "grok-own")},
		{Name: "nested-deploy", Path: filepath.Join("~", ".grok", "skills", "team", "nested-deploy")},
		{Name: "shared-name", Path: filepath.Join("~", ".grok", "skills", "shared-name")},
	}
	if !reflect.DeepEqual(got.Skills, wantSkills) {
		t.Fatalf("grok skills = %+v, want %+v", got.Skills, wantSkills)
	}

	wantMCP := []agents.MCPServer{
		{Name: "claude_mcp", Transport: agents.TransportHTTP, Source: filepath.Join("~", ".claude.json"), Writable: true},
		{Name: "cursor_mcp", Transport: agents.TransportSSE, Source: filepath.Join("~", ".cursor", "mcp.json"), Writable: true},
		{Name: "grok_mcp", Transport: agents.TransportStdio, Source: filepath.Join("~", ".grok", "config.toml"), Writable: true},
		{Name: "shared_mcp", Transport: agents.TransportStdio, Source: filepath.Join("~", ".grok", "config.toml"), Writable: true},
	}
	if !reflect.DeepEqual(got.MCPServers, wantMCP) {
		t.Fatalf("grok mcp = %+v, want %+v", got.MCPServers, wantMCP)
	}
}

func TestGrokDiscoverToolsHonorsCompatConfigAndEnvOverrides(t *testing.T) {
	home := setupGrokEnv(t)

	writeGrokFixture(t, filepath.Join(home, ".grok", "skills", "grok-own", "SKILL.md"), "# own\n")
	writeGrokFixture(t, filepath.Join(home, ".agents", "skills", "agents-skill", "SKILL.md"), "# agents\n")
	writeGrokFixture(t, filepath.Join(home, ".claude", "skills", "claude-skill", "SKILL.md"), "# claude\n")
	writeGrokFixture(t, filepath.Join(home, ".cursor", "skills", "cursor-skill", "SKILL.md"), "# cursor\n")
	writeGrokFixture(t, filepath.Join(home, ".claude.json"), `{"mcpServers":{"claude_mcp":{"type":"http","url":"https://c.example.com"}}}`)
	writeGrokFixture(t, filepath.Join(home, ".cursor", "mcp.json"), `{"mcpServers":{"cursor_mcp":{"command":"cursor-bin"}}}`)
	writeGrokFixture(t, filepath.Join(home, ".grok", "config.toml"), `
[compat.claude]
skills = false
mcps = false

[compat.cursor]
skills = false
mcps = false
`)

	t.Run("config disables claude and cursor compat", func(t *testing.T) {
		got := (Agent{}).DiscoverTools()
		wantSkills := []agents.Skill{
			{Name: "agents-skill", Path: filepath.Join("~", ".agents", "skills", "agents-skill")},
			{Name: "grok-own", Path: filepath.Join("~", ".grok", "skills", "grok-own")},
		}
		if !reflect.DeepEqual(got.Skills, wantSkills) {
			t.Fatalf("skills = %+v, want %+v", got.Skills, wantSkills)
		}
		if len(got.MCPServers) != 0 {
			t.Fatalf("mcp = %+v, want empty", got.MCPServers)
		}
	})

	t.Run("env vars re-enable compat over config", func(t *testing.T) {
		t.Setenv(envClaudeSkillsEnabled, "true")
		t.Setenv(envCursorMCPsEnabled, "1")
		got := (Agent{}).DiscoverTools()
		wantSkills := []agents.Skill{
			{Name: "agents-skill", Path: filepath.Join("~", ".agents", "skills", "agents-skill")},
			{Name: "claude-skill", Path: filepath.Join("~", ".claude", "skills", "claude-skill")},
			{Name: "grok-own", Path: filepath.Join("~", ".grok", "skills", "grok-own")},
		}
		if !reflect.DeepEqual(got.Skills, wantSkills) {
			t.Fatalf("skills = %+v, want %+v", got.Skills, wantSkills)
		}
		wantMCP := []agents.MCPServer{
			{Name: "cursor_mcp", Transport: agents.TransportStdio, Source: filepath.Join("~", ".cursor", "mcp.json"), Writable: true},
		}
		if !reflect.DeepEqual(got.MCPServers, wantMCP) {
			t.Fatalf("mcp = %+v, want %+v", got.MCPServers, wantMCP)
		}
	})

	t.Run("env vars disable compat over default", func(t *testing.T) {
		writeGrokFixture(t, filepath.Join(home, ".grok", "config.toml"), "")
		t.Setenv(envClaudeSkillsEnabled, "false")
		t.Setenv(envClaudeMCPsEnabled, "0")
		t.Setenv(envCursorSkillsEnabled, "0")
		t.Setenv(envCursorMCPsEnabled, "false")
		got := (Agent{}).DiscoverTools()
		wantSkills := []agents.Skill{
			{Name: "agents-skill", Path: filepath.Join("~", ".agents", "skills", "agents-skill")},
			{Name: "grok-own", Path: filepath.Join("~", ".grok", "skills", "grok-own")},
		}
		if !reflect.DeepEqual(got.Skills, wantSkills) {
			t.Fatalf("skills = %+v, want %+v", got.Skills, wantSkills)
		}
		if len(got.MCPServers) != 0 {
			t.Fatalf("mcp = %+v, want empty", got.MCPServers)
		}
	})
}
