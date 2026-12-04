//go:build windows

package tooldiscovery

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func TestWindowsReadOnlyMCPConfigFileReportsNotWritable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	agentDir := filepath.Join(home, ".codex")
	skillsDir := filepath.Join(agentDir, "skills")
	writeFile(t, filepath.Join(skillsDir, "local-skill", "SKILL.md"), "# local\n")
	cfgPath := filepath.Join(agentDir, "config.toml")
	writeFile(t, cfgPath, "[mcp_servers.sentry]\nurl = \"https://mcp.sentry.dev/mcp\"\n")

	if err := os.Chmod(cfgPath, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(cfgPath, 0o600) })

	if ok, kind, _ := CheckFileWritable(cfgPath); ok || kind != agents.ReadOnlyKindPermission {
		t.Fatalf("CheckFileWritable(0444) = (%v, %q), want (false, permission)", ok, kind)
	}

	res := Inspect(Spec{
		Agent:      "codex",
		ConfigDir:  agentDir,
		SkillsDirs: []string{skillsDir},
		MCPSources: []MCPSource{{Path: cfgPath, Format: MCPFormatTOML}},
	})
	if !res.SkillsWritable {
		t.Errorf("SkillsWritable = false (%q), want true", res.SkillsReadOnlyReason)
	}
	if res.MCPWritable || res.MCPReadOnlyKind != agents.ReadOnlyKindPermission {
		t.Errorf("MCP writability = (%v, %q), want (false, permission)", res.MCPWritable, res.MCPReadOnlyKind)
	}
	if res.ConfigStatus != agents.ConfigStatusOK {
		t.Errorf("ConfigStatus = %q, want ok", res.ConfigStatus)
	}
	if len(res.MCPServers) != 1 || res.MCPServers[0].Name != "sentry" || res.MCPServers[0].Writable {
		t.Errorf("MCPServers = %+v, want 1 non-writable sentry server", res.MCPServers)
	}

	if err := os.Chmod(cfgPath, 0o600); err != nil {
		t.Fatal(err)
	}
	resWritable := Inspect(Spec{
		Agent:      "codex",
		ConfigDir:  agentDir,
		SkillsDirs: []string{skillsDir},
		MCPSources: []MCPSource{{Path: cfgPath, Format: MCPFormatTOML}},
	})
	if !resWritable.MCPWritable || len(resWritable.MCPServers) != 1 || !resWritable.MCPServers[0].Writable {
		t.Errorf("after chmod 0600 Inspect = %+v, want writable MCP and server", resWritable)
	}
}
