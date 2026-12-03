package e2e

import (
	"bytes"
	"encoding/json"
	"maps"
	"regexp"
	"slices"

	"github.com/miradorlabs/terma-cli/e2e/configschema"
)

var claudeSettingsAnchor = []byte("JSON Schema reference for Claude Code settings")

func ClaudeSettingsIn(data []byte) configschema.Options {
	var best configschema.Options
	for i := 0; ; {
		j := bytes.Index(data[i:], claudeSettingsAnchor)
		if j < 0 {
			break
		}
		at := i + j
		i = at + len(claudeSettingsAnchor)
		lo := max(0, at-400)
		start := -1
		for _, key := range [][]byte{[]byte("{$schema:"), []byte(`{"$schema":`)} {
			if k := bytes.LastIndex(data[lo:at], key); k >= 0 && lo+k > start {
				start = lo + k
			}
		}
		if start < 0 {
			continue
		}
		if opts := configschema.FromBundle(data, start); len(opts) > len(best) {
			best = opts
		}
	}
	return best
}

var copilotRegistryRE = regexp.MustCompile(`\[\{"path":"[^"]+","leafKind":"`)

func CopilotSettingsIn(js []byte) configschema.Options {
	var best configschema.Options
	for _, loc := range copilotRegistryRE.FindAllIndex(js, -1) {
		var entries []struct {
			Path        string   `json:"path"`
			LeafKind    string   `json:"leafKind"`
			Description string   `json:"description"`
			Options     []string `json:"options"`
		}
		dec := json.NewDecoder(bytes.NewReader(js[loc[0]:]))
		if dec.Decode(&entries) != nil {
			continue
		}
		opts := configschema.Options{}
		for _, e := range entries {
			o := configschema.Option{Type: copilotKinds[e.LeafKind], Description: e.Description}
			if o.Type == "" {
				o.Type = e.LeafKind
			}
			for _, v := range e.Options {
				o.Enum = append(o.Enum, v)
			}
			opts[e.Path] = o
		}
		if len(opts) > len(best) {
			best = opts
		}
	}
	return best
}

var copilotKinds = map[string]string{"boolean": "boolean", "string": "string", "number": "number", "enum": "string",
	"string-array": "array", "json": "", "record-of-object": "object", "record-of-boolean": "object"}

func JSEnvReadsIn(js []byte, prefixes []string) []string {
	seen := map[string]bool{}
	envName := func(at int) string {
		end := at
		for end < len(js) && (isEnvChar(js[end]) || js[end] >= 'a' && js[end] <= 'z') {
			end++
		}
		if end == at || js[at] >= '0' && js[at] <= '9' {
			return ""
		}
		return string(js[at:end])
	}
	marker := []byte("process.env")
	for i := 0; ; {
		j := bytes.Index(js[i:], marker)
		if j < 0 {
			break
		}
		at := i + j + len(marker)
		i = at
		switch {
		case at+1 < len(js) && js[at] == '.':
			if name := envName(at + 1); name != "" {
				seen[name] = true
			}
		case at+2 < len(js) && js[at] == '[' && (js[at+1] == '"' || js[at+1] == '\'' || js[at+1] == '`'):
			if name := envName(at + 2); name != "" && at+2+len(name) < len(js) && js[at+2+len(name)] == js[at+1] {
				seen[name] = true
			}
		}
	}
	for _, p := range prefixes {
		dotted := []byte("." + p)
		for i := 0; ; {
			j := bytes.Index(js[i:], dotted)
			if j < 0 {
				break
			}
			at := i + j
			i = at + len(dotted)
			if at == 0 || !isJSIdent(js[at-1]) {
				continue
			}
			end := at + 1
			for end < len(js) && isEnvChar(js[end]) {
				end++
			}
			if end < len(js) && isJSIdent(js[end]) {
				continue
			}
			if name := string(js[at+1 : end]); plausibleEnvVar(name, p) {
				seen[name] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

func isEnvChar(c byte) bool { return c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' }

func isJSIdent(c byte) bool {
	return isEnvChar(c) || c >= 'a' && c <= 'z' || c == '$' || c >= 0x80
}
