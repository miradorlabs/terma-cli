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
	MCPInstall        *agents.MCPInstallTarget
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
		SkillsInstallDir:     skillsTarget,
		MCPInstall:           spec.MCPInstall,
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
		res := walkSafePath(p)
		if res.status != pathWalkMissing {
			return checkFileWritableWalk(p, res)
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

func checkResolvedDirWritable(resolved, displayPath string) (bool, string, string) {
	display := output.TildePath(displayPath)
	if IsNetworkPath(resolved) {
		return false, agents.ReadOnlyKindNetworkPath, display + " is a network path and cannot be inspected offline."
	}
	if isNixStorePath(resolved) {
		return false, agents.ReadOnlyKindNixStore, display + " is managed by Nix (read-only). Update it in your Nix configuration."
	}
	info, err := os.Stat(resolved)
	if err != nil {
		if config.IsReadOnly(config.WrapReadOnly(displayPath, err)) {
			return false, agents.ReadOnlyKindPermission, display + " is read-only. Update it in your config manager, or make it writable."
		}
		return false, agents.ReadOnlyKindUnavailable, display + " could not be inspected."
	}
	if !info.IsDir() {
		return false, agents.ReadOnlyKindNotADirectory, display + " is not a directory."
	}
	if procinfo.WriteDenied(resolved) || dirSearchDenied(resolved) {
		return false, agents.ReadOnlyKindPermission, display + " is read-only. Update it in your config manager, or make it writable."
	}
	return true, "", ""
}

func CheckDirWritable(dir string) (bool, string, string) {
	if strings.TrimSpace(dir) == "" {
		return false, agents.ReadOnlyKindUnavailable, "configuration directory is unset"
	}
	display := output.TildePath(dir)
	res := walkSafePath(dir)
	switch res.status {
	case pathWalkNetwork:
		return false, agents.ReadOnlyKindNetworkPath, display + " is a network path and cannot be inspected offline."
	case pathWalkBrokenSymlink:
		return false, agents.ReadOnlyKindBrokenSymlink, display + " is a broken symlink. Restore or replace it in your config manager."
	case pathWalkPermission:
		return false, agents.ReadOnlyKindPermission, display + " is read-only. Update it in your config manager, or make it writable."
	case pathWalkNotDir:
		return false, agents.ReadOnlyKindNotADirectory, display + " is not a directory."
	case pathWalkMissing:
		return checkResolvedDirWritable(res.nearestExist, dir)
	case pathWalkOK:
		return checkResolvedDirWritable(res.resolved, dir)
	default:
		return false, agents.ReadOnlyKindUnavailable, display + " could not be inspected."
	}
}

func CheckFileWritable(path string) (bool, string, string) {
	if strings.TrimSpace(path) == "" {
		return false, agents.ReadOnlyKindUnavailable, "configuration file is unset"
	}
	return checkFileWritableWalk(path, walkSafePath(path))
}

func checkFileWritableWalk(path string, res pathWalkResult) (bool, string, string) {
	display := output.TildePath(path)
	switch res.status {
	case pathWalkNetwork:
		return false, agents.ReadOnlyKindNetworkPath, display + " is a network path and cannot be inspected offline."
	case pathWalkBrokenSymlink:
		return false, agents.ReadOnlyKindBrokenSymlink, display + " is a broken symlink. Restore or replace it in your config manager."
	case pathWalkPermission:
		return false, agents.ReadOnlyKindPermission, display + " is read-only. Update it in your config manager, or make it writable."
	case pathWalkNotDir:
		return false, agents.ReadOnlyKindNotADirectory, display + " is not a directory."
	case pathWalkMissing:
		return checkResolvedDirWritable(res.nearestExist, path)
	case pathWalkOK:
		resolved := res.resolved
		if IsNetworkPath(resolved) {
			return false, agents.ReadOnlyKindNetworkPath, display + " is a network path and cannot be inspected offline."
		}
		if isNixStorePath(resolved) {
			return false, agents.ReadOnlyKindNixStore, display + " is managed by Nix (read-only). Update it in your Nix configuration."
		}
		info, err := os.Stat(resolved)
		if err != nil {
			if config.IsReadOnly(config.WrapReadOnly(path, err)) {
				return false, agents.ReadOnlyKindPermission, display + " is read-only. Update it in your config manager, or make it writable."
			}
			return false, agents.ReadOnlyKindUnavailable, display + " could not be inspected."
		}
		if !info.Mode().IsRegular() {
			return false, agents.ReadOnlyKindNotAFile, display + " is not a regular file."
		}
		parentDir := filepath.Dir(resolved)
		if isFileWriteDenied(resolved, info) || procinfo.WriteDenied(parentDir) || dirSearchDenied(parentDir) {
			return false, agents.ReadOnlyKindPermission, display + " is read-only. Update it in your config manager, or make it writable."
		}
		return true, "", ""
	default:
		return false, agents.ReadOnlyKindUnavailable, display + " could not be inspected."
	}
}

func ReadSafeFile(path string) ([]byte, string) {
	if strings.TrimSpace(path) == "" {
		return nil, agents.ConfigStatusMissing
	}
	res := walkSafePath(path)
	switch res.status {
	case pathWalkMissing:
		return nil, agents.ConfigStatusMissing
	case pathWalkOK:
	default:
		return nil, agents.ConfigStatusUnreadable
	}
	if IsNetworkPath(res.resolved) {
		return nil, agents.ConfigStatusUnreadable
	}
	f, err := openNonBlocking(res.resolved)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, agents.ConfigStatusMissing
		}
		return nil, agents.ConfigStatusUnreadable
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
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
