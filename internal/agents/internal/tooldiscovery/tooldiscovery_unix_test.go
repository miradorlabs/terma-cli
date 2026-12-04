//go:build unix

package tooldiscovery

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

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

	roots := AllowedRoots(filepath.Dir(skillsDir))
	got := DiscoverSkills(skillsDir, roots)
	want := []agents.Skill{
		{Name: "shared-ok", Path: "~/.claude/skills/shared-ok", Managed: false, SkillVersionID: ""},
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

func TestCheckDirWritableDetectsReadOnlyAndBrokenSymlinks(t *testing.T) {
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

		ok, reason := CheckDirWritable(skillsDir)
		if ok || !strings.Contains(reason, "read-only") {
			t.Fatalf("CheckDirWritable(0555 dir) = (%v, %q), want (false, read-only)", ok, reason)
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

		ok, reason := CheckDirWritable(filepath.Join(parent, "skills"))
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

		ok, reason := CheckDirWritable(link)
		if ok || !strings.Contains(reason, "read-only") {
			t.Fatalf("CheckDirWritable(symlink to 0555) = (%v, %q), want (false, read-only)", ok, reason)
		}

		skills := DiscoverSkills(link, AllowedRoots(filepath.Dir(link)))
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

		ok, reason := CheckDirWritable(link)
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

		skills := DiscoverSkills(skillsDir, AllowedRoots(filepath.Dir(skillsDir)))
		if skills == nil || len(skills) != 0 {
			t.Fatalf("DiscoverSkills(0000 dir) = %#v, want empty non-nil slice", skills)
		}
		ok, reason := CheckDirWritable(skillsDir)
		if ok || reason == "" {
			t.Fatalf("CheckDirWritable(0000 dir) = (%v, %q), want (false, non-empty)", ok, reason)
		}
	})
}
