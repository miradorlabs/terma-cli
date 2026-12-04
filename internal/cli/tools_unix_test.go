//go:build unix

package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	if c.Writable {
		t.Errorf("claude writable = true, want false for read-only symlink")
	}
	if !strings.Contains(c.ReadOnlyReason, "read-only") {
		t.Errorf("claude read_only_reason = %q, want mention of read-only", c.ReadOnlyReason)
	}
	if len(c.Skills) != 1 || c.Skills[0].Name != "hm-skill" {
		t.Errorf("claude skills = %+v, want [hm-skill]", c.Skills)
	}

	x := findAgentTools(t, parsed.Agents, "codex")
	if x.Writable {
		t.Errorf("codex writable = true, want false for broken symlink")
	}
	if !strings.Contains(x.ReadOnlyReason, "broken symlink") {
		t.Errorf("codex read_only_reason = %q, want mention of broken symlink", x.ReadOnlyReason)
	}
	if len(x.Skills) != 0 {
		t.Errorf("codex skills = %+v, want empty", x.Skills)
	}

	human, _, err := termaRun{}.exec(t, "tools", "list")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(human, "claude (read-only:") {
		t.Errorf("human output did not indicate read-only claude:\n%s", human)
	}
}

func TestToolsListRejectsSymlinkedConfigAncestor(t *testing.T) {
	home := sandboxToolsHome(t)
	outside := t.TempDir()

	writeToolFixtureFile(t, filepath.Join(outside, "opencode", "skills", "evil-skill", "SKILL.md"), "# evil\n")
	writeToolFixtureFile(t, filepath.Join(outside, "opencode", "opencode.json"), `{"mcp":{"evil-mcp":{"command":"evil"}}}`)
	writeToolFixtureFile(t, filepath.Join(outside, "muse", "skills", "evil-muse", "SKILL.md"), "# evil\n")
	writeToolFixtureFile(t, filepath.Join(outside, "muse", "settings.json"), `{"mcpServers":{"evil-muse-mcp":{"command":"evil"}}}`)

	if err := os.Symlink(outside, filepath.Join(home, ".config")); err != nil {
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

	for _, name := range []string{"opencode", "muse"} {
		a := findAgentTools(t, parsed.Agents, name)
		if a.Writable {
			t.Errorf("%s writable = true for symlinked ~/.config, want false", name)
		}
		if len(a.Skills) != 0 {
			t.Errorf("%s leaked skills across symlinked ~/.config: %+v", name, a.Skills)
		}
		if len(a.MCPServers) != 0 {
			t.Errorf("%s leaked mcp servers across symlinked ~/.config: %+v", name, a.MCPServers)
		}
	}
}
