//go:build unix

package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func TestToolsListContractReplayReadOnlyAgent(t *testing.T) {
	unprivilegedOnly(t)
	home := sandboxToolsHome(t)
	contract := loadToolsContract(t)

	skillsDir := filepath.Join(home, ".claude", "skills")
	writeToolFixtureFile(t, filepath.Join(skillsDir, "pdf-tools", "SKILL.md"), "# pdf\n")
	writeToolFixtureFile(t, filepath.Join(home, ".claude.json"), `{
  "mcpServers": {
    "linear": {"type": "http", "url": "https://mcp.linear.app/mcp"}
  }
}`)
	if err := os.Chmod(skillsDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(skillsDir, 0o755) })

	var tc cliToolsContractCase
	for _, c := range contract.Cases {
		if c.Name == "read_only_agent" {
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
}

func TestToolsListReadOnlySymlinkAndBrokenSymlink(t *testing.T) {
	unprivilegedOnly(t)
	home := sandboxToolsHome(t)

	storeDir := filepath.Join(home, "nix", "store", "abc-home-manager-skills")
	writeToolFixtureFile(t, filepath.Join(storeDir, "hm-skill", "SKILL.md"), "# hm\n")
	if err := os.Chmod(storeDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(storeDir, 0o755) })

	claudeSkills := filepath.Join(home, ".claude", "skills")
	if err := os.MkdirAll(filepath.Dir(claudeSkills), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(storeDir, claudeSkills); err != nil {
		t.Fatal(err)
	}

	codexSkills := filepath.Join(home, ".codex", "skills")
	if err := os.MkdirAll(filepath.Dir(codexSkills), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "missing-codex-skills"), codexSkills); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, err := termaRun{}.exec(t, "tools", "list", "--json")
	if err != nil {
		t.Fatalf("tools list --json: %v\nstderr: %s", err, stderr)
	}
	var parsed toolsListOutput
	if err := json.Unmarshal([]byte(stdout), &parsed); err != nil {
		t.Fatal(err)
	}

	c := findAgentTools(t, parsed.Agents, "claude")
	if c.SkillsWritable || c.SkillsReadOnlyKind != agents.ReadOnlyKindPermission {
		t.Errorf("claude skills writability = (%v, %q), want (false, permission)", c.SkillsWritable, c.SkillsReadOnlyKind)
	}
	if !c.MCPWritable {
		t.Errorf("claude mcp_writable = false (%q), want true", c.MCPReadOnlyReason)
	}
	if len(c.Skills) != 1 || c.Skills[0].Name != "hm-skill" {
		t.Errorf("claude skills = %+v, want [hm-skill]", c.Skills)
	}

	x := findAgentTools(t, parsed.Agents, "codex")
	if x.SkillsWritable || x.SkillsReadOnlyKind != agents.ReadOnlyKindBrokenSymlink {
		t.Errorf("codex skills writability = (%v, %q), want (false, broken_symlink)", x.SkillsWritable, x.SkillsReadOnlyKind)
	}
	if !strings.Contains(x.SkillsReadOnlyReason, "broken symlink") {
		t.Errorf("codex skills_read_only_reason = %q, want mention of broken symlink", x.SkillsReadOnlyReason)
	}
	if len(x.Skills) != 0 {
		t.Errorf("codex skills = %+v, want empty", x.Skills)
	}

	human, _, err := termaRun{}.exec(t, "tools", "list")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(human, "claude (skills read-only:") {
		t.Errorf("human output did not indicate skills read-only claude:\n%s", human)
	}
}

func TestToolsListSplitWritabilityReadOnlyMCPWithWritableSkills(t *testing.T) {
	unprivilegedOnly(t)
	home := sandboxToolsHome(t)

	writeToolFixtureFile(t, filepath.Join(home, ".codex", "skills", "local-skill", "SKILL.md"), "# local\n")
	cfgPath := filepath.Join(home, ".codex", "config.toml")
	writeToolFixtureFile(t, cfgPath, "[mcp_servers.sentry]\nurl = \"https://mcp.sentry.dev/mcp\"\n")
	if err := os.Chmod(cfgPath, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(cfgPath, 0o600) })

	stdout, stderr, err := termaRun{}.exec(t, "tools", "list", "--json")
	if err != nil {
		t.Fatalf("tools list --json: %v\nstderr: %s", err, stderr)
	}
	var parsed toolsListOutput
	if err := json.Unmarshal([]byte(stdout), &parsed); err != nil {
		t.Fatal(err)
	}
	x := findAgentTools(t, parsed.Agents, "codex")
	if !x.SkillsWritable {
		t.Errorf("codex skills_writable = false (%q), want true", x.SkillsReadOnlyReason)
	}
	if x.MCPWritable || x.MCPReadOnlyKind != agents.ReadOnlyKindPermission {
		t.Errorf("codex mcp writability = (%v, %q), want (false, permission)", x.MCPWritable, x.MCPReadOnlyKind)
	}
	if len(x.MCPServers) != 1 || x.MCPServers[0].Name != "sentry" || x.MCPServers[0].Writable || x.MCPServers[0].Source != "~/.codex/config.toml" {
		t.Errorf("codex mcp = %+v, want non-writable sentry from ~/.codex/config.toml", x.MCPServers)
	}

	human, _, err := termaRun{}.exec(t, "tools", "list")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(human, "codex (mcp read-only:") || !strings.Contains(human, "[read-only]") {
		t.Errorf("human output did not indicate mcp read-only codex:\n%s", human)
	}
}

