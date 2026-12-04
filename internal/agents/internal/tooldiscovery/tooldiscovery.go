package tooldiscovery

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/procinfo"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

const maxMCPConfigBytes = 10 << 20

type JSONMCPSource struct {
	Path string
	Key  string
}

type Spec struct {
	Agent      string
	ConfigDir  string
	SkillsDir  string
	JSONMCP    []JSONMCPSource
	TOMLMCP    []string
	ResolveErr error
}

func Inspect(spec Spec) agents.AgentTools {
	if spec.ResolveErr != nil {
		return agents.AgentTools{
			Name:           spec.Agent,
			Writable:       false,
			ReadOnlyReason: "could not locate configuration directory",
			Skills:         []agents.Skill{},
			MCPServers:     []agents.MCPServer{},
		}
	}
	roots := AllowedRoots(spec.ConfigDir)
	writable, reason := CheckDirWritable(spec.SkillsDir)
	skills := DiscoverSkills(spec.SkillsDir, roots)

	mcpLists := make([][]agents.MCPServer, 0, len(spec.JSONMCP)+len(spec.TOMLMCP))
	for _, src := range spec.JSONMCP {
		if src.Path == "" || src.Key == "" {
			continue
		}
		mcpLists = append(mcpLists, DiscoverJSONMCP(src.Path, src.Key, appendRoot(roots, filepath.Dir(src.Path))))
	}
	for _, path := range spec.TOMLMCP {
		if path == "" {
			continue
		}
		mcpLists = append(mcpLists, DiscoverTOMLMCP(path, appendRoot(roots, filepath.Dir(path))))
	}

	return agents.AgentTools{
		Name:           spec.Agent,
		Writable:       writable,
		ReadOnlyReason: reason,
		Skills:         skills,
		MCPServers:     MergeMCP(mcpLists...),
	}
}

func AllowedRoots(extra ...string) []string {
	var roots []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		roots = appendCanonical(roots, home)
	}
	for _, p := range extra {
		if p != "" {
			roots = appendCanonical(roots, p)
		}
	}
	return roots
}

func appendRoot(roots []string, dir string) []string {
	if dir == "" {
		return roots
	}
	out := slices.Clone(roots)
	return appendCanonical(out, dir)
}

func appendCanonical(roots []string, p string) []string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	if info, err := os.Lstat(abs); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return roots
	}
	if !slices.Contains(roots, abs) {
		roots = append(roots, abs)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		resolved = filepath.Clean(resolved)
		if !slices.Contains(roots, resolved) {
			roots = append(roots, resolved)
		}
	}
	return roots
}

func CheckDirWritable(dir string) (bool, string) {
	if strings.TrimSpace(dir) == "" {
		return false, "configuration directory is unset"
	}
	cur := filepath.Clean(dir)
	for {
		info, err := os.Lstat(cur)
		if err == nil {
			return checkExistingWritable(cur, info)
		}
		if errors.Is(err, fs.ErrNotExist) {
			parent := filepath.Dir(cur)
			if parent == cur {
				return false, output.TildePath(dir) + " has no existing parent directory."
			}
			cur = parent
			continue
		}
		if config.IsReadOnly(config.WrapReadOnly(cur, err)) {
			return false, output.TildePath(cur) + " is read-only. Update it in your config manager, or make it writable."
		}
		return false, output.TildePath(cur) + " could not be inspected."
	}
}

func checkExistingWritable(logicalPath string, info fs.FileInfo) (bool, string) {
	target := logicalPath
	targetInfo := info
	if info.Mode()&os.ModeSymlink != 0 {
		resolved, err := filepath.EvalSymlinks(logicalPath)
		if err != nil {
			return false, output.TildePath(logicalPath) + " is a broken symlink. Restore or replace it in your config manager."
		}
		target = filepath.Clean(resolved)
		statInfo, statErr := os.Stat(target)
		if statErr != nil {
			if config.IsReadOnly(config.WrapReadOnly(logicalPath, statErr)) {
				return false, output.TildePath(logicalPath) + " is read-only. Update it in your config manager, or make it writable."
			}
			return false, output.TildePath(logicalPath) + " could not be inspected."
		}
		targetInfo = statInfo
	} else if resolved, err := filepath.EvalSymlinks(logicalPath); err == nil {
		target = filepath.Clean(resolved)
	}
	if procinfo.IsNixStorePath(target) {
		return false, output.TildePath(logicalPath) + " is managed by Nix (read-only). Update it in your Nix configuration."
	}
	if !targetInfo.IsDir() {
		return false, output.TildePath(logicalPath) + " is not a directory."
	}
	if hasNoWriteBits(targetInfo) || procinfo.WriteDenied(target) {
		return false, output.TildePath(logicalPath) + " is read-only. Update it in your config manager, or make it writable."
	}
	return true, ""
}

func hasNoWriteBits(info fs.FileInfo) bool {
	if runtime.GOOS == "windows" {
		return info.Mode()&0o200 == 0
	}
	return info.Mode()&0o222 == 0
}

func isAllowedSymlinkTarget(target string, allowedRoots []string) bool {
	clean := filepath.Clean(target)
	if procinfo.IsNixStorePath(clean) {
		return true
	}
	for _, root := range allowedRoots {
		if root != "" && withinDir(clean, root) {
			return true
		}
	}
	return false
}

func withinDir(target, root string) bool {
	if target == root {
		return true
	}
	rel, err := filepath.Rel(root, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func readSafeConfigFile(path string, allowedRoots []string) ([]byte, bool) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, false
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, false
	}
	resolved = filepath.Clean(resolved)
	if !isAllowedSymlinkTarget(resolved, allowedRoots) {
		return nil, false
	}
	if info.Mode()&os.ModeSymlink != 0 {
		statInfo, err := os.Stat(resolved)
		if err != nil || !statInfo.Mode().IsRegular() {
			return nil, false
		}
	} else if !info.Mode().IsRegular() {
		return nil, false
	}
	f, err := os.Open(resolved)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxMCPConfigBytes+1))
	if err != nil || len(data) > maxMCPConfigBytes {
		return nil, false
	}
	return data, true
}
