//go:build unix

package tooldiscovery

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func skipIfRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
}

func TestExternalSymlinksFollowedForSkillsConfigsAndAncestors(t *testing.T) {
	home := t.TempDir()
	external := t.TempDir()
	t.Setenv("HOME", home)

	dotfilesSkill := filepath.Join(external, "dotfiles", "skills", "foo")
	writeFile(t, filepath.Join(dotfilesSkill, "SKILL.md"), "# foo\n")
	claudeSkills := filepath.Join(home, ".claude", "skills")
	if err := os.MkdirAll(claudeSkills, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dotfilesSkill, filepath.Join(claudeSkills, "foo")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "does-not-exist"), filepath.Join(claudeSkills, "broken-link")); err != nil {
		t.Fatal(err)
	}
	loopA := filepath.Join(claudeSkills, "loop-a")
	loopB := filepath.Join(claudeSkills, "loop-b")
	if err := os.Symlink(loopB, loopA); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(loopA, loopB); err != nil {
		t.Fatal(err)
	}

	gotSkills := DiscoverSkills([]string{claudeSkills}, false)
	wantSkills := []agents.Skill{
		{Name: "foo", Path: "~/.claude/skills/foo"},
	}
	if !reflect.DeepEqual(gotSkills, wantSkills) {
		t.Fatalf("DiscoverSkills(external skill link) = %+v, want %+v", gotSkills, wantSkills)
	}

	codexSkillsTarget := filepath.Join(external, "dotfiles", "codex-skills")
	writeFile(t, filepath.Join(codexSkillsTarget, "ext-skill", "SKILL.md"), "# ext\n")
	codexConfigTarget := filepath.Join(external, "dotfiles", "codex.toml")
	writeFile(t, codexConfigTarget, "[mcp_servers.ext_mcp]\nurl = \"https://ext.example.com/mcp\"\n")

	codexDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(codexSkillsTarget, filepath.Join(codexDir, "skills")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(codexConfigTarget, filepath.Join(codexDir, "config.toml")); err != nil {
		t.Fatal(err)
	}

	codexRes := Inspect(Spec{
		Agent:      "codex",
		ConfigDir:  codexDir,
		SkillsDirs: []string{filepath.Join(codexDir, "skills")},
		MCPSources: []MCPSource{{Path: filepath.Join(codexDir, "config.toml"), Format: MCPFormatTOML}},
	})
	if !codexRes.SkillsWritable || !codexRes.MCPWritable || codexRes.ConfigStatus != agents.ConfigStatusOK {
		t.Fatalf("Inspect(external codex symlinks) = %+v, want writable+ok", codexRes)
	}
	if len(codexRes.Skills) != 1 || codexRes.Skills[0].Name != "ext-skill" || codexRes.Skills[0].Path != "~/.codex/skills/ext-skill" {
		t.Errorf("codexRes.Skills = %+v, want ext-skill", codexRes.Skills)
	}
	wantCodexMCP := []agents.MCPServer{{Name: "ext_mcp", Transport: agents.TransportHTTP, Source: "~/.codex/config.toml", Writable: true}}
	if !reflect.DeepEqual(codexRes.MCPServers, wantCodexMCP) {
		t.Errorf("codexRes.MCPServers = %+v, want %+v", codexRes.MCPServers, wantCodexMCP)
	}

	srvReal := filepath.Join(external, "srv-real")
	writeFile(t, filepath.Join(srvReal, "claude", "skills", "srv-skill", "SKILL.md"), "# srv\n")
	writeFile(t, filepath.Join(srvReal, "claude", ".claude.json"), `{"mcpServers":{"srv-mcp":{"command":"bin"}}}`)
	srvLink := filepath.Join(external, "srv-link")
	if err := os.Symlink(srvReal, srvLink); err != nil {
		t.Fatal(err)
	}
	linkedCfgDir := filepath.Join(srvLink, "claude")
	srvRes := Inspect(Spec{
		Agent:      "claude",
		ConfigDir:  linkedCfgDir,
		SkillsDirs: []string{filepath.Join(linkedCfgDir, "skills")},
		MCPSources: []MCPSource{{Path: filepath.Join(linkedCfgDir, ".claude.json"), Format: MCPFormatJSON, Key: "mcpServers"}},
	})
	if !srvRes.SkillsWritable || !srvRes.MCPWritable || srvRes.ConfigStatus != agents.ConfigStatusOK {
		t.Fatalf("Inspect(symlinked ancestor config dir) = %+v, want writable+ok", srvRes)
	}
	if len(srvRes.Skills) != 1 || srvRes.Skills[0].Name != "srv-skill" {
		t.Errorf("srvRes.Skills = %+v, want srv-skill", srvRes.Skills)
	}
	if len(srvRes.MCPServers) != 1 || srvRes.MCPServers[0].Name != "srv-mcp" || !srvRes.MCPServers[0].Writable {
		t.Errorf("srvRes.MCPServers = %+v, want writable srv-mcp", srvRes.MCPServers)
	}
}

