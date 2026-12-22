package refdiff

import (
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
)

const RoleBoth = "both"

var perRun = []struct {
	hint string
	re   *regexp.Regexp
	with string
}{
	{"/<uuid>", regexp.MustCompile(`/20\d{2}/\d{2}/\d{2}/<uuid>`), "/<date>/<uuid>"},
	{" 20", regexp.MustCompile(`\b(?:Mon|Tue|Wed|Thu|Fri|Sat|Sun),? (?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec) \d{1,2},? 20\d{2}\b`), "<date>"},
	{"pasted_content id=", regexp.MustCompile(`(</?pasted_content id=")[0-9a-f]+"`), `${1}<id>"`},
	{"snapshot-", regexp.MustCompile(`\b(snapshot-(?:bash|zsh|sh)-)[a-z]{12}\b`), "${1}<id>"},
	{`"pid":`, regexp.MustCompile(`"pid":\d+`), `"pid":<n>`},
	{"sentry-release=", regexp.MustCompile(`(sentry-release=[^,@%\s]*(?:@|%40))[\w.+-]+`), "${1}<version>"},
	{"<tmp>", regexp.MustCompile(`<tmp>\s+[\w.-]*\d{8,}/\d{3}\b`), "<tmp>"},
}

func Steady(s string) string {
	for _, p := range perRun {
		if strings.Contains(s, p.hint) {
			s = p.re.ReplaceAllString(s, p.with)
		}
	}
	return s
}

func steadyTree(v any) any {
	switch x := v.(type) {
	case string:
		return Steady(x)
	case []any:
		for i := range x {
			x[i] = steadyTree(x[i])
		}
	case map[string]any:
		out := make(map[string]any, len(x))
		for _, k := range sortedKeys(keysOf(x)) {
			key, val := Steady(k), steadyTree(x[k])
			prev, seen := out[key]
			_, was := prev.(map[string]any)
			_, is := val.(map[string]any)
			switch {
			case !seen:
				out[key] = val
			case was && is:
				out[key] = MergeObserved(key, prev, val)
			case !reflect.DeepEqual(prev, val):
				out[k] = val
			}
		}
		return out
	}
	return v
}

func MergeObserved(key string, a, b any) any {
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok {
			return a
		}
		keys := make([]string, 0, len(y))
		for k := range y {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if prev, ok := x[k]; ok {
				x[k] = MergeObserved(k, prev, y[k])
			} else {
				x[k] = y[k]
			}
		}
		return x
	case []any:
		y, _ := b.([]any)
		for _, item := range y {
			if !slices.ContainsFunc(x, func(have any) bool { return reflect.DeepEqual(have, item) }) {
				x = append(x, item)
			}
		}
		return x
	case float64:
		if y, ok := b.(float64); ok && key == "count" {
			return x + y
		}
	case string:
		if y, ok := b.(string); ok && key == "role" && x != y {
			return RoleBoth
		}
	}
	return a
}