func TestToolsListFollowsExternalDotfilesSymlinks(t *testing.T) {
	home := sandboxToolsHome(t)
	outside := t.TempDir()

	writeToolFixtureFile(t, filepath.Join(outside, "dotfiles", "skills", "foo", "SKILL.md"), "# foo\n")
	claudeSkills := filepath.Join(home, ".claude", "skills")
	if err := os.MkdirAll(claudeSkills, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "dotfiles", "skills", "foo"), filepath.Join(claudeSkills, "foo")); err != nil {
		t.Fatal(err)
	}

	writeToolFixtureFile(t, filepath.Join(outside, "dotfiles", "codex-skills", "review", "SKILL.md"), "# review\n")
	writeToolFixtureFile(t, filepath.Join(outside, "dotfiles", "codex.toml"), "[mcp_servers.sentry]\nurl = \"https://mcp.sentry.dev/mcp\"\n")
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "dotfiles", "codex-skills"), filepath.Join(home, ".codex", "skills")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "dotfiles", "codex.toml"), filepath.Join(home, ".codex", "config.toml")); err != nil {
		t.Fatal(err)
	}

	writeToolFixtureFile(t, filepath.Join(outside, "xdg", "opencode", "skills", "ext-oc", "SKILL.md"), "# oc\n")
	writeToolFixtureFile(t, filepath.Join(outside, "xdg", "opencode", "opencode.json"), `{"mcp":{"ext-mcp":{"type":"remote","url":"https://ext.example.com/mcp"}}}`)
	if err := os.Symlink(filepath.Join(outside, "xdg"), filepath.Join(home, ".config")); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, err := termaRun{}.exec(t, "tools", "list", "--json")
	if err != nil {
		t.Fatalf("tools list --json: %v\nstderr: %s", err, stderr)
	}
	var parsed toolsListOutput
	if err := json.Unmarshal([]byte(stdout), &parsed); err != nil {
		t.Fatal(err)
	}

	c := findAgentTools(t, parsed.Agents, "claude")
	if !c.SkillsWritable || len(c.Skills) != 1 || c.Skills[0].Name != "foo" {
		t.Errorf("claude with external skill symlink = %+v, want writable + foo", c)
	}

	x := findAgentTools(t, parsed.Agents, "codex")
	if !x.SkillsWritable || !x.MCPWritable || len(x.Skills) != 1 || x.Skills[0].Name != "review" || len(x.MCPServers) != 1 || x.MCPServers[0].Name != "sentry" {
		t.Errorf("codex with external symlinks = %+v, want writable + review + sentry", x)
	}

	oc := findAgentTools(t, parsed.Agents, "opencode")
	if !oc.SkillsWritable || !oc.MCPWritable || len(oc.MCPServers) != 1 || oc.MCPServers[0].Name != "ext-mcp" {
		t.Errorf("opencode with symlinked ~/.config = %+v, want writable + ext-mcp", oc)
	}

	srvReal := filepath.Join(outside, "srv-real")
	writeToolFixtureFile(t, filepath.Join(srvReal, "claude", "skills", "srv-skill", "SKILL.md"), "# srv\n")
	writeToolFixtureFile(t, filepath.Join(srvReal, "claude", ".claude.json"), `{"mcpServers":{"srv-mcp":{"command":"bin"}}}`)
	srvLink := filepath.Join(outside, "srv-link")
	if err := os.Symlink(srvReal, srvLink); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(srvLink, "claude"))

	stdout2, stderr2, err := termaRun{}.exec(t, "tools", "list", "--json")
	if err != nil {
		t.Fatalf("tools list --json with symlinked CLAUDE_CONFIG_DIR: %v\nstderr: %s", err, stderr2)
	}
	var parsed2 toolsListOutput
	if err := json.Unmarshal([]byte(stdout2), &parsed2); err != nil {
		t.Fatal(err)
	}
	c2 := findAgentTools(t, parsed2.Agents, "claude")
	if !c2.SkillsWritable || !c2.MCPWritable || len(c2.Skills) != 1 || c2.Skills[0].Name != "srv-skill" || len(c2.MCPServers) != 1 || c2.MCPServers[0].Name != "srv-mcp" {
		t.Errorf("claude with symlinked CLAUDE_CONFIG_DIR ancestor = %+v, want writable + srv-skill + srv-mcp", c2)
	}
}
