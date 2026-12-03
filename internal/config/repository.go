package config

import "slices"

type Repository struct {
	Origin string `json:"origin,omitempty"`
}

func (p Policy) Admits(r Repository) bool {
	if p.Global() {
		return true
	}
	repo := Normalize(r.Origin)
	return IsRepositoryKey(repo) && slices.ContainsFunc(p.Repositories, func(raw string) bool {
		e, ok := ParseEntry(raw, p.Wildcards)
		return ok && e.matches(repo)
	})
}

func (p Policy) AdmitsNone() bool {
	if !p.Validated() {
		return true
	}
	return !p.Global() && !slices.ContainsFunc(p.Repositories, func(raw string) bool {
		e, ok := ParseEntry(raw, p.Wildcards)
		return ok && (e.Wildcard() || IsRepositoryKey(e.Key()))
	})
}
