package hookmgr

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/tailscale/hujson"
)

func TermaPaths(data []byte) []string {
	std, err := hujson.Standardize(data)
	if err != nil {
		return nil
	}
	var doc any
	if json.Unmarshal(std, &doc) != nil {
		return nil
	}
	var paths []string
	seen := map[string]bool{}
	var walk func(v any)
	walk = func(v any) {
		switch t := v.(type) {
		case string:
			if p, _, _, ok := parseUserHookCommand(strings.TrimSpace(t)); ok {
				if !seen[p] {
					seen[p] = true
					paths = append(paths, p)
				}
			}
		case []any:
			for _, e := range t {
				walk(e)
			}
		case map[string]any:
			keys := make([]string, 0, len(t))
			for k := range t {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for _, k := range keys {
				walk(t[k])
			}
		}
	}
	walk(doc)
	return paths
}
