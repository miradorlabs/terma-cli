package refdiff

import (
	"regexp"
	"strings"
)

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
			key := Steady(k)
			if _, seen := out[key]; !seen {
				out[key] = steadyTree(x[k])
			}
		}
		return out
	}
	return v
}
