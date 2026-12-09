package agents

import (
	"cmp"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	TransportStdio   = "stdio"
	TransportHTTP    = "http"
	TransportSSE     = "sse"
	TransportUnknown = "unknown"
)

const (
	ReadOnlyKindNixStore      = "nix_store"
	ReadOnlyKindPermission    = "permission"
	ReadOnlyKindBrokenSymlink = "broken_symlink"
	ReadOnlyKindNotADirectory = "not_a_directory"
	ReadOnlyKindNotAFile      = "not_a_file"
	ReadOnlyKindNetworkPath   = "network_path"
	ReadOnlyKindUnavailable   = "unavailable"
)

const (
	ConfigStatusOK         = "ok"
	ConfigStatusMissing    = "missing"
	ConfigStatusMalformed  = "malformed"
	ConfigStatusUnreadable = "unreadable"
	ConfigStatusTooLarge   = "too_large"
)

const (
	ManagedSkillMetadataFile     = ".terma-managed.json"
	ManagedSkillTempPrefix       = ".terma-skill-"
	ManagedSkillMetadataVersion  = 1
	ManagedSkillMetadataMaxBytes = 64 * 1024
)

type ManagedSkillMetadata struct {
	SchemaVersion  int    `json:"schema_version"`
	SourceURL      string `json:"source_url"`
	SkillName      string `json:"skill_name"`
	SkillVersionID string `json:"skill_version_id"`
	InstalledAt    string `json:"installed_at"`
	CommitSHA      string `json:"commit_sha,omitempty"`
	ContentSHA256  string `json:"content_sha256,omitempty"`
}

func ValidateManagedSkillMetadata(meta ManagedSkillMetadata, expectedSkillName string) bool {
	if meta.SchemaVersion != ManagedSkillMetadataVersion {
		return false
	}
	if expectedSkillName != "" && !strings.EqualFold(strings.TrimSpace(meta.SkillName), expectedSkillName) {
		return false
	}
	return true
}

func ParseManagedSkillMetadata(data []byte, expectedSkillName string) (ManagedSkillMetadata, bool) {
	if len(data) > ManagedSkillMetadataMaxBytes {
		return ManagedSkillMetadata{}, false
	}
	var meta ManagedSkillMetadata
	if err := json.Unmarshal(data, &meta); err != nil {
		return ManagedSkillMetadata{}, false
	}
	if !ValidateManagedSkillMetadata(meta, expectedSkillName) {
		return ManagedSkillMetadata{}, false
	}
	return meta, true
}

func ReadManagedSkillMetadata(dir, expectedSkillName string) (ManagedSkillMetadata, bool) {
	metaPath := filepath.Join(dir, ManagedSkillMetadataFile)
	info, err := os.Lstat(metaPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() > ManagedSkillMetadataMaxBytes {
		return ManagedSkillMetadata{}, false
	}
	f, err := os.Open(metaPath)
	if err != nil {
		return ManagedSkillMetadata{}, false
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || !os.SameFile(info, fi) || fi.Size() > ManagedSkillMetadataMaxBytes {
		return ManagedSkillMetadata{}, false
	}
	data, err := io.ReadAll(io.LimitReader(f, ManagedSkillMetadataMaxBytes+1))
	if err != nil || len(data) > ManagedSkillMetadataMaxBytes {
		return ManagedSkillMetadata{}, false
	}
	return ParseManagedSkillMetadata(data, expectedSkillName)
}

type Skill struct {
	Name           string `json:"name"`
	Path           string `json:"path"`
	Managed        bool   `json:"managed"`
	SkillVersionID string `json:"skill_version_id"`
}

type MCPServer struct {
	Name      string `json:"name"`
	Transport string `json:"transport"`
	Source    string `json:"source"`
	Writable  bool   `json:"writable"`
	Managed   bool   `json:"managed"`
}

const (
	MCPInstallFormatJSON = "json"
	MCPInstallFormatTOML = "toml"
)

type MCPInstallTarget struct {
	Path       string
	OtherPaths []string
	Format     string
	Keys       []string
	NestedKey  string
	URLField   string
	Extra      map[string]any
	SignIn     string
}

type AgentTools struct {
	Name                 string            `json:"name"`
	SkillsWritable       bool              `json:"skills_writable"`
	SkillsReadOnlyKind   string            `json:"skills_read_only_kind"`
	SkillsReadOnlyReason string            `json:"skills_read_only_reason"`
	MCPWritable          bool              `json:"mcp_writable"`
	MCPReadOnlyKind      string            `json:"mcp_read_only_kind"`
	MCPReadOnlyReason    string            `json:"mcp_read_only_reason"`
	ConfigStatus         string            `json:"config_status"`
	Skills               []Skill           `json:"skills"`
	MCPServers           []MCPServer       `json:"mcp_servers"`
	SkillsInstallDir     string            `json:"-"`
	MCPInstall           *MCPInstallTarget `json:"-"`
}

type ToolsInspector interface {
	Agent
	DiscoverTools() AgentTools
}

func (r *Registry) DiscoverTools() []AgentTools {
	supported := r.Supported()
	out := make([]AgentTools, 0, len(supported))
	for _, a := range supported {
		ti, ok := a.(ToolsInspector)
		if !ok {
			continue
		}
		at := ti.DiscoverTools()
		at.Name = a.Name()
		if at.Skills == nil {
			at.Skills = []Skill{}
		}
		if at.MCPServers == nil {
			at.MCPServers = []MCPServer{}
		}
		slices.SortFunc(at.Skills, func(x, y Skill) int {
			if c := cmp.Compare(x.Name, y.Name); c != 0 {
				return c
			}
			return cmp.Compare(x.Path, y.Path)
		})
		slices.SortFunc(at.MCPServers, func(x, y MCPServer) int {
			return cmp.Compare(x.Name, y.Name)
		})
		out = append(out, at)
	}
	slices.SortFunc(out, func(x, y AgentTools) int {
		return cmp.Compare(x.Name, y.Name)
	})
	return out
}