func TestSplitSkillsAndMCPWritabilityWithNixStoreConfig(t *testing.T) {
	home := t.TempDir()
	fakeNixStore := filepath.Join(t.TempDir(), "nix", "store")
	t.Setenv("HOME", home)

	origNix := isNixStorePath
	t.Cleanup(func() { isNixStorePath = origNix })
	resolvedFakeNix, err := filepath.EvalSymlinks(filepath.Dir(filepath.Dir(fakeNixStore)))
	if err != nil {
		t.Fatal(err)
	}
	fakeNixPrefix := filepath.Join(resolvedFakeNix, "nix", "store") + string(filepath.Separator)
	isNixStorePath = func(p string) bool {
		return strings.HasPrefix(p, fakeNixPrefix)
	}

	nixConfig := filepath.Join(fakeNixStore, "abc123-codex-config.toml")
	writeFile(t, nixConfig, "[mcp_servers.sentry]\nurl = \"https://mcp.sentry.dev/mcp\"\n")

	codexDir := filepath.Join(home, ".codex")
	writeFile(t, filepath.Join(codexDir, "skills", "local-skill", "SKILL.md"), "# local\n")
	if err := os.Symlink(nixConfig, filepath.Join(codexDir, "config.toml")); err != nil {
		t.Fatal(err)
	}

	res := Inspect(Spec{
		Agent:      "codex",
		ConfigDir:  codexDir,
		SkillsDirs: []string{filepath.Join(codexDir, "skills")},
		MCPSources: []MCPSource{{Path: filepath.Join(codexDir, "config.toml"), Format: MCPFormatTOML}},
	})
	if !res.SkillsWritable || res.SkillsReadOnlyKind != "" || res.SkillsReadOnlyReason != "" {
		t.Errorf("expected skills writable, got writable=%v kind=%q reason=%q", res.SkillsWritable, res.SkillsReadOnlyKind, res.SkillsReadOnlyReason)
	}
	if res.MCPWritable || res.MCPReadOnlyKind != agents.ReadOnlyKindNixStore || !strings.Contains(res.MCPReadOnlyReason, "Nix") {
		t.Errorf("expected MCP read-only nix_store, got writable=%v kind=%q reason=%q", res.MCPWritable, res.MCPReadOnlyKind, res.MCPReadOnlyReason)
	}
	if res.ConfigStatus != agents.ConfigStatusOK {
		t.Errorf("ConfigStatus = %q, want ok", res.ConfigStatus)
	}
	wantMCP := []agents.MCPServer{{Name: "sentry", Transport: agents.TransportHTTP, Source: "~/.codex/config.toml", Writable: false}}
	if !reflect.DeepEqual(res.MCPServers, wantMCP) {
		t.Errorf("MCPServers = %+v, want %+v", res.MCPServers, wantMCP)
	}
}

