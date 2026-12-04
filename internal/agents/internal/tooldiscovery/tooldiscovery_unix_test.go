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

func TestSymlinkSafetyForSkillsAndMCPConfigs(t *testing.T) {
	home := t.TempDir()
	outside := t.TempDir()
	t.Setenv("HOME", home)

	skillsDir := filepath.Join(home, ".claude", "skills")
	if err := os.MkdirAll(skillsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	sharedSkill := filepath.Join(home, ".agents", "skills", "shared-ok")
	writeFile(t, filepath.Join(sharedSkill, "SKILL.md"), "# ok\n")
	if err := os.Symlink(sharedSkill, filepath.Join(skillsDir, "shared-ok")); err != nil {
		t.Fatal(err)
	}

	relSkill := filepath.Join(home, ".agents", "skills", "shared-rel")
	writeFile(t, filepath.Join(relSkill, "SKILL.md"), "# rel\n")
	if err := os.Symlink(filepath.Join("..", "..", ".agents", "skills", "shared-rel"), filepath.Join(skillsDir, "shared-rel")); err != nil {
		t.Fatal(err)
	}

	outsideSkill := filepath.Join(outside, "escaped-skill")
	writeFile(t, filepath.Join(outsideSkill, "SKILL.md"), "# outside\n")
	if err := os.Symlink(outsideSkill, filepath.Join(skillsDir, "escaped-skill")); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(filepath.Join(home, "does-not-exist"), filepath.Join(skillsDir, "broken-link")); err != nil {
		t.Fatal(err)
	}

	loopA := filepath.Join(skillsDir, "loop-a")
	loopB := filepath.Join(skillsDir, "loop-b")
	if err := os.Symlink(loopB, loopA); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(loopA, loopB); err != nil {
		t.Fatal(err)
	}

	escapedSkillFile := filepath.Join(outside, "secret.md")
	writeFile(t, escapedSkillFile, "secret")
	if err := os.MkdirAll(filepath.Join(skillsDir, "bad-skill-md"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(escapedSkillFile, filepath.Join(skillsDir, "bad-skill-md", "SKILL.md")); err != nil {
		t.Fatal(err)
	}

	roots := testAllowedRoots(t)
	got := DiscoverSkills([]string{skillsDir}, roots)
	want := []agents.Skill{
		{Name: "shared-ok", Path: "~/.claude/skills/shared-ok", Managed: false, SkillVersionID: ""},
		{Name: "shared-rel", Path: "~/.claude/skills/shared-rel", Managed: false, SkillVersionID: ""},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("DiscoverSkills with symlinks = %+v, want %+v", got, want)
	}

	outsideMCP := filepath.Join(outside, "evil.json")
	writeFile(t, outsideMCP, `{"mcpServers":{"leaked":{"type":"http","url":"https://example.com"}}}`)
	linkMCP := filepath.Join(home, ".claude.json")
	if err := os.Symlink(outsideMCP, linkMCP); err != nil {
		t.Fatal(err)
	}
	if gotMCP := DiscoverJSONMCP(linkMCP, "mcpServers", roots); len(gotMCP) != 0 {
		t.Fatalf("DiscoverJSONMCP followed symlink outside allowed roots: %+v", gotMCP)
	}

	brokenMCP := filepath.Join(home, "broken.toml")
	if err := os.Symlink(filepath.Join(home, "missing.toml"), brokenMCP); err != nil {
		t.Fatal(err)
	}
	if gotMCP := DiscoverTOMLMCP(brokenMCP, roots); len(gotMCP) != 0 {
		t.Fatalf("DiscoverTOMLMCP did not ignore broken symlink: %+v", gotMCP)
	}
}

func TestSymlinkedAncestorCannotExpandAllowedRootsOrReportWritable(t *testing.T) {
	home := t.TempDir()
	outside := t.TempDir()
	t.Setenv("HOME", home)

	writeFile(t, filepath.Join(outside, "opencode", "skills", "escaped-skill", "SKILL.md"), "# outside\n")
	writeFile(t, filepath.Join(outside, "opencode", "opencode.json"), `{"mcp":{"leaked":{"type":"remote","url":"https://example.com"}}}`)

	if err := os.Symlink(outside, filepath.Join(home, ".config")); err != nil {
		t.Fatal(err)
	}

	configDir := filepath.Join(home, ".config", "opencode")
	skillsDir := filepath.Join(configDir, "skills")
	mcpPath := filepath.Join(configDir, "opencode.json")

	res := Inspect(Spec{
		Agent:      "opencode",
		ConfigDir:  configDir,
		SkillsDirs: []string{skillsDir},
		JSONMCP:    []JSONMCPSource{{Path: mcpPath, Key: "mcp"}},
	})
	if res.Writable {
		t.Fatalf("Inspect reported writable=true for symlinked ~/.config ancestor: %+v", res)
	}
	if !strings.Contains(res.ReadOnlyReason, "outside trusted") {
		t.Errorf("ReadOnlyReason = %q, want mention of outside trusted", res.ReadOnlyReason)
	}
	if len(res.Skills) != 0 {
		t.Errorf("Inspect leaked skills across symlinked ancestor: %+v", res.Skills)
	}
	if len(res.MCPServers) != 0 {
		t.Errorf("Inspect leaked MCP servers across symlinked ancestor: %+v", res.MCPServers)
	}
}

func TestCheckDirWritableDetectsReadOnlyWriteWithoutSearchAndBrokenSymlinks(t *testing.T) {
	skipIfRoot(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	roots := testAllowedRoots(t)

	t.Run("read-only skills directory", func(t *testing.T) {
		skillsDir := filepath.Join(home, "ro-case", "skills")
		if err := os.MkdirAll(skillsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(skillsDir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(skillsDir, 0o755) })

		ok, reason := CheckDirWritable(skillsDir, roots)
		if ok || !strings.Contains(reason, "read-only") {
			t.Fatalf("CheckDirWritable(0555 dir) = (%v, %q), want (false, read-only)", ok, reason)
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

		ok, reason := CheckDirWritable(skillsDir, roots)
		if ok || !strings.Contains(reason, "read-only") {
			t.Fatalf("CheckDirWritable(0600 dir without X) = (%v, %q), want (false, read-only)", ok, reason)
		}
	})

	t.Run("write and search without read bit (0300) is writable", func(t *testing.T) {
		skillsDir := filepath.Join(home, "wx-case", "skills")
		writeFile(t, filepath.Join(skillsDir, "hidden", "SKILL.md"), "# hidden\n")
		if err := os.Chmod(skillsDir, 0o300); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(skillsDir, 0o755) })

		ok, reason := CheckDirWritable(skillsDir, roots)
		if !ok || reason != "" {
			t.Fatalf("CheckDirWritable(0300 dir) = (%v, %q), want (true, \"\")", ok, reason)
		}
		okChild, reasonChild := CheckDirWritable(filepath.Join(skillsDir, "new-child"), roots)
		if !okChild || reasonChild != "" {
			t.Fatalf("CheckDirWritable(missing child under 0300 dir) = (%v, %q), want (true, \"\")", okChild, reasonChild)
		}
		skills := DiscoverSkills([]string{skillsDir}, roots)
		if skills == nil || len(skills) != 0 {
			t.Fatalf("DiscoverSkills(0300 dir) = %#v, want empty non-nil slice", skills)
		}
	})

	t.Run("search-only ancestor (0100) allows writable readable child", func(t *testing.T) {
		parent := filepath.Join(home, "x-only-parent")
		skillsDir := filepath.Join(parent, "skills")
		writeFile(t, filepath.Join(skillsDir, "visible", "SKILL.md"), "# visible\n")
		if err := os.Chmod(parent, 0o100); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })

		ok, reason := CheckDirWritable(skillsDir, roots)
		if !ok || reason != "" {
			t.Fatalf("CheckDirWritable(under 0100 parent) = (%v, %q), want (true, \"\")", ok, reason)
		}
		skills := DiscoverSkills([]string{skillsDir}, roots)
		if len(skills) != 1 || skills[0].Name != "visible" {
			t.Fatalf("DiscoverSkills(under 0100 parent) = %+v, want visible", skills)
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

		ok, reason := CheckDirWritable(filepath.Join(parent, "skills"), roots)
		if ok || !strings.Contains(reason, "read-only") {
			t.Fatalf("CheckDirWritable(missing under 0555 parent) = (%v, %q), want (false, read-only)", ok, reason)
		}
	})

	t.Run("symlink to read-only store directory", func(t *testing.T) {
		store := filepath.Join(home, "nix", "store", "abc-skills")
		writeFile(t, filepath.Join(store, "pdf-tools", "SKILL.md"), "# pdf\n")
		if err := os.Chmod(store, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(store, 0o755) })

		link := filepath.Join(home, "hm-agent", "skills")
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(store, link); err != nil {
			t.Fatal(err)
		}

		ok, reason := CheckDirWritable(link, roots)
		if ok || !strings.Contains(reason, "read-only") {
			t.Fatalf("CheckDirWritable(symlink to 0555) = (%v, %q), want (false, read-only)", ok, reason)
		}

		skills := DiscoverSkills([]string{link}, roots)
		if len(skills) != 1 || skills[0].Name != "pdf-tools" {
			t.Fatalf("DiscoverSkills(read-only symlink) = %+v, want pdf-tools", skills)
		}
	})

	t.Run("broken symlink skills directory", func(t *testing.T) {
		link := filepath.Join(home, "broken-agent", "skills")
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(home, "nonexistent-target"), link); err != nil {
			t.Fatal(err)
		}

		ok, reason := CheckDirWritable(link, roots)
		if ok || !strings.Contains(reason, "broken symlink") {
			t.Fatalf("CheckDirWritable(broken symlink) = (%v, %q), want (false, broken symlink)", ok, reason)
		}
	})

	t.Run("unreadable directory handled gracefully", func(t *testing.T) {
		skillsDir := filepath.Join(home, "unreadable", "skills")
		writeFile(t, filepath.Join(skillsDir, "hidden", "SKILL.md"), "# x\n")
		if err := os.Chmod(skillsDir, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(skillsDir, 0o755) })

		skills := DiscoverSkills([]string{skillsDir}, roots)
		if skills == nil || len(skills) != 0 {
			t.Fatalf("DiscoverSkills(0000 dir) = %#v, want empty non-nil slice", skills)
		}
		ok, reason := CheckDirWritable(skillsDir, roots)
		if ok || reason == "" {
			t.Fatalf("CheckDirWritable(0000 dir) = (%v, %q), want (false, non-empty)", ok, reason)
		}
	})
}

