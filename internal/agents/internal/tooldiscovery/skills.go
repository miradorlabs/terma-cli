package tooldiscovery

import (
	"cmp"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

const skillFileName = "SKILL.md"

func DiscoverSkills(skillsDir string, allowedRoots []string) []agents.Skill {
	skills := []agents.Skill{}
	if strings.TrimSpace(skillsDir) == "" {
		return skills
	}
	resolvedRoot, ok := safeExistingDir(skillsDir, allowedRoots)
	if !ok {
		return skills
	}
	entries, err := os.ReadDir(resolvedRoot)
	if err != nil {
		return skills
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == "" || strings.HasPrefix(name, ".") {
			continue
		}
		logicalEntry := filepath.Join(skillsDir, name)
		resolvedEntry, ok := safeExistingDir(filepath.Join(resolvedRoot, name), allowedRoots)
		if !ok {
			continue
		}
		if !hasSafeSkillFile(filepath.Join(resolvedEntry, skillFileName), allowedRoots) {
			continue
		}
		skills = append(skills, agents.Skill{
			Name:           name,
			Path:           output.TildePath(logicalEntry),
			Managed:        false,
			SkillVersionID: "",
		})
	}
	slices.SortFunc(skills, func(x, y agents.Skill) int {
		if c := cmp.Compare(x.Name, y.Name); c != 0 {
			return c
		}
		return cmp.Compare(x.Path, y.Path)
	})
	return skills
}

func safeExistingDir(path string, allowedRoots []string) (string, bool) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", false
	}
	resolved = filepath.Clean(resolved)
	if !isAllowedSymlinkTarget(resolved, allowedRoots) {
		return "", false
	}
	if info.Mode()&os.ModeSymlink != 0 {
		statInfo, err := os.Stat(resolved)
		if err != nil || !statInfo.IsDir() {
			return "", false
		}
		return resolved, true
	}
	if !info.IsDir() {
		return "", false
	}
	return resolved, true
}

func hasSafeSkillFile(path string, allowedRoots []string) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	resolved = filepath.Clean(resolved)
	if !isAllowedSymlinkTarget(resolved, allowedRoots) {
		return false
	}
	if info.Mode()&os.ModeSymlink != 0 {
		statInfo, err := os.Stat(resolved)
		return err == nil && statInfo.Mode().IsRegular()
	}
	return info.Mode().IsRegular()
}
