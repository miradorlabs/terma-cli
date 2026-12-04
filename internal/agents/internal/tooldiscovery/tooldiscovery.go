package tooldiscovery

import (
	"io"
	"io/fs"
	"runtime"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/procinfo"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

const maxMCPConfigBytes = 10 << 20

var checkDirWriteDenied = procinfo.DirWriteDenied

type JSONMCPSource struct {
	Path          string
	Key           string
	ExclusiveKeys []string
}

type Spec struct {
	Agent       string
	ConfigDir   string
	WritableDir string
	ExtraRoots  []string
	SkillsDirs  []string
	JSONMCP     []JSONMCPSource
	TOMLMCP     []string
	ResolveErr  error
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
	if IsNetworkPath(spec.ConfigDir) {
		return agents.AgentTools{
			Name:           spec.Agent,
			Writable:       false,
			ReadOnlyReason: output.TildePath(spec.ConfigDir) + " is a network path and cannot be inspected offline.",
			Skills:         []agents.Skill{},
			MCPServers:     []agents.MCPServer{},
		}
	}
	roots := AllowedRoots(spec.ExtraRoots...)
	defer roots.Close()
	writableDir := spec.WritableDir
	if writableDir == "" && len(spec.SkillsDirs) > 0 {
		writableDir = spec.SkillsDirs[0]
	}
	writable, reason := CheckDirWritable(writableDir, roots)
	skills := DiscoverSkills(spec.SkillsDirs, roots)

	mcpLists := make([][]agents.MCPServer, 0, len(spec.JSONMCP)+len(spec.TOMLMCP))
	for _, src := range spec.JSONMCP {
		if src.Path == "" {
			continue
		}
		if len(src.ExclusiveKeys) > 0 {
			mcpLists = append(mcpLists, DiscoverJSONMCPExclusive(src.Path, src.ExclusiveKeys, roots))
			continue
		}
		if src.Key == "" {
			continue
		}
		mcpLists = append(mcpLists, DiscoverJSONMCP(src.Path, src.Key, roots))
	}
	for _, path := range spec.TOMLMCP {
		if path == "" {
			continue
		}
		mcpLists = append(mcpLists, DiscoverTOMLMCP(path, roots))
	}

	return agents.AgentTools{
		Name:           spec.Agent,
		Writable:       writable,
		ReadOnlyReason: reason,
		Skills:         skills,
		MCPServers:     MergeMCP(mcpLists...),
	}
}

func CheckDirWritable(dir string, roots *RootSet) (bool, string) {
	if strings.TrimSpace(dir) == "" {
		return false, "configuration directory is unset"
	}
	if IsNetworkPath(dir) {
		return false, output.TildePath(dir) + " is a network path and cannot be inspected offline."
	}
	res, err := resolvePath(dir, roots, true)
	if res.escaped {
		return false, output.TildePath(dir) + " points outside trusted configuration directories."
	}
	if res.brokenSymlink {
		target := res.logicalTarget
		if target == "" {
			target = dir
		}
		return false, output.TildePath(target) + " is a broken symlink. Restore or replace it in your config manager."
	}
	if err != nil {
		target := res.logicalTarget
		if target == "" {
			target = dir
		}
		if config.IsReadOnly(config.WrapReadOnly(target, err)) {
			return false, output.TildePath(target) + " is read-only. Update it in your config manager, or make it writable."
		}
		return false, output.TildePath(target) + " could not be inspected."
	}
	logical := res.logicalTarget
	if logical == "" {
		logical = dir
	}
	if res.readOnly || procinfo.IsNixStorePath(res.absTarget) {
		return false, output.TildePath(logical) + " is managed by Nix (read-only). Update it in your Nix configuration."
	}
	if !res.info.IsDir() {
		return false, output.TildePath(logical) + " is not a directory."
	}
	dirFile, openErr := openNonBlocking(res.root, res.rel)
	if openErr != nil {
		if config.IsReadOnly(config.WrapReadOnly(logical, openErr)) {
			return false, output.TildePath(logical) + " is read-only. Update it in your config manager, or make it writable."
		}
		return false, output.TildePath(logical) + " could not be inspected."
	}
	defer func() { _ = dirFile.Close() }()
	st, statErr := dirFile.Stat()
	if statErr != nil {
		return false, output.TildePath(logical) + " could not be inspected."
	}
	if !st.IsDir() {
		return false, output.TildePath(logical) + " is not a directory."
	}
	if hasNoWriteOrSearchBits(st) {
		return false, output.TildePath(logical) + " is read-only. Update it in your config manager, or make it writable."
	}
	denied, checkErr := checkDirWriteDenied(dirFile)
	if checkErr != nil {
		return false, output.TildePath(logical) + " could not be inspected."
	}
	if denied {
		return false, output.TildePath(logical) + " is read-only. Update it in your config manager, or make it writable."
	}
	return true, ""
}

func hasNoWriteOrSearchBits(info fs.FileInfo) bool {
	if runtime.GOOS == "windows" {
		return false
	}
	return info.Mode()&0o222 == 0 || info.Mode()&0o111 == 0
}

func readSafeConfigFile(path string, roots *RootSet) ([]byte, bool) {
	if strings.TrimSpace(path) == "" || IsNetworkPath(path) {
		return nil, false
	}
	res, err := resolvePath(path, roots, false)
	if err != nil || !res.exists || res.escaped || res.brokenSymlink {
		return nil, false
	}
	f, err := openNonBlocking(res.root, res.rel)
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, false
	}
	data, err := io.ReadAll(io.LimitReader(f, maxMCPConfigBytes+1))
	if err != nil || len(data) > maxMCPConfigBytes {
		return nil, false
	}
	return data, true
}
