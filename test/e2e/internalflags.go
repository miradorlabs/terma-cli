package e2e

import (
	"bytes"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/e2e/refdiff"
)

var internalFlagPrefixes = map[string]string{"claude": "tengu_"}

var codename = regexp.MustCompile(`^[a-z]{3,14}_[a-z]{3,12}$`)

func InternalFlagsOf(harness string, data []byte) (names []string, stems string) {
	return InternalFlagsIn(data, internalFlagPrefixes[agentOf(harness)])
}

func InternalFlagsIn(data []byte, prefix string) (names []string, stems string) {
	if prefix == "" {
		return nil, ""
	}
	p := []byte(prefix)
	isName := func(c byte) bool { return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' }
	sure, seen := map[string]bool{}, map[string]bool{}
	for i := 0; ; {
		j := bytes.Index(data[i:], p)
		if j < 0 {
			break
		}
		start := i + j + len(p)
		end := start
		for end < len(data) && isName(data[end]) && !bytes.HasPrefix(data[end:], p) {
			end++
		}
		i = end
		rest := string(data[start:end])
		stem := refdiff.FlagStem(prefix + rest)
		if stem == "" {
			continue
		}
		seen[strings.TrimPrefix(stem, prefix)] = true
		if codename.MatchString(rest) && bytes.HasPrefix(data[end:], p) {
			sure[prefix+rest] = true
		}
	}
	return slices.Sorted(maps.Keys(sure)), strings.Join(slices.Sorted(maps.Keys(seen)), " ")
}
