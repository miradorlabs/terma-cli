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

func DiscoverSkills(skillsDirs []string, roots *RootSet) []agents.Skill {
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

func discoverSkillsInDir(skillsDir string, roots *RootSet, seen map[string]struct{}, out *[]agents.Skill) {
	res, err := resolvePath(skillsDir, roots, false)
	defer res.close()
	if err != nil || !res.exists || res.escaped || res.brokenSymlink || res.notDir || res.dir == nil {
		return
	}
	entries, err := res.dir.readDir()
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
		entryAbs := entryRes.absTarget
		entryOK := entryErr == nil && entryRes.exists && !entryRes.escaped && !entryRes.brokenSymlink && !entryRes.notDir && entryRes.dir != nil
		entryRes.close()
		if !entryOK {
			continue
		}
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

func hasSafeSkillFile(path string, roots *RootSet) bool {
	res, err := resolvePath(path, roots, false)
	defer res.close()
	if err != nil || !res.exists || res.escaped || res.brokenSymlink || res.parent == nil || res.leaf == "" {
		return false
	}
	f, err := res.parent.openFileNoFollow(res.leaf)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	return err == nil && st.Mode().IsRegular()
}