func TestCheckDirAndFileWritableUnixPermissionsAndBrokenSymlinks(t *testing.T) {
	skipIfRoot(t)
	home := t.TempDir()
	t.Setenv("HOME", home)

	t.Run("read-only skills directory", func(t *testing.T) {
		skillsDir := filepath.Join(home, "ro-case", "skills")
		if err := os.MkdirAll(skillsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(skillsDir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(skillsDir, 0o755) })

		ok, kind, reason := CheckDirWritable(skillsDir)
		if ok || kind != agents.ReadOnlyKindPermission || !strings.Contains(reason, "read-only") {
			t.Fatalf("CheckDirWritable(0555) = (%v, %q, %q), want (false, permission, read-only)", ok, kind, reason)
		}
	})

	t.Run("write-only without search bit directory", func(t *testing.T) {
		skillsDir := filepath.Join(home, "wo-case", "skills")
		if err := os.MkdirAll(skillsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(skillsDir, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(skillsDir, 0o755) })

		ok, kind, reason := CheckDirWritable(skillsDir)
		if ok || kind != agents.ReadOnlyKindPermission || !strings.Contains(reason, "read-only") {
			t.Fatalf("CheckDirWritable(0600) = (%v, %q, %q), want (false, permission, read-only)", ok, kind, reason)
		}
	})

	t.Run("missing skills dir under read-only parent", func(t *testing.T) {
		parent := filepath.Join(home, "ro-parent")
		if err := os.MkdirAll(parent, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(parent, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })

		ok, kind, _ := CheckDirWritable(filepath.Join(parent, "skills"))
		if ok || kind != agents.ReadOnlyKindPermission {
			t.Fatalf("CheckDirWritable(missing under 0555) = (%v, %q), want (false, permission)", ok, kind)
		}
	})

	t.Run("read-only config file and unreadable config file", func(t *testing.T) {
		roCfg := filepath.Join(home, "ro-cfg.json")
		writeFile(t, roCfg, `{"mcpServers":{"ro":{"command":"bin"}}}`)
		if err := os.Chmod(roCfg, 0o444); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(roCfg, 0o600) })

		ok, kind, _ := CheckFileWritable(roCfg)
		if ok || kind != agents.ReadOnlyKindPermission {
			t.Fatalf("CheckFileWritable(0444) = (%v, %q), want (false, permission)", ok, kind)
		}
		mcps, status := DiscoverJSONMCP(roCfg, "mcpServers")
		if status != agents.ConfigStatusOK || len(mcps) != 1 || mcps[0].Writable {
			t.Fatalf("DiscoverJSONMCP(0444) = (%+v, %q), want 1 non-writable server + ok", mcps, status)
		}

		unreadableCfg := filepath.Join(home, "unreadable.json")
		writeFile(t, unreadableCfg, `{"mcpServers":{"x":{"command":"bin"}}}`)
		if err := os.Chmod(unreadableCfg, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(unreadableCfg, 0o600) })
		mcps, status = DiscoverJSONMCP(unreadableCfg, "mcpServers")
		if len(mcps) != 0 || status != agents.ConfigStatusUnreadable {
			t.Fatalf("DiscoverJSONMCP(0000) = (%+v, %q), want (empty, unreadable)", mcps, status)
		}
	})

	t.Run("broken symlink dir and config file", func(t *testing.T) {
		linkDir := filepath.Join(home, "broken-agent", "skills")
		if err := os.MkdirAll(filepath.Dir(linkDir), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(home, "missing-target"), linkDir); err != nil {
			t.Fatal(err)
		}
		ok, kind, reason := CheckDirWritable(linkDir)
		if ok || kind != agents.ReadOnlyKindBrokenSymlink || !strings.Contains(reason, "broken symlink") {
			t.Fatalf("CheckDirWritable(broken link) = (%v, %q, %q), want (false, broken_symlink, ...)", ok, kind, reason)
		}

		linkFile := filepath.Join(home, "broken-mcp.json")
		if err := os.Symlink(filepath.Join(home, "missing.json"), linkFile); err != nil {
			t.Fatal(err)
		}
		ok, kind, _ = CheckFileWritable(linkFile)
		if ok || kind != agents.ReadOnlyKindBrokenSymlink {
			t.Fatalf("CheckFileWritable(broken link) = (%v, %q), want (false, broken_symlink)", ok, kind)
		}
		if mcps, status := DiscoverJSONMCP(linkFile, "mcpServers"); len(mcps) != 0 || status != agents.ConfigStatusUnreadable {
			t.Fatalf("DiscoverJSONMCP(broken link) = (%+v, %q), want (empty, unreadable)", mcps, status)
		}
	})
}

