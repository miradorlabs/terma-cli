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

const (
	skillFileName       = "SKILL.md"
	maxSkillScanDepth   = 8
	maxSkillScanEntries = 4096
)

func DiscoverSkills(skillsDirs []string, recursive bool) []agents.Skill {
	skills := []agents.Skill{}
	seen := map[string]struct{}{}
	for _, skillsDir := range skillsDirs {
		if strings.TrimSpace(skillsDir) == "" || IsNetworkPath(skillsDir) || hasNetworkSymlinkHop(skillsDir) {
			continue
		}
		if recursive {
			discoverSkillsRecursive(skillsDir, seen, &skills)
		} else {
			discoverSkillsFlat(skillsDir, seen, &skills)
		}
	}
	slices.SortFunc(skills, func(x, y agents.Skill) int {
		if c := cmp.Compare(x.Name, y.Name); c != 0 {
			return c
		}
		return cmp.Compare(x.Path, y.Path)
	})
	return skills
}

func resolveSkillDir(dir string) (string, bool) {
	if IsNetworkPath(dir) || hasNetworkSymlinkHop(dir) {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil || IsNetworkPath(resolved) {
		return "", false
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", false
	}
	return resolved, true
}

func discoverSkillsFlat(skillsDir string, seen map[string]struct{}, out *[]agents.Skill) {
	resolvedRoot, ok := resolveSkillDir(skillsDir)
	if !ok {
		return
	}
	entries, err := os.ReadDir(resolvedRoot)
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
		entryPath := filepath.Join(resolvedRoot, name)
		resolvedEntry, entryOK := resolveSkillDir(entryPath)
		if !entryOK {
			continue
		}
		if !hasSafeSkillFile(filepath.Join(resolvedEntry, skillFileName)) {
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

type skillScanNode struct {
	displayPath string
	realPath    string
	depth       int
}

func discoverSkillsRecursive(skillsDir string, seen map[string]struct{}, out *[]agents.Skill) {
	resolvedRoot, ok := resolveSkillDir(skillsDir)
	if !ok {
		return
	}
	visited := map[string]struct{}{resolvedRoot: {}}
	queue := []skillScanNode{{displayPath: skillsDir, realPath: resolvedRoot, depth: 0}}
	scanned := 0

	for len(queue) > 0 && scanned < maxSkillScanEntries {
		node := queue[0]
		queue = queue[1:]

		if node.depth > 0 && hasSafeSkillFile(filepath.Join(node.realPath, skillFileName)) {
			name := filepath.Base(node.displayPath)
			if name != "" && name != "." && name != string(filepath.Separator) {
				if _, dup := seen[name]; !dup {
					seen[name] = struct{}{}
					*out = append(*out, agents.Skill{
						Name:           name,
						Path:           output.TildePath(node.displayPath),
						Managed:        false,
						SkillVersionID: "",
					})
				}
			}
			continue
		}
		if node.depth >= maxSkillScanDepth {
			continue
		}

		entries, err := os.ReadDir(node.realPath)
		if err != nil {
			continue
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
			if scanned >= maxSkillScanEntries {
				break
			}
			scanned++
			childReal, childOK := resolveSkillDir(filepath.Join(node.realPath, name))
			if !childOK {
				continue
			}
			if _, already := visited[childReal]; already {
				continue
			}
			visited[childReal] = struct{}{}
			queue = append(queue, skillScanNode{
				displayPath: filepath.Join(node.displayPath, name),
				realPath:    childReal,
				depth:       node.depth + 1,
			})
		}
	}
}

func hasSafeSkillFile(path string) bool {
	if IsNetworkPath(path) || hasNetworkSymlinkHop(path) {
		return false
	}
	f, err := openNonBlocking(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	if resolved, evalErr := filepath.EvalSymlinks(path); evalErr == nil && IsNetworkPath(resolved) {
		return false
	}
	return true
}