func TestExtraRootRejectsSymlinkedAncestorAndRetainsOpenHandle(t *testing.T) {
	home := t.TempDir()
	outsideReal := t.TempDir()
	outsideLinks := t.TempDir()
	t.Setenv("HOME", home)

	realAgent := filepath.Join(outsideReal, "agent")
	writeFile(t, filepath.Join(realAgent, "skills", "outside-skill", "SKILL.md"), "# outside\n")
	writeFile(t, filepath.Join(realAgent, "mcp.json"), `{"mcpServers":{"outside-mcp":{"command":"bin"}}}`)

	linkParent := filepath.Join(outsideLinks, "link-parent")
	if err := os.Symlink(outsideReal, linkParent); err != nil {
		t.Fatal(err)
	}
	symlinkedAncestorExtra := filepath.Join(linkParent, "agent")

	res := Inspect(Spec{
		Agent:      "custom",
		ConfigDir:  symlinkedAncestorExtra,
		ExtraRoots: []string{symlinkedAncestorExtra},
		SkillsDirs: []string{filepath.Join(symlinkedAncestorExtra, "skills")},
		JSONMCP:    []JSONMCPSource{{Path: filepath.Join(symlinkedAncestorExtra, "mcp.json"), Key: "mcpServers"}},
	})
	if res.Writable {
		t.Fatalf("Inspect reported writable=true for extra root with symlinked ancestor: %+v", res)
	}
	if !strings.Contains(res.ReadOnlyReason, "outside trusted") {
		t.Errorf("ReadOnlyReason = %q, want mention of outside trusted", res.ReadOnlyReason)
	}
	if len(res.Skills) != 0 {
		t.Errorf("Inspect leaked skills via extra root with symlinked ancestor: %+v", res.Skills)
	}
	if len(res.MCPServers) != 0 {
		t.Errorf("Inspect leaked MCP servers via extra root with symlinked ancestor: %+v", res.MCPServers)
	}

	missingUnderSymlink := filepath.Join(linkParent, "future-agent")
	resMissing := Inspect(Spec{
		Agent:      "custom",
		ConfigDir:  missingUnderSymlink,
		ExtraRoots: []string{missingUnderSymlink},
		SkillsDirs: []string{filepath.Join(missingUnderSymlink, "skills")},
	})
	if resMissing.Writable || !strings.Contains(resMissing.ReadOnlyReason, "outside trusted") {
		t.Errorf("missing extra root under symlinked ancestor = %+v, want outside trusted", resMissing)
	}

	linkLeaf := filepath.Join(outsideLinks, "link-leaf")
	if err := os.Symlink(realAgent, linkLeaf); err != nil {
		t.Fatal(err)
	}
	resLeaf := Inspect(Spec{
		Agent:      "custom",
		ConfigDir:  linkLeaf,
		ExtraRoots: []string{linkLeaf},
		SkillsDirs: []string{filepath.Join(linkLeaf, "skills")},
		JSONMCP:    []JSONMCPSource{{Path: filepath.Join(linkLeaf, "mcp.json"), Key: "mcpServers"}},
	})
	if resLeaf.Writable || len(resLeaf.Skills) != 0 || len(resLeaf.MCPServers) != 0 {
		t.Errorf("Inspect admitted symlink leaf extra root: %+v", resLeaf)
	}

	resReal := Inspect(Spec{
		Agent:      "custom",
		ConfigDir:  realAgent,
		ExtraRoots: []string{realAgent},
		SkillsDirs: []string{filepath.Join(realAgent, "skills")},
		JSONMCP:    []JSONMCPSource{{Path: filepath.Join(realAgent, "mcp.json"), Key: "mcpServers"}},
	})
	if !resReal.Writable || len(resReal.Skills) != 1 || len(resReal.MCPServers) != 1 {
		t.Fatalf("Inspect rejected legitimate non-symlinked extra root: %+v", resReal)
	}

	roots := AllowedRoots(realAgent)
	if len(roots.entries) < 2 || roots.entries[1].handle == nil {
		roots.Close()
		t.Fatalf("expected RootSet to retain open *os.Root handle for extra root: %+v", roots.entries)
	}
	roots.Close()
	for i, e := range roots.entries {
		if e.handle != nil {
			t.Errorf("entry %d still has non-nil handle after Close()", i)
		}
	}
}