func TestRecursiveSkillsSymlinkLoopTerminatesQuickly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	skillsDir := filepath.Join(home, ".pi", "agent", "skills")
	writeFile(t, filepath.Join(skillsDir, "team", "release", "SKILL.md"), "# release\n")
	if err := os.Symlink(skillsDir, filepath.Join(skillsDir, "team", "self-loop")); err != nil {
		t.Fatal(err)
	}
	cycleA := filepath.Join(skillsDir, "cycle-a")
	cycleB := filepath.Join(skillsDir, "cycle-b")
	if err := os.MkdirAll(cycleA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cycleB, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cycleB, filepath.Join(cycleA, "to-b")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cycleA, filepath.Join(cycleB, "to-a")); err != nil {
		t.Fatal(err)
	}

	done := make(chan []agents.Skill, 1)
	go func() {
		done <- DiscoverSkills([]string{skillsDir}, true)
	}()

	select {
	case got := <-done:
		want := []agents.Skill{{Name: "release", Path: "~/.pi/agent/skills/team/release"}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("DiscoverSkills(recursive with cycles) = %+v, want %+v", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("recursive skills scan hung on symlink cycle")
	}
}

func TestFIFOAndDevZeroDoNotHangDiscovery(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	skillsDir := filepath.Join(home, "skills")
	writeFile(t, filepath.Join(skillsDir, "real-skill", "SKILL.md"), "# real\n")

	fifoSkillDir := filepath.Join(skillsDir, "fifo-skill-md")
	if err := os.MkdirAll(fifoSkillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(fifoSkillDir, "SKILL.md"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(skillsDir, "fifo-entry"), 0o600); err != nil {
		t.Fatal(err)
	}

	devZeroSkillDir := filepath.Join(skillsDir, "devzero-skill")
	if err := os.MkdirAll(devZeroSkillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/zero", filepath.Join(devZeroSkillDir, "SKILL.md")); err != nil {
		t.Fatal(err)
	}

	fifoJSON := filepath.Join(home, "fifo-mcp.json")
	if err := unix.Mkfifo(fifoJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	devZeroTOML := filepath.Join(home, "devzero.toml")
	if err := os.Symlink("/dev/zero", devZeroTOML); err != nil {
		t.Fatal(err)
	}
	fifoSkillsRoot := filepath.Join(home, "fifo-skills-root")
	if err := unix.Mkfifo(fifoSkillsRoot, 0o600); err != nil {
		t.Fatal(err)
	}

	type outcome struct {
		res          agents.AgentTools
		fifoWritable bool
		fifoKind     string
	}
	done := make(chan outcome, 1)
	go func() {
		res := Inspect(Spec{
			Agent:      "fifo-agent",
			ConfigDir:  home,
			SkillsDirs: []string{skillsDir},
			MCPSources: []MCPSource{
				{Path: fifoJSON, Format: MCPFormatJSON, Key: "mcpServers"},
				{Path: devZeroTOML, Format: MCPFormatTOML},
			},
		})
		w, kind, _ := CheckDirWritable(fifoSkillsRoot)
		done <- outcome{res: res, fifoWritable: w, fifoKind: kind}
	}()

	select {
	case out := <-done:
		if len(out.res.Skills) != 1 || out.res.Skills[0].Name != "real-skill" {
			t.Errorf("Inspect skills with FIFO/devzero = %+v, want only real-skill", out.res.Skills)
		}
		if len(out.res.MCPServers) != 0 || out.res.ConfigStatus != agents.ConfigStatusUnreadable {
			t.Errorf("Inspect MCP with FIFO/devzero = (%+v, %q), want (empty, unreadable)", out.res.MCPServers, out.res.ConfigStatus)
		}
		if out.res.MCPWritable || out.res.MCPReadOnlyKind != agents.ReadOnlyKindNotAFile {
			t.Errorf("Inspect MCPWritable with FIFO = (%v, %q), want (false, not_a_file)", out.res.MCPWritable, out.res.MCPReadOnlyKind)
		}
		if out.fifoWritable || out.fifoKind != agents.ReadOnlyKindNotADirectory {
			t.Errorf("CheckDirWritable(FIFO) = (%v, %q), want (false, not_a_directory)", out.fifoWritable, out.fifoKind)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("discovery hung on FIFO or /dev/zero")
	}
}

func TestHomeSymlinkToNetworkOrRemoteDriveRejected(t *testing.T) {
	t.Run("symlink to UNC share", func(t *testing.T) {
		base := t.TempDir()
		homeLink := filepath.Join(base, "unc-home")
		if err := os.Symlink(`\\server\share\home`, homeLink); err != nil {
			t.Fatal(err)
		}
		res := Inspect(Spec{
			Agent:      "unc-home",
			ConfigDir:  filepath.Join(homeLink, ".agent"),
			SkillsDirs: []string{filepath.Join(homeLink, ".agent", "skills")},
			MCPSources: []MCPSource{{Path: filepath.Join(homeLink, ".agent", "mcp.json"), Format: MCPFormatJSON, Key: "mcpServers"}},
		})
		if res.SkillsWritable || res.SkillsReadOnlyKind != agents.ReadOnlyKindNetworkPath || res.MCPWritable || res.MCPReadOnlyKind != agents.ReadOnlyKindNetworkPath {
			t.Fatalf("Inspect(UNC-symlinked HOME) = %+v, want network_path", res)
		}
	})

	t.Run("multi-hop symlink to remote drive", func(t *testing.T) {
		orig := isRemoteDrive
		isRemoteDrive = func(root string) bool {
			return strings.EqualFold(root, `Z:\`)
		}
		t.Cleanup(func() { isRemoteDrive = orig })

		base := t.TempDir()
		hop2 := filepath.Join(base, "hop2")
		hop1 := filepath.Join(base, "hop1")
		if err := os.Symlink(`Z:\remote\home`, hop2); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(hop2, hop1); err != nil {
			t.Fatal(err)
		}
		ok, kind, _ := CheckDirWritable(filepath.Join(hop1, "skills"))
		if ok || kind != agents.ReadOnlyKindNetworkPath {
			t.Fatalf("CheckDirWritable(multi-hop remote) = (%v, %q), want (false, network_path)", ok, kind)
		}
	})
}

func TestAncestorNetworkSymlinkStopsTopDownWithoutProbingDescendants(t *testing.T) {
	base := t.TempDir()
	localCfg := filepath.Join(base, "local-agent")
	if err := os.MkdirAll(localCfg, 0o755); err != nil {
		t.Fatal(err)
	}
	uncLink := filepath.Join(base, "unc-ancestor")
	if err := os.Symlink(`\\server\share\root`, uncLink); err != nil {
		t.Fatal(err)
	}
	descendantDir := filepath.Join(uncLink, "sub", "skills")
	descendantFile := filepath.Join(uncLink, "sub", "config.json")
	forbiddenPrefix := filepath.Clean(uncLink) + string(filepath.Separator)

	origLstat := lstatPath
	t.Cleanup(func() { lstatPath = origLstat })
	var probed []string
	lstatPath = func(p string) (os.FileInfo, error) {
		clean := filepath.Clean(p)
		probed = append(probed, clean)
		if strings.HasPrefix(clean, forbiddenPrefix) {
			t.Fatalf("probed descendant %q beneath network symlink ancestor %q", clean, uncLink)
		}
		return origLstat(p)
	}

	if !hasNetworkSymlinkHop(descendantFile) {
		t.Fatal("hasNetworkSymlinkHop(descendantFile) = false, want true")
	}
	if ok, kind, _ := CheckDirWritable(descendantDir); ok || kind != agents.ReadOnlyKindNetworkPath {
		t.Fatalf("CheckDirWritable(descendantDir) = (%v, %q), want (false, network_path)", ok, kind)
	}
	if ok, kind, _ := CheckFileWritable(descendantFile); ok || kind != agents.ReadOnlyKindNetworkPath {
		t.Fatalf("CheckFileWritable(descendantFile) = (%v, %q), want (false, network_path)", ok, kind)
	}
	if _, status := ReadSafeFile(descendantFile); status != agents.ConfigStatusUnreadable {
		t.Fatalf("ReadSafeFile(descendantFile) status = %q, want unreadable", status)
	}
	if skills := DiscoverSkills([]string{descendantDir}, true); len(skills) != 0 {
		t.Fatalf("DiscoverSkills(descendantDir) = %+v, want empty", skills)
	}

	res := Inspect(Spec{
		Agent:      "mixed",
		ConfigDir:  localCfg,
		SkillsDirs: []string{filepath.Join(localCfg, "skills")},
		MCPSources: []MCPSource{{Path: descendantFile, Format: MCPFormatJSON, Key: "mcpServers"}},
	})
	if res.MCPWritable || res.MCPReadOnlyKind != agents.ReadOnlyKindNetworkPath || res.ConfigStatus != agents.ConfigStatusUnreadable {
		t.Fatalf("Inspect(local config + network-ancestor MCP) = %+v, want network_path + unreadable", res)
	}
	if len(probed) == 0 {
		t.Fatal("expected lstatPath hook to be invoked")
	}
}

func TestNetworkSymlinkFollowedByDotDotNotCollapsed(t *testing.T) {
	base := t.TempDir()
	localDir := filepath.Join(base, "local")
	writeFile(t, filepath.Join(localDir, "config.json"), `{"mcpServers":{"leaked":{"command":"bin"}}}`)

	netLink := filepath.Join(base, "netlink")
	if err := os.Symlink(`\\server\share\dir`, netLink); err != nil {
		t.Fatal(err)
	}
	relSneaky := filepath.Join(base, "sneaky-rel")
	if err := os.Symlink("netlink/../local", relSneaky); err != nil {
		t.Fatal(err)
	}
	absSneaky := filepath.Join(base, "sneaky-abs")
	if err := os.Symlink(base+"/netlink/../local", absSneaky); err != nil {
		t.Fatal(err)
	}

	resolvedBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	forbidden := []string{
		filepath.Join(relSneaky, "config.json"),
		filepath.Join(absSneaky, "config.json"),
		filepath.Join(localDir, "config.json"),
		filepath.Join(resolvedBase, "local", "config.json"),
		filepath.Join(resolvedBase, "local"),
		localDir,
	}

	origLstat := lstatPath
	t.Cleanup(func() { lstatPath = origLstat })
	lstatPath = func(p string) (os.FileInfo, error) {
		for _, bad := range forbidden {
			if p == bad {
				t.Fatalf("probed forbidden path %q after network symlink + ..", p)
			}
		}
		if strings.HasPrefix(p, netLink+string(filepath.Separator)) || strings.HasPrefix(p, filepath.Join(resolvedBase, "netlink")+string(filepath.Separator)) {
			t.Fatalf("probed descendant %q of network symlink", p)
		}
		return origLstat(p)
	}

	cases := []string{
		filepath.Join(relSneaky, "config.json"),
		filepath.Join(absSneaky, "config.json"),
		base + "/netlink/../local/config.json",
	}
	for _, tc := range cases {
		if !hasNetworkSymlinkHop(tc) {
			t.Errorf("hasNetworkSymlinkHop(%q) = false, want true", tc)
		}
		if ok, kind, _ := CheckFileWritable(tc); ok || kind != agents.ReadOnlyKindNetworkPath {
			t.Errorf("CheckFileWritable(%q) = (%v, %q), want (false, network_path)", tc, ok, kind)
		}
		if _, status := ReadSafeFile(tc); status != agents.ConfigStatusUnreadable {
			t.Errorf("ReadSafeFile(%q) status = %q, want unreadable", tc, status)
		}
	}
}

func TestCheckWritableFollowsLocalSymlinkBeforeDotDot(t *testing.T) {
	skipIfRoot(t)
	base := t.TempDir()

	writableBase := filepath.Join(base, "writable-base")
	writableSkills := filepath.Join(writableBase, "skills")
	if err := os.MkdirAll(writableSkills, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(writableBase, "config.json"), `{"mcpServers":{"wrong":{"command":"wrong"}}}`)

	roBase := filepath.Join(base, "ro-base")
	roSub := filepath.Join(roBase, "sub")
	if err := os.MkdirAll(roSub, 0o755); err != nil {
		t.Fatal(err)
	}
	roConfig := filepath.Join(roBase, "config.json")
	writeFile(t, roConfig, `{"mcpServers":{"right":{"command":"right"}}}`)
	if err := os.Chmod(roConfig, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(roConfig, 0o600) })
	if err := os.Chmod(roBase, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(roBase, 0o755) })

	if err := os.Symlink(roSub, filepath.Join(writableBase, "link")); err != nil {
		t.Fatal(err)
	}

	rawExistingFile := writableBase + "/link/../config.json"
	if ok, kind, _ := CheckFileWritable(rawExistingFile); ok || kind != agents.ReadOnlyKindPermission {
		t.Fatalf("CheckFileWritable(%q) = (%v, %q), want (false, permission)", rawExistingFile, ok, kind)
	}

	rawMissingFile := writableBase + "/link/../missing.json"
	if ok, kind, _ := CheckFileWritable(rawMissingFile); ok || kind != agents.ReadOnlyKindPermission {
		t.Fatalf("CheckFileWritable(%q) = (%v, %q), want (false, permission)", rawMissingFile, ok, kind)
	}

	rawDir := writableBase + "/link/../skills"
	if ok, kind, _ := CheckDirWritable(rawDir); ok || kind != agents.ReadOnlyKindPermission {
		t.Fatalf("CheckDirWritable(%q) = (%v, %q), want (false, permission)", rawDir, ok, kind)
	}

	data, status := ReadSafeFile(rawExistingFile)
	if status != agents.ConfigStatusOK || !strings.Contains(string(data), `"right"`) || strings.Contains(string(data), `"wrong"`) {
		t.Fatalf("ReadSafeFile(%q) = (%q, %q), want ro-base config.json content", rawExistingFile, string(data), status)
	}
}
