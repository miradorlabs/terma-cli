package notifications

import (
	"slices"
	"time"
)

const maxShown = 64

func Merge(have, add []Notification) []Notification {
	latest := map[string]Notification{}
	for _, n := range slices.Concat(have, add) {
		if n.ID == "" || !n.carries() {
			continue
		}
		if prev, ok := latest[n.Type]; !ok || n.CreatedAt.After(prev.CreatedAt) {
			latest[n.Type] = n
		}
	}
	out := make([]Notification, 0, len(latest))
	for _, n := range latest {
		out = append(out, n)
	}
	slices.SortFunc(out, func(a, b Notification) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return compareStrings(a.Type, b.Type)
	})
	return out
}

func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func (n Notification) carries() bool {
	switch n.Type {
	case TypeSessionScore:
		return n.SessionScore != nil
	case TypeSessionInsights:
		return n.SessionInsights != nil
	case TypePromptInsights:
		return n.PromptInsights != nil
	}
	return false
}

type Delivery struct {
	Model  string
	Person string
	IDs    []string
}

func (d Delivery) Empty() bool { return d.Model == "" && d.Person == "" }

func Take(stateDir string, s Session, o Owner, ch Channels, now time.Time) (Delivery, bool) {
	if !o.valid() || !s.Valid() {
		return Delivery{}, false
	}
	if write(s.path(stateDir, kindSub), Sub{Session: s, Account: o.Account, At: now.UTC()}) != nil {
		return Delivery{}, false
	}
	in, haveInbox := ReadInbox(stateDir, s)
	mine := haveInbox && in.Owner == o
	var shown shownFile
	if !read(s.path(stateDir, kindShown), &shown) {
		var seen []string
		if mine {
			seen = ids(in.Notifications)
		}
		_ = write(s.path(stateDir, kindShown), shownFile{IDs: seen})
		return Delivery{}, false
	}
	if !mine {
		return Delivery{}, false
	}
	var pending []Notification
	for _, n := range in.Notifications {
		if !slices.Contains(shown.IDs, n.ID) {
			pending = append(pending, n)
		}
	}
	d := Render(pending, ch)
	if d.Empty() {
		return Delivery{}, false
	}
	all := append(slices.Clone(shown.IDs), d.IDs...)
	if len(all) > maxShown {
		all = all[len(all)-maxShown:]
	}
	if write(s.path(stateDir, kindShown), shownFile{IDs: all}) != nil {
		return Delivery{}, false
	}
	return d, true
}

func ids(ns []Notification) []string {
	out := make([]string, 0, len(ns))
	for _, n := range ns {
		out = append(out, n.ID)
	}
	return out
}