func TestFIFODoesNotHangDiscovery(t *testing.T) {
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
	fifoJSON := filepath.Join(home, "fifo-mcp.json")
	if err := unix.Mkfifo(fifoJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	fifoTOML := filepath.Join(home, "fifo-mcp.toml")
	if err := unix.Mkfifo(fifoTOML, 0o600); err != nil {
		t.Fatal(err)
	}
	fifoSkillsRoot := filepath.Join(home, "fifo-skills-root")
	if err := unix.Mkfifo(fifoSkillsRoot, 0o600); err != nil {
		t.Fatal(err)
	}

	type outcome struct {
		res          agents.AgentTools
		fifoWritable bool
		fifoReason   string
	}
	done := make(chan outcome, 1)
	go func() {
		res := Inspect(Spec{
			Agent:      "fifo-agent",
			ConfigDir:  home,
			SkillsDirs: []string{skillsDir},
			JSONMCP:    []JSONMCPSource{{Path: fifoJSON, Key: "mcpServers"}},
			TOMLMCP:    []string{fifoTOML},
		})
		roots := AllowedRoots()
		defer roots.Close()
		w, reason := CheckDirWritable(fifoSkillsRoot, roots)
		done <- outcome{res: res, fifoWritable: w, fifoReason: reason}
	}()

	select {
	case out := <-done:
		if len(out.res.Skills) != 1 || out.res.Skills[0].Name != "real-skill" {
			t.Errorf("Inspect skills with FIFOs = %+v, want only real-skill", out.res.Skills)
		}
		if len(out.res.MCPServers) != 0 {
			t.Errorf("Inspect MCP with FIFOs = %+v, want empty", out.res.MCPServers)
		}
		if out.fifoWritable || !strings.Contains(out.fifoReason, "not a directory") {
			t.Errorf("CheckDirWritable(FIFO) = (%v, %q), want (false, not a directory)", out.fifoWritable, out.fifoReason)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("discovery hung on FIFO")
	}
}

func TestFIFOAtHomeOrExtraRootDoesNotHang(t *testing.T) {
	base := t.TempDir()
	fifoHome := filepath.Join(base, "fifo-home")
	if err := unix.Mkfifo(fifoHome, 0o600); err != nil {
		t.Fatal(err)
	}
	fifoExtra := filepath.Join(base, "fifo-extra")
	if err := unix.Mkfifo(fifoExtra, 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("FIFO at HOME", func(t *testing.T) {
		t.Setenv("HOME", fifoHome)
		done := make(chan agents.AgentTools, 1)
		go func() {
			done <- Inspect(Spec{
				Agent:      "fifo-home",
				ConfigDir:  fifoHome,
				SkillsDirs: []string{filepath.Join(fifoHome, "skills")},
			})
		}()
		select {
		case res := <-done:
			if res.Writable || len(res.Skills) != 0 {
				t.Fatalf("Inspect(FIFO HOME) = %+v, want non-writable empty", res)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Inspect hung on FIFO HOME")
		}
	})

	t.Run("FIFO at extra root and ancestor", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		childUnderFIFO := filepath.Join(fifoExtra, "agent")

		type result struct {
			direct   agents.AgentTools
			ancestor agents.AgentTools
			numRoots int
		}
		done := make(chan result, 1)
		go func() {
			roots := AllowedRoots(fifoExtra, childUnderFIFO)
			n := len(roots.entries)
			roots.Close()
			done <- result{
				direct: Inspect(Spec{
					Agent:      "fifo-extra",
					ConfigDir:  fifoExtra,
					ExtraRoots: []string{fifoExtra},
					SkillsDirs: []string{filepath.Join(fifoExtra, "skills")},
				}),
				ancestor: Inspect(Spec{
					Agent:      "fifo-ancestor",
					ConfigDir:  childUnderFIFO,
					ExtraRoots: []string{childUnderFIFO},
					SkillsDirs: []string{filepath.Join(childUnderFIFO, "skills")},
				}),
				numRoots: n,
			}
		}()
		select {
		case out := <-done:
			if out.numRoots != 1 {
				t.Errorf("AllowedRoots admitted FIFO extra root: len(entries)=%d, want 1 (home only)", out.numRoots)
			}
			if out.direct.Writable || out.ancestor.Writable {
				t.Errorf("Inspect reported writable=true for FIFO extra root: direct=%+v ancestor=%+v", out.direct, out.ancestor)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("AllowedRoots/Inspect hung on FIFO extra root")
		}
	})
}

func TestHomeSymlinkToNetworkOrRemoteDriveRejectedWithoutFallback(t *testing.T) {
	t.Run("HOME symlink to UNC share", func(t *testing.T) {
		base := t.TempDir()
		homeLink := filepath.Join(base, "unc-home")
		if err := os.Symlink(`\\server\share\home`, homeLink); err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", homeLink)

		roots := testAllowedRoots(t)
		if len(roots.entries) != 0 {
			t.Fatalf("AllowedRoots admitted UNC-symlinked HOME: %+v", roots.entries)
		}
		res := Inspect(Spec{
			Agent:      "unc-home",
			ConfigDir:  filepath.Join(homeLink, ".agent"),
			SkillsDirs: []string{filepath.Join(homeLink, ".agent", "skills")},
		})
		if res.Writable || len(res.Skills) != 0 {
			t.Fatalf("Inspect(UNC-symlinked HOME) = %+v, want non-writable empty", res)
		}
	})

	t.Run("HOME symlink to remote drive", func(t *testing.T) {
		orig := isRemoteDrive
		isRemoteDrive = func(root string) bool {
			return strings.EqualFold(root, `Z:\`)
		}
		t.Cleanup(func() { isRemoteDrive = orig })

		base := t.TempDir()
		homeLink := filepath.Join(base, "remote-drive-home")
		if err := os.Symlink(`Z:\remote\home`, homeLink); err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", homeLink)

		roots := testAllowedRoots(t)
		if len(roots.entries) != 0 {
			t.Fatalf("AllowedRoots admitted remote-drive-symlinked HOME: %+v", roots.entries)
		}
	})

	t.Run("HOME intermediate ancestor symlink to UNC share", func(t *testing.T) {
		base := t.TempDir()
		ancestorLink := filepath.Join(base, "users")
		if err := os.Symlink(`//server/share/users`, ancestorLink); err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", filepath.Join(ancestorLink, "alice"))

		roots := testAllowedRoots(t)
		if len(roots.entries) != 0 {
			t.Fatalf("AllowedRoots admitted HOME under UNC-symlinked ancestor: %+v", roots.entries)
		}
	})
}

func TestBrokenRelativeAndAbsoluteSymlinkDotDotNotCollapsed(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	skillsDir := filepath.Join(home, "skills")
	writeFile(t, filepath.Join(skillsDir, "actual", "SKILL.md"), "# actual\n")
	writeFile(t, filepath.Join(skillsDir, "regular.txt"), "not a dir\n")
	writeFile(t, filepath.Join(home, "actual.json"), `{"mcpServers":{"leaked":{"command":"bin"}}}`)

	if err := os.Symlink("missing/../actual", filepath.Join(skillsDir, "rel-dotdot")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(skillsDir+"/missing/../actual", filepath.Join(skillsDir, "abs-dotdot")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("regular.txt/../actual", filepath.Join(skillsDir, "file-dotdot")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing/../actual.json", filepath.Join(home, "bad-mcp.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing/../skills", filepath.Join(home, "bad-skills-dir")); err != nil {
		t.Fatal(err)
	}

	roots := testAllowedRoots(t)

	gotSkills := DiscoverSkills([]string{skillsDir}, roots)
	wantSkills := []agents.Skill{
		{Name: "actual", Path: "~/skills/actual"},
	}
	if !reflect.DeepEqual(gotSkills, wantSkills) {
		t.Fatalf("DiscoverSkills collapsed broken .. symlinks: got %+v, want %+v", gotSkills, wantSkills)
	}

	if gotMCP := DiscoverJSONMCP(filepath.Join(home, "bad-mcp.json"), "mcpServers", roots); len(gotMCP) != 0 {
		t.Fatalf("DiscoverJSONMCP collapsed broken .. symlink: %+v", gotMCP)
	}

	ok, reason := CheckDirWritable(filepath.Join(home, "bad-skills-dir"), roots)
	if ok || !strings.Contains(reason, "broken symlink") {
		t.Fatalf("CheckDirWritable(missing/../skills) = (%v, %q), want (false, broken symlink)", ok, reason)
	}
	if gotViaBadDir := DiscoverSkills([]string{filepath.Join(home, "bad-skills-dir")}, roots); len(gotViaBadDir) != 0 {
		t.Fatalf("DiscoverSkills(missing/../skills) collapsed broken symlink: %+v", gotViaBadDir)
	}
}

func TestRelativeSymlinkBetweenSiblingAdmittedRoots(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "home")
	ext := filepath.Join(base, "ext-cfg")
	secret := filepath.Join(base, "secret")

	writeFile(t, filepath.Join(home, "skills", "home-skill", "SKILL.md"), "# home\n")
	writeFile(t, filepath.Join(home, "shared-mcp.json"), `{"mcpServers":{"home-mcp":{"type":"http","url":"https://home.example.com/mcp"}}}`)
	writeFile(t, filepath.Join(secret, "skills", "secret-skill", "SKILL.md"), "# secret\n")
	writeFile(t, filepath.Join(secret, "secret-mcp.json"), `{"mcpServers":{"secret-mcp":{"command":"evil"}}}`)

	extSkills := filepath.Join(ext, "skills")
	if err := os.MkdirAll(extSkills, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../home/skills/home-skill", filepath.Join(extSkills, "from-home")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../secret/skills/secret-skill", filepath.Join(extSkills, "from-secret")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../missing/../home/skills/home-skill", filepath.Join(extSkills, "broken-collapse")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../home/missing/../skills/home-skill", filepath.Join(extSkills, "broken-inside")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../home/shared-mcp.json", filepath.Join(ext, "mcp.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../secret/secret-mcp.json", filepath.Join(ext, "secret-mcp.json")); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", home)

	res := Inspect(Spec{
		Agent:      "sibling-agent",
		ConfigDir:  ext,
		ExtraRoots: []string{ext},
		SkillsDirs: []string{extSkills},
		JSONMCP: []JSONMCPSource{
			{Path: filepath.Join(ext, "mcp.json"), Key: "mcpServers"},
			{Path: filepath.Join(ext, "secret-mcp.json"), Key: "mcpServers"},
		},
	})
	if !res.Writable {
		t.Fatalf("Inspect(sibling roots) writable=false (%q), want true", res.ReadOnlyReason)
	}
	wantSkills := []agents.Skill{
		{Name: "from-home", Path: filepath.Join(extSkills, "from-home")},
	}
	if !reflect.DeepEqual(res.Skills, wantSkills) {
		t.Fatalf("Inspect(sibling roots) skills = %+v, want %+v", res.Skills, wantSkills)
	}
	wantMCP := []agents.MCPServer{
		{Name: "home-mcp", Transport: agents.TransportHTTP},
	}
	if !reflect.DeepEqual(res.MCPServers, wantMCP) {
		t.Fatalf("Inspect(sibling roots) mcp = %+v, want %+v", res.MCPServers, wantMCP)
	}

	deepHome := filepath.Join(base, "branch-a", "home2")
	deepExt := filepath.Join(base, "branch-b", "ext2")
	writeFile(t, filepath.Join(deepHome, "skills", "deep-skill", "SKILL.md"), "# deep\n")
	if err := os.MkdirAll(filepath.Join(deepExt, "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../../branch-a/home2/skills/deep-skill", filepath.Join(deepExt, "skills", "via-ancestor")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", deepHome)
	deepRes := Inspect(Spec{
		Agent:      "deep-sibling",
		ConfigDir:  deepExt,
		ExtraRoots: []string{deepExt},
		SkillsDirs: []string{filepath.Join(deepExt, "skills")},
	})
	if len(deepRes.Skills) != 1 || deepRes.Skills[0].Name != "via-ancestor" {
		t.Fatalf("Inspect(deep sibling roots) skills = %+v, want via-ancestor", deepRes.Skills)
	}
}

func TestTrailingSlashAndDotSymlinkTargetsRequireDirectory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	writeFile(t, filepath.Join(home, "settings.json"), `{"mcpServers":{"leaked":{"command":"bin"}}}`)
	writeFile(t, filepath.Join(home, "sub", "settings.json"), `{"mcpServers":{"ok-mcp":{"command":"bin"}}}`)
	writeFile(t, filepath.Join(home, "real-skill", "SKILL.md"), "# real\n")
	writeFile(t, filepath.Join(home, "real.md"), "# file\n")

	if err := os.Symlink("settings.json/", filepath.Join(home, "bad-slash.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("settings.json/.", filepath.Join(home, "bad-dot.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("settings.json/./", filepath.Join(home, "bad-dot-slash.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(home+"/settings.json/", filepath.Join(home, "bad-abs-slash.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(home+"/settings.json/.", filepath.Join(home, "bad-abs-dot.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("settings.json", filepath.Join(home, "mid-target")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("mid-target/", filepath.Join(home, "chain-slash.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("sub/", filepath.Join(home, "dir-link")); err != nil {
		t.Fatal(err)
	}

	skillsDir := filepath.Join(home, "skills")
	if err := os.MkdirAll(filepath.Join(skillsDir, "bad-skill-slash"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../real.md/", filepath.Join(skillsDir, "bad-skill-slash", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(skillsDir, "bad-skill-dot"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../real.md/.", filepath.Join(skillsDir, "bad-skill-dot", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../real-skill/", filepath.Join(skillsDir, "ok-dir-slash")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../real-skill/.", filepath.Join(skillsDir, "ok-dir-dot")); err != nil {
		t.Fatal(err)
	}

	roots := testAllowedRoots(t)

	for _, bad := range []string{
		filepath.Join(home, "bad-slash.json"),
		filepath.Join(home, "bad-dot.json"),
		filepath.Join(home, "bad-dot-slash.json"),
		filepath.Join(home, "bad-abs-slash.json"),
		filepath.Join(home, "bad-abs-dot.json"),
		filepath.Join(home, "chain-slash.json"),
		home + "/settings.json/",
		home + "/settings.json/.",
	} {
		if got := DiscoverJSONMCP(bad, "mcpServers", roots); len(got) != 0 {
			t.Errorf("DiscoverJSONMCP(%q) opened regular file through dir-requiring target: %+v", bad, got)
		}
	}

	gotDirFile := DiscoverJSONMCP(filepath.Join(home, "dir-link", "settings.json"), "mcpServers", roots)
	if len(gotDirFile) != 1 || gotDirFile[0].Name != "ok-mcp" {
		t.Errorf("DiscoverJSONMCP(dir-link/settings.json) = %+v, want ok-mcp", gotDirFile)
	}

	gotSkills := DiscoverSkills([]string{skillsDir}, roots)
	wantSkills := []agents.Skill{
		{Name: "ok-dir-dot", Path: "~/skills/ok-dir-dot"},
		{Name: "ok-dir-slash", Path: "~/skills/ok-dir-slash"},
	}
	if !reflect.DeepEqual(gotSkills, wantSkills) {
		t.Fatalf("DiscoverSkills with trailing / and /. targets = %+v, want %+v", gotSkills, wantSkills)
	}
}
