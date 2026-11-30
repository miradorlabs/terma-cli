package config

import (
	"strings"

	"github.com/miradorlabs/terma-cli/internal/gitx"
)

func Normalize(s string) string {
	id := readRepository(s)
	if readRepository(id) != id {
		return ""
	}
	return id
}

func readRepository(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	id := gitx.RepositoryID(s)
	if id == "" && !strings.Contains(s, "://") {
		id = gitx.RepositoryID("https://" + s)
	}
	return id
}

func segments(key string) int {
	if key == "" {
		return 0
	}
	parts := strings.Split(key, "/")
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return 0
		}
	}
	return len(parts)
}

func Reinterpreted(raw string) bool {
	if _, rest, ok := strings.Cut(raw, "://"); ok {
		raw = rest
	}
	return strings.Contains(raw, "//") || strings.ContainsAny(raw, "?#%")
}

func IsRepositoryKey(key string) bool { return segments(key) >= 3 && !strings.Contains(key, "*") }

func IsOwnerKey(key string) bool { return segments(key) == 2 && !strings.Contains(key, "*") }

func owner(repo string) string {
	host, rest, _ := strings.Cut(repo, "/")
	name, _, _ := strings.Cut(rest, "/")
	return host + "/" + name
}

func Owner(repo string) string {
	repo = Normalize(repo)
	if !IsRepositoryKey(repo) {
		return ""
	}
	return owner(repo)
}

type Entry struct {
	Raw      string
	key      string
	fixed    int
	wildcard bool
}

func ParseEntry(raw string, wildcards bool) (Entry, bool) {
	if Reinterpreted(raw) {
		return Entry{}, false
	}
	norm := Normalize(raw)
	if prefix, ok := strings.CutSuffix(norm, "/*"); wildcards && ok {
		if n := segments(prefix); n >= 2 && !strings.Contains(prefix, "*") && strings.HasSuffix(strings.TrimSpace(raw), "/*") {
			return Entry{Raw: raw, key: prefix, fixed: n, wildcard: true}, true
		}
		return Entry{}, false
	}
	n := segments(norm)
	if n < 3 || wildcards && strings.Contains(norm, "*") {
		return Entry{}, false
	}
	return Entry{Raw: raw, key: norm, fixed: n}, true
}

func (e Entry) Matches(repo string) bool {
	repo = Normalize(repo)
	return IsRepositoryKey(repo) && e.matches(repo)
}

func (e Entry) matches(repo string) bool {
	if !e.wildcard {
		return repo == e.key
	}
	return strings.HasPrefix(repo, e.key+"/")
}

func (e Entry) Overlaps(o Entry) bool {
	return e.key == o.key && e.wildcard == o.wildcard || e.covers(o) || o.covers(e)
}

func (e Entry) Contains(o Entry) bool {
	return e.key == o.key && e.wildcard == o.wildcard || e.covers(o)
}

func (e Entry) covers(o Entry) bool { return e.wildcard && strings.HasPrefix(o.key, e.key+"/") }

func (e Entry) Wildcard() bool { return e.wildcard }

func (e Entry) Key() string {
	if e.wildcard {
		return owner(e.key)
	}
	return e.key
}

func (e Entry) Fixed() int { return e.fixed }
