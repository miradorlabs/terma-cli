package e2e

import (
	"cmp"
	"maps"
	"regexp"
	"slices"
	"strings"
)

var (
	shortDigitsRE = regexp.MustCompile(`\d{2,}`)
	randomTokenRE = regexp.MustCompile(`[A-Za-z0-9]+`)
	pathTokenRE   = regexp.MustCompile(`(?:<[a-z-]+>)?(?:/[^\s"'=:;|&()<>]+)+`)
)

func (s TraceScope) normalize(path string) string {
	for _, root := range []string{"/newroot", "/oldroot"} {
		if rest, ok := strings.CutPrefix(path, root+"/"); ok {
			if n := s.normalize("/" + rest); strings.HasPrefix(n, "<") {
				return root + "/" + n
			} else {
				return root + n
			}
		}
	}
	for _, lit := range s.literals() {
		if path == lit || strings.HasPrefix(path, lit+"/") {
			path = s.Replace[lit] + strings.TrimPrefix(path, lit)
			break
		}
	}
	return s.normalizeSegments(MachinePaths(path))
}

func (s TraceScope) literals() []string {
	return slices.DeleteFunc(slices.SortedFunc(maps.Keys(s.Replace), func(a, b string) int { return cmp.Compare(len(b), len(a)) }),
		func(lit string) bool { return lit == "" })
}

func (s TraceScope) normalizeSegments(path string) string {
	segs := strings.Split(path, "/")
	tmp := false
	for i, seg := range segs {
		if seg == "<tmp>" || seg == "tmp" || seg == ".tmp" || seg == "temp" {
			tmp = true
		}
		if strings.HasPrefix(seg, "<") && strings.HasSuffix(seg, ">") && strings.Count(seg, "<") == 1 {
			continue
		}
		for _, lit := range s.literals() {
			if len(lit) < 8 {
				continue
			}
			if slug := nonAlnumRE.ReplaceAllString(lit, "-"); strings.Contains(seg, slug) {
				seg = strings.ReplaceAll(seg, slug, strings.TrimSuffix(s.Replace[lit], ">")+"-slug>")
			}
		}
		if i > 0 && segs[i-1] == "objects" && i > 1 && segs[i-2] == ".git" && gitFanoutRE.MatchString(seg) {
			segs[i] = "<id>"
			continue
		}
		segs[i] = volatileSegment(seg, tmp)
	}
	return strings.Join(segs, "/")
}

var (
	nonAlnumRE  = regexp.MustCompile(`[^A-Za-z0-9]`)
	gitFanoutRE = regexp.MustCompile(`^[0-9a-f]{2}$`)
	tempNameRE  = regexp.MustCompile(`(\.tmp|^tmp\.|\.tmp\.)([A-Za-z0-9]{6,10})$`)
	dashTempRE  = regexp.MustCompile(`-([A-Za-z0-9]{6})$`)
	hexTokenRE  = regexp.MustCompile(`^[0-9a-f]{4,12}$`)
)

func volatileSegment(seg string, inTmp bool) string {
	if seg == "" || seg == "." || seg == ".." {
		return seg
	}
	if digitStemRE.MatchString(seg) {
		return digitStemRE.ReplaceAllString(seg, "<n>$1")
	}
	was := seg
	seg = uuidRE.ReplaceAllString(seg, "<uuid>")
	seg = datetimeRE.ReplaceAllString(seg, "<time>")
	seg = hexRE.ReplaceAllString(seg, "<hash>")
	seg = tempNameRE.ReplaceAllString(seg, "$1<id>")
	if inTmp {
		seg = tmpTokenStemRE.ReplaceAllString(seg, "<id>$1")
	}
	if inTmp {
		seg = dashTempRE.ReplaceAllStringFunc(seg, func(m string) string {
			if mixedToken(m[1:]) || strings.Trim(m[1:], "ABCDEFGHIJKLMNOPQRSTUVWXYZ") == "" {
				return "-<id>"
			}
			return m
		})
	}
	seg = strings.ReplaceAll(seg, "ed25519", "\x00")
	if seg == was && !inTmp && !strings.Contains(seg, ".tmp") && !strings.HasPrefix(seg, "tmp") && !digitsRE.MatchString(seg) {
		return strings.ReplaceAll(seg, "\x00", "ed25519")
	}
	seg = randomTokenRE.ReplaceAllStringFunc(seg, func(tok string) string {
		switch {
		case inTmp && hexTokenRE.MatchString(tok):
			return "<id>"
		case strings.Trim(tok, "0123456789") == "":
			if len(tok) >= 2 {
				return "<n>"
			}
		case len(tok) >= 4 && strings.ContainsAny(tok, "0123456789"), inTmp && len(tok) >= 6 && mixedToken(tok):
			return "<id>"
		}
		return tok
	})
	seg = afterRunValueRE.ReplaceAllString(seg, "$1-<id>")
	return strings.ReplaceAll(seg, "\x00", "ed25519")
}

var installedDirs = []string{"/opt/homebrew/", "/usr/local/Cellar/", "/usr/local/lib/node_modules/", "/usr/local/opt/", "/home/linuxbrew/"}

var mkdtempRE = regexp.MustCompile(`/[^/]*-[A-Za-z0-9]{6}$`)

var tmpTokenStemRE = regexp.MustCompile(`^[a-z0-9]{8,12}(\.[a-z]+)$`)

var afterRunValueRE = regexp.MustCompile(`(<(?:n|id|hash|uuid|time)>)-[A-Za-z0-9]{6}\b`)

var digitStemRE = regexp.MustCompile(`^\d+((?:\.[A-Za-z]+)*)$`)

func mixedToken(tok string) bool {
	lower := strings.IndexFunc(tok, func(r rune) bool { return r >= 'a' && r <= 'z' }) >= 0
	upper := strings.IndexFunc(tok, func(r rune) bool { return r >= 'A' && r <= 'Z' }) >= 0
	digit := strings.ContainsAny(tok, "0123456789")
	return lower && upper || (lower || upper) && digit
}

func (s TraceScope) normalizeArgv(argv []string, exe string, own bool) []string {
	if len(argv) == 0 {
		argv = []string{exe}
	}
	out := make([]string, len(argv))
	for i, a := range argv {
		out[i] = s.normalizeText(a)
		if i > 0 && a != "" && strings.Trim(a, "0123456789") == "" && (own || len(a) >= 4) {
			out[i] = "<n>"
		}
	}
	return out
}

func (s TraceScope) normalizeText(text string) string {
	if len(s.Path) > 1 {
		text = strings.ReplaceAll(text, s.Path, "<path>")
	}
	for _, lit := range s.literals() {
		text = strings.ReplaceAll(text, lit, s.Replace[lit])
	}
	for lit, name := range s.Endpoints {
		text = strings.ReplaceAll(text, lit, name)
	}
	text = MachinePaths(text)
	text = pathTokenRE.ReplaceAllStringFunc(text, s.normalizeSegments)
	text = uuidRE.ReplaceAllString(text, "<uuid>")
	text = heredocTagRE.ReplaceAllString(text, "${1}_<id>")
	return argHexRE.ReplaceAllStringFunc(text, func(tok string) string {
		if strings.ContainsAny(tok, "0123456789") {
			return "<hash>"
		}
		return tok
	})
}

var argHexRE = regexp.MustCompile(`\b[0-9a-f]{8,}\b`)

var heredocTagRE = regexp.MustCompile(`\b([A-Z][A-Z0-9]*(?:_[A-Z0-9]+)*)_[a-z0-9]{6,16}\b`)
