package cli

import (
	"cmp"
	"fmt"
	"strings"
)

type matchKind[T any] struct {
	noun string
	id   func(T) string
	name func(T) string
}

var organizationKind = matchKind[organization]{
	noun: "organization",
	id:   func(o organization) string { return o.ID },
	name: func(o organization) string { return o.Name },
}

func (k matchKind[T]) labels(items []T) map[string]string {
	counts := map[string]int{}
	for _, item := range items {
		counts[strings.ToLower(k.name(item))]++
	}
	labels := map[string]string{}
	for _, item := range items {
		name, id := k.name(item), k.id(item)
		label := cmp.Or(name, id)
		if name != "" && counts[strings.ToLower(name)] > 1 {
			label = fmt.Sprintf("%s (%s)", name, id)
		}
		labels[id] = label
	}
	return labels
}

const maxListedChoices = 10

func (k matchKind[T]) index(items []T, query string) (int, error) {
	query = strings.TrimSpace(query)
	for i := range items {
		if k.id(items[i]) == query {
			return i, nil
		}
	}
	for i := range items {
		if strings.EqualFold(k.name(items[i]), query) {
			return i, nil
		}
	}

	var matches []int
	lower := strings.ToLower(query)
	for i := range items {
		if strings.HasPrefix(strings.ToLower(k.name(items[i])), lower) {
			matches = append(matches, i)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		labels := k.labels(items)
		names := make([]string, 0, len(items))
		for _, item := range items {
			names = append(names, labels[k.id(item)])
		}
		if len(names) > maxListedChoices {
			names = append(names[:maxListedChoices], fmt.Sprintf("and %d more", len(items)-maxListedChoices))
		}
		if len(names) == 0 {
			return -1, noMatchError(fmt.Sprintf("no %s matches %q, and you have none", k.noun, query))
		}
		return -1, noMatchError(fmt.Sprintf("no %s matches %q — yours: %s", k.noun, query, strings.Join(names, ", ")))
	default:
		names := make([]string, len(matches))
		for i, m := range matches {
			names[i] = k.name(items[m])
		}
		return -1, fmt.Errorf("%q matches several %ss (%s) — use the full name or the id", query, k.noun, strings.Join(names, ", "))
	}
}

type noMatchError string

func (e noMatchError) Error() string { return string(e) }

func (k matchKind[T]) match(items []T, query string) (*T, error) {
	i, err := k.index(items, query)
	if err != nil {
		return nil, err
	}
	return &items[i], nil
}
