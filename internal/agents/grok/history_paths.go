package grok

import (
	"encoding/json"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/gitx"
)

func grokRepoURL(raw json.RawMessage) (string, bool) {
	if raw == nil {
		return "", true
	}
	var remotes []string
	verified := json.Unmarshal(raw, &remotes) == nil
	if remotes == nil {
		return "", false
	}
	first, firstID := "", ""
	for _, r := range remotes {
		id := gitx.RepositoryID(r)
		if config.Owner(id) == "" {
			verified = false
			continue
		}
		switch {
		case firstID == "":
			first, firstID = r, id
		case !strings.EqualFold(id, firstID):
			return "", false
		}
	}
	return first, verified
}

func resolveGrokPath(home, base, raw string) (string, bool) {
	s := raw
	switch {
	case strings.ContainsRune(s, 0) || strings.ContainsRune(base, 0):
		return "", false
	case strings.HasPrefix(s, "file://"):
		var ok bool
		if s, ok = grokFileURL(s); !ok {
			return "", false
		}
	case s == "~":
		s = home
	case strings.HasPrefix(s, "~/") || filepath.Separator == '\\' && strings.HasPrefix(s, `~\`):
		if home == "" {
			return "", false
		}
		s = home + s[1:]
	case strings.HasPrefix(s, "~"):
		return "", false
	}
	if s == "" {
		return "", false
	}
	if !filepath.IsAbs(s) {
		if base == "" || !filepath.IsAbs(base) {
			return "", false
		}
		s = base + string(filepath.Separator) + s
	}
	return filepath.Clean(s), true
}

func grokFileURL(s string) (string, bool) {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "file" || u.Host != "" && u.Host != "localhost" || u.Opaque != "" {
		return "", false
	}
	if strings.Contains(strings.ToLower(u.EscapedPath()), "%2f") || !strings.HasPrefix(u.Path, "/") {
		return "", false
	}
	return windowsDrivePath(u.Path, filepath.Separator == '\\'), true
}

func windowsDrivePath(p string, windows bool) string {
	if windows && len(p) >= 4 && p[0] == '/' && p[2] == ':' && p[3] == '/' && ('a' <= p[1]|0x20 && p[1]|0x20 <= 'z') {
		return filepath.FromSlash(p[1:])
	}
	return p
}

var grokPathKeys = []string{"target_file", "file_path", "path", "files", "paths"}

func explicitPaths(t *grokTool) []string {
	out := slices.Clone(t.locations)
	for _, raw := range []json.RawMessage{t.input, t.xaiInput} {
		var args map[string]json.RawMessage
		if len(raw) == 0 || json.Unmarshal(raw, &args) != nil {
			continue
		}
		for _, key := range grokPathKeys {
			var one string
			var many []string
			switch v := args[key]; {
			case json.Unmarshal(v, &one) == nil:
				many = []string{one}
			case json.Unmarshal(v, &many) != nil:
				continue
			}
			for _, p := range many {
				if p != "" && !slices.Contains(out, p) {
					out = append(out, p)
				}
			}
		}
	}
	return out
}

func targetKey(abs string) string {
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return filepath.Clean(abs)
}
