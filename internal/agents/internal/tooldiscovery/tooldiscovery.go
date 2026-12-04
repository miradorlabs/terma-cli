package tooldiscovery

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/procinfo"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

const (
	maxMCPConfigBytes = 10 << 20
	maxSymlinkHops    = 40
)

var (
	isRemoteDrive  = osIsRemoteDrive
	isNixStorePath = procinfo.IsNixStorePath
	lstatPath      = os.Lstat
	readlinkPath   = os.Readlink
)

type MCPFormat string

const (
	MCPFormatJSON MCPFormat = "json"
	MCPFormatTOML MCPFormat = "toml"
)

type MCPSource struct {
	Path          string
	Format        MCPFormat
	Key           string
	ExclusiveKeys []string
	Foreign       bool
}

type Spec struct {
	Agent             string
	ConfigDir         string
	SkillsWritableDir string
	MCPWritablePaths  []string
	SkillsDirs        []string
	RecursiveSkills   bool
	MCPSources        []MCPSource
	ResolveErr        error
}

func Inspect(spec Spec) agents.AgentTools {
	if spec.ResolveErr != nil {
		return agents.AgentTools{
			Name:                 spec.Agent,
			SkillsWritable:       false,
			SkillsReadOnlyKind:   agents.ReadOnlyKindUnavailable,
			SkillsReadOnlyReason: "could not locate configuration directory",
			MCPWritable:          false,
			MCPReadOnlyKind:      agents.ReadOnlyKindUnavailable,
			MCPReadOnlyReason:    "could not locate configuration directory",
			ConfigStatus:         agents.ConfigStatusUnreadable,
			Skills:               []agents.Skill{},
			MCPServers:           []agents.MCPServer{},
		}
	}
	if IsNetworkPath(spec.ConfigDir) || hasNetworkSymlinkHop(spec.ConfigDir) {
		reason := output.TildePath(spec.ConfigDir) + " is a network path and cannot be inspected offline."
		return agents.AgentTools{
			Name:                 spec.Agent,
			SkillsWritable:       false,
			SkillsReadOnlyKind:   agents.ReadOnlyKindNetworkPath,
			SkillsReadOnlyReason: reason,
			MCPWritable:          false,
			MCPReadOnlyKind:      agents.ReadOnlyKindNetworkPath,
			MCPReadOnlyReason:    reason,
			ConfigStatus:         agents.ConfigStatusUnreadable,
			Skills:               []agents.Skill{},
			MCPServers:           []agents.MCPServer{},
		}
	}

	skillsTarget := spec.SkillsWritableDir
	if skillsTarget == "" && len(spec.SkillsDirs) > 0 {
		skillsTarget = spec.SkillsDirs[0]
	}
	skillsWritable, skillsKind, skillsReason := CheckDirWritable(skillsTarget)
	mcpWritable, mcpKind, mcpReason := checkAgentMCPWritable(spec)

	skills := DiscoverSkills(spec.SkillsDirs, spec.RecursiveSkills)

	mcpLists := make([][]agents.MCPServer, 0, len(spec.MCPSources))
	configStatus := agents.ConfigStatusMissing
	for _, src := range spec.MCPSources {
		if strings.TrimSpace(src.Path) == "" {
			continue
		}
		var (
			servers []agents.MCPServer
			status  string
		)
		switch src.Format {
		case MCPFormatTOML:
			servers, status = DiscoverTOMLMCP(src.Path)
		case MCPFormatJSON:
			if len(src.ExclusiveKeys) > 0 {
				servers, status = DiscoverJSONMCPExclusive(src.Path, src.ExclusiveKeys)
			} else if src.Key != "" {
				servers, status = DiscoverJSONMCP(src.Path, src.Key)
			} else {
				continue
			}
		default:
			continue
		}
		configStatus = combineConfigStatus(configStatus, status)
		if len(servers) > 0 {
			mcpLists = append(mcpLists, servers)
		}
	}

	return agents.AgentTools{
		Name:                 spec.Agent,
		SkillsWritable:       skillsWritable,
		SkillsReadOnlyKind:   skillsKind,
		SkillsReadOnlyReason: skillsReason,
		MCPWritable:          mcpWritable,
		MCPReadOnlyKind:      mcpKind,
		MCPReadOnlyReason:    mcpReason,
		ConfigStatus:         configStatus,
		Skills:               skills,
		MCPServers:           MergeMCP(mcpLists...),
	}
}

