package tooldiscovery

import (
	"cmp"
	"errors"
	"io"
	"io/fs"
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
	res := walkSafePath(dir)
	if res.status != pathWalkOK || IsNetworkPath(res.resolved) {
		return "", false
	}
	info, err := os.Stat(res.resolved)
	if err != nil || !info.IsDir() {
		return "", false
	}
	return res.resolved, true
}

func readDirBounded(dir string, limit int) ([]string, int, error) {
	if limit <= 0 {
		return nil, 0, nil
	}
	f, err := openNonBlocking(dir)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil || !st.IsDir() {
		return nil, 0, fs.ErrInvalid
	}
	names := make([]string, 0, min(limit, 64))
	rawRead := 0
	for rawRead < limit {
		batch, readErr := f.ReadDir(limit - rawRead)
		rawRead += len(batch)
		for _, entry := range batch {
			name := entry.Name()
			if name == "" || strings.HasPrefix(name, ".") {
				continue
			}
			if !entry.IsDir() && !isLinkMode(entry.Type()) {
				continue
			}
			names = append(names, name)
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return names, rawRead, readErr
		}
		if len(batch) == 0 {
			break
		}
	}
	slices.Sort(names)
	return names, rawRead, nil
}

func discoverSkillsFlat(skillsDir string, seen map[string]struct{}, out *[]agents.Skill) {
	resolvedRoot, ok := resolveSkillDir(skillsDir)
	if !ok {
		return
	}
	names, _, err := readDirBounded(resolvedRoot, maxSkillScanEntries)
	if err != nil {
		return
	}
	for _, name := range names {
		if strings.HasPrefix(name, agents.ManagedSkillTempPrefix) {
			continue
		}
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
		managed, versionID := readManagedSkillMetadata(resolvedEntry, name, isSymlinkPath(entryPath))
		*out = append(*out, agents.Skill{
			Name:           name,
			Path:           output.TildePath(filepath.Join(skillsDir, name)),
			Managed:        managed,
			SkillVersionID: versionID,
		})
	}
}

type skillScanNode struct {
	displayPath string
	realPath    string
	depth       int
	symlinked   bool
}

func discoverSkillsRecursive(skillsDir string, seen map[string]struct{}, out *[]agents.Skill) {
	resolvedRoot, ok := resolveSkillDir(skillsDir)
	if !ok {
		return
	}
	visited := map[string]struct{}{resolvedRoot: {}}
	queue := []skillScanNode{{displayPath: skillsDir, realPath: resolvedRoot, depth: 0}}
	scanned := 0

	for len(queue) > 0 {
		node := queue[0]
		queue = queue[1:]

		if node.depth > 0 && hasSafeSkillFile(filepath.Join(node.realPath, skillFileName)) {
			name := filepath.Base(node.displayPath)
			if name != "" && name != "." && name != string(filepath.Separator) {
				if _, dup := seen[name]; !dup {
					seen[name] = struct{}{}
					managed, versionID := readManagedSkillMetadata(node.realPath, name, node.symlinked)
					*out = append(*out, agents.Skill{
						Name:           name,
						Path:           output.TildePath(node.displayPath),
						Managed:        managed,
						SkillVersionID: versionID,
					})
				}
			}
			continue
		}
		if node.depth >= maxSkillScanDepth || scanned >= maxSkillScanEntries {
			continue
		}

		names, rawRead, err := readDirBounded(node.realPath, maxSkillScanEntries-scanned)
		scanned += rawRead
		if err != nil {
			continue
		}

		for _, name := range names {
			if strings.HasPrefix(name, agents.ManagedSkillTempPrefix) {
				continue
			}
			childPath := filepath.Join(node.realPath, name)
			childReal, childOK := resolveSkillDir(childPath)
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
				symlinked:   node.symlinked || isSymlinkPath(childPath),
			})
		}
	}
}

func hasSafeSkillFile(path string) bool {
	res := walkSafePath(path)
	if res.status != pathWalkOK || IsNetworkPath(res.resolved) {
		return false
	}
	f, err := openNonBlocking(res.resolved)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	return err == nil && st.Mode().IsRegular()
}

func isSymlinkPath(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

func readManagedSkillMetadata(resolvedDir, expectedName string, symlinked bool) (bool, string) {
	if symlinked {
		return false, ""
	}
	metaPath := filepath.Join(resolvedDir, agents.ManagedSkillMetadataFile)
	if isSymlinkPath(metaPath) {
		return false, ""
	}
	data, status := ReadSafeFile(metaPath)
	if status != agents.ConfigStatusOK || len(data) > agents.ManagedSkillMetadataMaxBytes {
		return false, ""
	}
	meta, ok := agents.ParseManagedSkillMetadata(data, expectedName)
	if !ok {
		return false, ""
	}
	return true, strings.TrimSpace(meta.SkillVersionID)
}
