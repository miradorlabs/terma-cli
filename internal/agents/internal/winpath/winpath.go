package winpath

import "strings"

func StripExtended(p string) string {
	switch {
	case len(p) >= 8 && strings.EqualFold(p[:8], `\\?\UNC\`):
		return `\\` + p[8:]
	case len(p) >= 8 && strings.EqualFold(p[:8], `//?/UNC/`):
		return `//` + p[8:]
	case strings.HasPrefix(p, `\\?\`) || strings.HasPrefix(p, `//?/`):
		return p[4:]
	}
	return p
}
