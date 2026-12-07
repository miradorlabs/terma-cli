package agents

import (
	"cmp"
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
	if expectedSkillName != "" && strings.TrimSpace(meta.SkillName) != "" {
		if !strings.EqualFold(strings.TrimSpace(meta.SkillName), expectedSkillName) {
			return false
		}
	}
	return true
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

type AgentTools struct {
	Name                 string      `json:"name"`
	SkillsWritable       bool        `json:"skills_writable"`
	SkillsReadOnlyKind   string      `json:"skills_read_only_kind"`
	SkillsReadOnlyReason string      `json:"skills_read_only_reason"`
	MCPWritable          bool        `json:"mcp_writable"`
	MCPReadOnlyKind      string      `json:"mcp_read_only_kind"`
	MCPReadOnlyReason    string      `json:"mcp_read_only_reason"`
	ConfigStatus         string      `json:"config_status"`
	Skills               []Skill     `json:"skills"`
	MCPServers           []MCPServer `json:"mcp_servers"`
	SkillsInstallDir     string      `json:"-"`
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
