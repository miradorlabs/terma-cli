package tooldiscovery

import (
	"cmp"
	"path/filepath"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

const skillFileName = "SKILL.md"

func DiscoverSkills(skillsDirs []string, roots RootSet) []agents.Skill {
	skills := []agents.Skill{}
	seen := map[string]struct{}{}
	for _, skillsDir := range skillsDirs {
		if strings.TrimSpace(skillsDir) == "" || IsNetworkPath(skillsDir) {
			continue
		}
		discoverSkillsInDir(skillsDir, roots, seen, &skills)
	}
	slices.SortFunc(skills, func(x, y agents.Skill) int {
		if c := cmp.Compare(x.Name, y.Name); c != 0 {
			return c
		}
		return cmp.Compare(x.Path, y.Path)
	})
	return skills
}

func discoverSkillsInDir(skillsDir string, roots RootSet, seen map[string]struct{}, out *[]agents.Skill) {
	res, err := resolvePath(skillsDir, roots, false)
	if err != nil || !res.exists || res.escaped || res.brokenSymlink || !res.info.IsDir() {
		res.close()
		return
	}
	defer res.close()
	dirFile, err := res.root.Open(res.rel)
	if err != nil {
		return
	}
	defer func() { _ = dirFile.Close() }()
	st, err := dirFile.Stat()
	if err != nil || !st.IsDir() {
		return
	}
	entries, err := dirFile.ReadDir(-1)
	if err != nil {
		return
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if name == "" || strings.HasPrefix(name, ".") {
			continue
		}
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if _, dup := seen[name]; dup {
			continue
		}
		entryRes, entryErr := resolvePath(filepath.Join(res.absTarget, name), roots, false)
		if entryErr != nil || !entryRes.exists || entryRes.escaped || entryRes.brokenSymlink || !entryRes.info.IsDir() {
			entryRes.close()
			continue
		}
		entryAbs := entryRes.absTarget
		entryRes.close()
		if !hasSafeSkillFile(filepath.Join(entryAbs, skillFileName), roots) {
			continue
		}
		seen[name] = struct{}{}
		*out = append(*out, agents.Skill{
			Name:           name,
			Path:           output.TildePath(filepath.Join(skillsDir, name)),
			Managed:        false,
			SkillVersionID: "",
		})
	}
}

func hasSafeSkillFile(path string, roots RootSet) bool {
	res, err := resolvePath(path, roots, false)
	if err != nil || !res.exists || res.escaped || res.brokenSymlink {
		res.close()
		return false
	}
	defer res.close()
	f, err := res.root.Open(res.rel)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	return err == nil && st.Mode().IsRegular()
}
