package tooldiscovery

import (
	"bytes"
	"cmp"
	"encoding/json"
	"net/url"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/tailscale/hujson"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

type jsonMCPProbe struct {
	Type      json.RawMessage `json:"type"`
	Transport json.RawMessage `json:"transport"`
	Command   json.RawMessage `json:"command"`
	URL       json.RawMessage `json:"url"`
	ServerURL json.RawMessage `json:"serverUrl"`
	HTTPURL   json.RawMessage `json:"httpUrl"`
}

func DiscoverJSONMCP(path, key string, allowedRoots []string) []agents.MCPServer {
	data, ok := readSafeConfigFile(path, allowedRoots)
	if !ok || len(bytes.TrimSpace(data)) == 0 {
		return []agents.MCPServer{}
	}
	if std, err := hujson.Standardize(data); err == nil {
		data = std
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil {
		return []agents.MCPServer{}
	}
	rawServers, ok := root[key]
	if !ok || len(bytes.TrimSpace(rawServers)) == 0 {
		return []agents.MCPServer{}
	}
	var entries map[string]json.RawMessage
	if err := json.Unmarshal(rawServers, &entries); err != nil {
		return []agents.MCPServer{}
	}
	out := make([]agents.MCPServer, 0, len(entries))
	for rawName, rawEntry := range entries {
		name := strings.TrimSpace(rawName)
		trimmed := bytes.TrimSpace(rawEntry)
		if name == "" || len(trimmed) == 0 || trimmed[0] != '{' {
			continue
		}
		var probe jsonMCPProbe
		if err := json.Unmarshal(trimmed, &probe); err != nil {
			continue
		}
		transport := inferTransport(
			rawJSONString(probe.Type),
			rawJSONString(probe.Transport),
			rawJSONHasCommand(probe.Command),
			rawJSONString(probe.URL),
			rawJSONString(probe.ServerURL),
			rawJSONString(probe.HTTPURL),
		)
		out = append(out, agents.MCPServer{
			Name:      name,
			Transport: transport,
			Managed:   false,
		})
	}
	slices.SortFunc(out, func(x, y agents.MCPServer) int {
		return cmp.Compare(x.Name, y.Name)
	})
	return out
}

func DiscoverTOMLMCP(path string, allowedRoots []string) []agents.MCPServer {
	data, ok := readSafeConfigFile(path, allowedRoots)
	if !ok || len(bytes.TrimSpace(data)) == 0 {
		return []agents.MCPServer{}
	}
	var root map[string]any
	if err := toml.Unmarshal(data, &root); err != nil {
		return []agents.MCPServer{}
	}
	servers, ok := root["mcp_servers"].(map[string]any)
	if !ok {
		return []agents.MCPServer{}
	}
	out := make([]agents.MCPServer, 0, len(servers))
	for rawName, rawEntry := range servers {
		name := strings.TrimSpace(rawName)
		if name == "" {
			continue
		}
		m, ok := rawEntry.(map[string]any)
		if !ok {
			continue
		}
		typ, _ := m["type"].(string)
		tr, _ := m["transport"].(string)
		u, _ := m["url"].(string)
		su, _ := m["server_url"].(string)
		hu, _ := m["http_url"].(string)
		transport := inferTransport(typ, tr, tomlHasCommand(m["command"]), u, su, hu)
		out = append(out, agents.MCPServer{
			Name:      name,
			Transport: transport,
			Managed:   false,
		})
	}
	slices.SortFunc(out, func(x, y agents.MCPServer) int {
		return cmp.Compare(x.Name, y.Name)
	})
	return out
}

func MergeMCP(lists ...[]agents.MCPServer) []agents.MCPServer {
	seen := map[string]agents.MCPServer{}
	for _, list := range lists {
		for _, srv := range list {
			if _, exists := seen[srv.Name]; !exists {
				seen[srv.Name] = srv
			}
		}
	}
	out := make([]agents.MCPServer, 0, len(seen))
	for _, srv := range seen {
		out = append(out, srv)
	}
	slices.SortFunc(out, func(x, y agents.MCPServer) int {
		return cmp.Compare(x.Name, y.Name)
	})
	return out
}

func rawJSONString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return s
}

func rawJSONHasCommand(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strings.TrimSpace(s) != ""
	}
	var arr []string
	if err := json.Unmarshal(raw, &arr); err == nil {
		return len(arr) > 0 && strings.TrimSpace(arr[0]) != ""
	}
	return false
}

func tomlHasCommand(v any) bool {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x) != ""
	case []any:
		if len(x) == 0 {
			return false
		}
		first, ok := x[0].(string)
		return ok && strings.TrimSpace(first) != ""
	default:
		return false
	}
}

func inferTransport(typ, transport string, hasCommand bool, urls ...string) string {
	for _, raw := range []string{typ, transport} {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "stdio", "local":
			return agents.TransportStdio
		case "http", "streamable-http", "streamable_http", "streamablehttp", "remote":
			return agents.TransportHTTP
		case "sse":
			return agents.TransportSSE
		}
	}
	if hasCommand {
		return agents.TransportStdio
	}
	for _, rawURL := range urls {
		trimmed := strings.TrimSpace(rawURL)
		if trimmed == "" {
			continue
		}
		if parsed, err := url.Parse(trimmed); err == nil {
			switch strings.ToLower(parsed.Scheme) {
			case "http", "https":
				if strings.HasSuffix(strings.ToLower(strings.TrimRight(parsed.Path, "/")), "/sse") {
					return agents.TransportSSE
				}
				return agents.TransportHTTP
			}
		} else {
			lower := strings.ToLower(trimmed)
			if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
				return agents.TransportHTTP
			}
		}
	}
	return agents.TransportUnknown
}