func checkAgentMCPWritable(spec Spec) (bool, string, string) {
	candidates := spec.MCPWritablePaths
	if len(candidates) == 0 {
		for _, src := range spec.MCPSources {
			if !src.Foreign && strings.TrimSpace(src.Path) != "" {
				candidates = append(candidates, src.Path)
			}
		}
	}
	if len(candidates) == 0 {
		return CheckDirWritable(spec.ConfigDir)
	}
	for _, p := range candidates {
		if IsNetworkPath(p) || hasNetworkSymlinkHop(p) {
			return CheckFileWritable(p)
		}
		if _, err := lstatPath(p); err == nil {
			return CheckFileWritable(p)
		}
	}
	return CheckFileWritable(candidates[0])
}

func combineConfigStatus(cur, next string) string {
	if configStatusSeverity(next) > configStatusSeverity(cur) {
		return next
	}
	return cur
}

func configStatusSeverity(status string) int {
	switch status {
	case agents.ConfigStatusMissing, "":
		return 0
	case agents.ConfigStatusOK:
		return 1
	case agents.ConfigStatusUnreadable:
		return 2
	case agents.ConfigStatusTooLarge:
		return 3
	case agents.ConfigStatusMalformed:
		return 4
	default:
		return 0
	}
}

func IsNetworkPath(p string) bool {
	trimmed := strings.TrimSpace(p)
	if len(trimmed) < 2 {
		return false
	}
	if len(trimmed) >= 4 && isPathSep(trimmed[0]) && trimmed[1] == '?' && trimmed[2] == '?' && isPathSep(trimmed[3]) {
		return isDeviceRestRemote(trimmed[4:])
	}
	if isPathSep(trimmed[0]) && isPathSep(trimmed[1]) {
		if len(trimmed) >= 4 && (trimmed[2] == '?' || trimmed[2] == '.') && isPathSep(trimmed[3]) {
			return isDeviceRestRemote(trimmed[4:])
		}
		return true
	}
	if isASCIIAlpha(trimmed[0]) && trimmed[1] == ':' {
		return isRemoteDrive(strings.ToUpper(trimmed[:1]) + `:\`)
	}
	return false
}

func isDeviceRestRemote(rest string) bool {
	if len(rest) >= 4 && strings.EqualFold(rest[:3], "UNC") && isPathSep(rest[3]) {
		return true
	}
	if len(rest) >= 2 && isASCIIAlpha(rest[0]) && rest[1] == ':' {
		return isRemoteDrive(strings.ToUpper(rest[:1]) + `:\`)
	}
	return true
}

func isPathSep(b byte) bool {
	return b == '/' || b == '\\'
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func hasNetworkSymlinkHop(path string) bool {
	return hasNetworkSymlinkHopDepth(path, 0)
}

func hasNetworkSymlinkHopDepth(path string, hops int) bool {
	if strings.TrimSpace(path) == "" || IsNetworkPath(path) {
		return IsNetworkPath(path)
	}
	clean := filepath.Clean(path)
	if IsNetworkPath(clean) {
		return true
	}
	var chain []string
	cur := clean
	for {
		chain = append(chain, cur)
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	for i := len(chain) - 1; i >= 0; i-- {
		prefix := chain[i]
		if IsNetworkPath(prefix) {
			return true
		}
		info, err := lstatPath(prefix)
		if err != nil {
			return false
		}
		if isLinkFileInfo(info) {
			if hops >= maxSymlinkHops {
				return false
			}
			target, readErr := readlinkPath(prefix)
			if readErr != nil {
				return false
			}
			if IsNetworkPath(target) {
				return true
			}
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(prefix), target)
			}
			nextPath := filepath.Clean(target)
			if i > 0 {
				if rel, relErr := filepath.Rel(prefix, clean); relErr == nil && rel != "." {
					nextPath = filepath.Join(nextPath, rel)
				}
			}
			return hasNetworkSymlinkHopDepth(nextPath, hops+1)
		}
		if i > 0 && !info.IsDir() {
			return false
		}
	}
	return false
}

func resolveLocalSymlinks(path string) (string, string, string) {
	if IsNetworkPath(path) || hasNetworkSymlinkHop(path) {
		return "", agents.ReadOnlyKindNetworkPath, output.TildePath(path) + " is a network path and cannot be inspected offline."
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || isSymlinkLoop(err) {
			return "", agents.ReadOnlyKindBrokenSymlink, output.TildePath(path) + " is a broken symlink. Restore or replace it in your config manager."
		}
		if config.IsReadOnly(config.WrapReadOnly(path, err)) {
			return "", agents.ReadOnlyKindPermission, output.TildePath(path) + " is read-only. Update it in your config manager, or make it writable."
		}
		return "", agents.ReadOnlyKindUnavailable, output.TildePath(path) + " could not be inspected."
	}
	if IsNetworkPath(resolved) {
		return "", agents.ReadOnlyKindNetworkPath, output.TildePath(path) + " is a network path and cannot be inspected offline."
	}
	return resolved, "", ""
}

func CheckDirWritable(dir string) (bool, string, string) {
	if strings.TrimSpace(dir) == "" {
		return false, agents.ReadOnlyKindUnavailable, "configuration directory is unset"
	}
	if IsNetworkPath(dir) || hasNetworkSymlinkHop(dir) {
		return false, agents.ReadOnlyKindNetworkPath, output.TildePath(dir) + " is a network path and cannot be inspected offline."
	}
	cur := filepath.Clean(dir)
	for {
		if IsNetworkPath(cur) {
			return false, agents.ReadOnlyKindNetworkPath, output.TildePath(cur) + " is a network path and cannot be inspected offline."
		}
		_, err := lstatPath(cur)
		if err == nil {
			break
		}
		if errors.Is(err, fs.ErrNotExist) || isNotDirErr(err) {
			parent := filepath.Dir(cur)
			if parent == cur {
				return false, agents.ReadOnlyKindUnavailable, output.TildePath(dir) + " could not be inspected."
			}
			cur = parent
			continue
		}
		if isSymlinkLoop(err) {
			return false, agents.ReadOnlyKindBrokenSymlink, output.TildePath(cur) + " is a broken symlink. Restore or replace it in your config manager."
		}
		if config.IsReadOnly(config.WrapReadOnly(cur, err)) {
			return false, agents.ReadOnlyKindPermission, output.TildePath(cur) + " is read-only. Update it in your config manager, or make it writable."
		}
		return false, agents.ReadOnlyKindUnavailable, output.TildePath(cur) + " could not be inspected."
	}

	resolved, kind, reason := resolveLocalSymlinks(cur)
	if kind != "" {
		return false, kind, reason
	}
	if isNixStorePath(resolved) {
		return false, agents.ReadOnlyKindNixStore, output.TildePath(cur) + " is managed by Nix (read-only). Update it in your Nix configuration."
	}
	info, err := os.Stat(resolved)
	if err != nil {
		if config.IsReadOnly(config.WrapReadOnly(cur, err)) {
			return false, agents.ReadOnlyKindPermission, output.TildePath(cur) + " is read-only. Update it in your config manager, or make it writable."
		}
		return false, agents.ReadOnlyKindUnavailable, output.TildePath(cur) + " could not be inspected."
	}
	if !info.IsDir() {
		return false, agents.ReadOnlyKindNotADirectory, output.TildePath(cur) + " is not a directory."
	}
	if procinfo.WriteDenied(resolved) || dirSearchDenied(resolved) {
		return false, agents.ReadOnlyKindPermission, output.TildePath(cur) + " is read-only. Update it in your config manager, or make it writable."
	}
	return true, "", ""
}

func CheckFileWritable(path string) (bool, string, string) {
	if strings.TrimSpace(path) == "" {
		return false, agents.ReadOnlyKindUnavailable, "configuration file is unset"
	}
	if IsNetworkPath(path) || hasNetworkSymlinkHop(path) {
		return false, agents.ReadOnlyKindNetworkPath, output.TildePath(path) + " is a network path and cannot be inspected offline."
	}
	clean := filepath.Clean(path)
	_, err := lstatPath(clean)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || isNotDirErr(err) {
			return CheckDirWritable(filepath.Dir(clean))
		}
		if isSymlinkLoop(err) {
			return false, agents.ReadOnlyKindBrokenSymlink, output.TildePath(clean) + " is a broken symlink. Restore or replace it in your config manager."
		}
		if config.IsReadOnly(config.WrapReadOnly(clean, err)) {
			return false, agents.ReadOnlyKindPermission, output.TildePath(clean) + " is read-only. Update it in your config manager, or make it writable."
		}
		return false, agents.ReadOnlyKindUnavailable, output.TildePath(clean) + " could not be inspected."
	}

	resolved, kind, reason := resolveLocalSymlinks(clean)
	if kind != "" {
		return false, kind, reason
	}
	if isNixStorePath(resolved) {
		return false, agents.ReadOnlyKindNixStore, output.TildePath(clean) + " is managed by Nix (read-only). Update it in your Nix configuration."
	}
	info, err := os.Stat(resolved)
	if err != nil {
		if config.IsReadOnly(config.WrapReadOnly(clean, err)) {
			return false, agents.ReadOnlyKindPermission, output.TildePath(clean) + " is read-only. Update it in your config manager, or make it writable."
		}
		return false, agents.ReadOnlyKindUnavailable, output.TildePath(clean) + " could not be inspected."
	}
	if !info.Mode().IsRegular() {
		return false, agents.ReadOnlyKindNotAFile, output.TildePath(clean) + " is not a regular file."
	}
	parentDir := filepath.Dir(resolved)
	if isFileWriteDenied(resolved, info) || procinfo.WriteDenied(parentDir) || dirSearchDenied(parentDir) {
		return false, agents.ReadOnlyKindPermission, output.TildePath(clean) + " is read-only. Update it in your config manager, or make it writable."
	}
	return true, "", ""
}

func ReadSafeFile(path string) ([]byte, string) {
	if strings.TrimSpace(path) == "" {
		return nil, agents.ConfigStatusMissing
	}
	if IsNetworkPath(path) || hasNetworkSymlinkHop(path) {
		return nil, agents.ConfigStatusUnreadable
	}
	f, err := openNonBlocking(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			if _, lerr := lstatPath(path); lerr == nil {
				return nil, agents.ConfigStatusUnreadable
			}
			return nil, agents.ConfigStatusMissing
		}
		return nil, agents.ConfigStatusUnreadable
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, agents.ConfigStatusUnreadable
	}
	if resolved, evalErr := filepath.EvalSymlinks(path); evalErr == nil && IsNetworkPath(resolved) {
		return nil, agents.ConfigStatusUnreadable
	}
	data, err := io.ReadAll(io.LimitReader(f, maxMCPConfigBytes+1))
	if err != nil {
		return nil, agents.ConfigStatusUnreadable
	}
	if len(data) > maxMCPConfigBytes {
		return nil, agents.ConfigStatusTooLarge
	}
	return data, agents.ConfigStatusOK
}
