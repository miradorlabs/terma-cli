package serverkey

import (
	"regexp"
	"strings"
)

var Pattern = regexp.MustCompile(`(?:ter|mir)_srv_[0-9a-f]+`)

func Is(s string) bool { return strings.HasPrefix(s, Display) }

const Display = "ter_srv_"

func Mask(key string) string {
	const keep = 12
	if len(key) <= keep {
		return "…"
	}
	return key[:keep] + "…"
}
