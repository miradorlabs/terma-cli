package agents

import (
	"cmp"
	"slices"
)

const (
	TransportStdio   = "stdio"
	TransportHTTP    = "http"
	TransportSSE     = "sse"
	TransportUnknown = "unknown"
)

type Skill struct {
	Name           string `json:"name"`
	Path           string `json:"path"`
	Managed        bool   `json:"managed"`
	SkillVersionID string `json:"skill_version_id"`
}

type MCPServer struct {
	Name      string `json:"name"`
	Transport string `json:"transport"`
	Managed   bool   `json:"managed"`
}

type AgentTools struct {
	Name           string      `json:"name"`
	Writable       bool        `json:"writable"`
	ReadOnlyReason string      `json:"read_only_reason"`
	Skills         []Skill     `json:"skills"`
	MCPServers     []MCPServer `json:"mcp_servers"`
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
