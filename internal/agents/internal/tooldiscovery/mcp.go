package tooldiscovery

import (
	"bytes"
	"cmp"
	"encoding/json"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/tailscale/hujson"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

const (
	maxJSONNestingDepth = 256
	maxMCPServerNameLen = 128
)

type jsonMCPProbe struct {
	Type      json.RawMessage `json:"type"`
	Transport json.RawMessage `json:"transport"`
	Command   json.RawMessage `json:"command"`
	URL       json.RawMessage `json:"url"`
	ServerURL json.RawMessage `json:"serverUrl"`
	HTTPURL   json.RawMessage `json:"httpUrl"`
}

func ReadSafeJSONFile(path string, extraRoots ...string) ([]byte, bool) {
	roots := AllowedRoots(extraRoots...)
	defer roots.Close()
	data, ok := readSafeConfigFile(path, roots)
	if !ok || len(bytes.TrimSpace(data)) == 0 {
		return nil, false
	}
	if exceedsJSONNestingDepth(data, maxJSONNestingDepth) {
		return nil, false
	}
	if std, err := hujson.Standardize(data); err == nil {
		data = std
	}
	return data, true
}

func parseJSONMCPObject(path string, roots *RootSet) (map[string]json.RawMessage, bool) {
	data, ok := readSafeConfigFile(path, roots)
	if !ok || len(bytes.TrimSpace(data)) == 0 {
		return nil, false
	}
	if exceedsJSONNestingDepth(data, maxJSONNestingDepth) {
		return nil, false
	}
	if std, err := hujson.Standardize(data); err == nil {
		data = std
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, false
	}
	return root, true
}

func DiscoverJSONMCP(path, key string, roots *RootSet) []agents.MCPServer {
	root, ok := parseJSONMCPObject(path, roots)
	if !ok {
		return []agents.MCPServer{}
	}
	rawServers, ok := root[key]
	if !ok || len(bytes.TrimSpace(rawServers)) == 0 {
		return []agents.MCPServer{}
	}
	return parseJSONMCPEntries(rawServers)
}

func DiscoverJSONMCPExclusive(path string, keys []string, roots *RootSet) []agents.MCPServer {
	root, ok := parseJSONMCPObject(path, roots)
	if !ok {
		return []agents.MCPServer{}
	}
	var rawServers json.RawMessage
	matches := 0
	for _, key := range keys {
		if raw, exists := root[key]; exists {
			matches++
			rawServers = raw
		}
	}
	if matches != 1 || len(bytes.TrimSpace(rawServers)) == 0 {
		return []agents.MCPServer{}
	}
	return parseJSONMCPEntries(rawServers)
}

func parseJSONMCPEntries(rawServers json.RawMessage) []agents.MCPServer {
	var entries map[string]json.RawMessage
	if err := json.Unmarshal(rawServers, &entries); err != nil {
		return []agents.MCPServer{}
	}
	keys := slices.Sorted(maps.Keys(entries))
	out := make([]agents.MCPServer, 0, len(keys))
	for _, rawName := range keys {
		if !isSafeMCPServerName(rawName) {
			continue
		}
		trimmed := bytes.TrimSpace(entries[rawName])
		if len(trimmed) == 0 || trimmed[0] != '{' {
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
			Name:      rawName,
			Transport: transport,
			Managed:   false,
		})
	}
	return out
}

func DiscoverTOMLMCP(path string, roots *RootSet) []agents.MCPServer {
	data, ok := readSafeConfigFile(path, roots)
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
	keys := slices.Sorted(maps.Keys(servers))
	out := make([]agents.MCPServer, 0, len(keys))
	for _, rawName := range keys {
		if !isSafeMCPServerName(rawName) {
			continue
		}
		m, ok := servers[rawName].(map[string]any)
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
			Name:      rawName,
			Transport: transport,
			Managed:   false,
		})
	}
	return out
}

func MergeMCP(lists ...[]agents.MCPServer) []agents.MCPServer {
	seen := map[string]agents.MCPServer{}
	for _, list := range lists {
		for _, srv := range list {
			if !isSafeMCPServerName(srv.Name) {
				continue
			}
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

func isSafeMCPServerName(name string) bool {
	if len(name) == 0 || len(name) > maxMCPServerNameLen || name == "." || name == ".." {
		return false
	}
	for i := range len(name) {
		b := name[i]
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_' || b == '.' {
			continue
		}
		return false
	}
	return true
}

func exceedsJSONNestingDepth(data []byte, maxDepth int) bool {
	depth := 0
	inString := false
	inLineComment := false
	inBlockComment := false
	for i := 0; i < len(data); i++ {
		b := data[i]
		switch {
		case inLineComment:
			if b == '\n' {
				inLineComment = false
			}
		case inBlockComment:
			if b == '*' && i+1 < len(data) && data[i+1] == '/' {
				inBlockComment = false
				i++
			}
		case inString:
			switch b {
			case '\\':
				i++
			case '"':
				inString = false
			}
		default:
			switch b {
			case '"':
				inString = true
			case '/':
				if i+1 < len(data) {
					switch data[i+1] {
					case '/':
						inLineComment = true
						i++
					case '*':
						inBlockComment = true
						i++
					}
				}
			case '{', '[':
				depth++
				if depth > maxDepth {
					return true
				}
			case '}', ']':
				if depth > 0 {
					depth--
				}
			}
		}
	}
	return false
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
