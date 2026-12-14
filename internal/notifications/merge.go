package notifications

import (
	"cmp"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"slices"
	"time"

	"github.com/miradorlabs/terma-cli/internal/flock"
)

func Merge(have, add []Notification, open func(id string) bool) []Notification {
	latest := map[string]Notification{}
	all := map[string]Notification{}
	for _, n := range slices.Concat(have, add) {
		if n.ID == "" || !n.carries() {
			continue
		}
		all[n.ID] = n
		if prev, ok := latest[n.Type]; !ok || !n.CreatedAt.Before(prev.CreatedAt) {
			latest[n.Type] = n
		}
	}
	out := make([]Notification, 0, len(latest))
	for _, n := range all {
		if latest[n.Type].ID == n.ID || n.Type == TypeSessionInsights && open != nil && open(n.ID) {
			out = append(out, n)
		}
	}
	slices.SortFunc(out, func(a, b Notification) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Type, b.Type); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out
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
	Context string
	IDs     []string
	Welcome bool
}

func (d Delivery) Empty() bool { return d.Context == "" }

func Take(stateDir string, s Session, o Owner, now time.Time) (Delivery, bool) {
	return take(stateDir, s, o, now, ReadMute(stateDir))
}

func Drop(stateDir string, s Session, o Owner, now time.Time) {
	take(stateDir, s, o, now, Mute{Forever: true})
}

func take(stateDir string, s Session, o Owner, now time.Time, m Mute) (Delivery, bool) {
	if !o.valid() || !s.Valid() || !Enabled(stateDir) {
		return Delivery{}, false
	}
	if write(s.subPath(stateDir), Sub{Session: s, Account: o.Account, At: now.UTC()}) != nil {
		return Delivery{}, false
	}
	shownPath := s.path(stateDir, o, kindShown)
	unlock, err := flock.TryLock(shownPath + ".lock")
	if err != nil {
		return Delivery{}, false
	}
	defer unlock()
	in, mine := ReadInbox(stateDir, s, o)
	var shown shownFile
	data, err := os.ReadFile(shownPath)
	if err == nil {
		err = json.Unmarshal(data, &shown)
	}
	if err != nil && (!mine || !errors.Is(err, fs.ErrNotExist)) {
		var seen []string
		if mine {
			seen = ids(in.Notifications)
		}
		_ = write(shownPath, shownFile{IDs: seen})
		return Delivery{}, false
	}
	_ = os.Chtimes(shownPath, now, now)
	if !mine {
		return Delivery{}, false
	}
	var pending, dropped []Notification
	for _, n := range in.Notifications {
		switch {
		case slices.Contains(shown.IDs, n.ID):
		case m.Active(now) || m.silenced(n.CreatedAt):
			dropped = append(dropped, n)
		default:
			pending = append(pending, n)
		}
	}
	d := Render(pending, shown.IDs, now)
	keep := kept(in.Notifications, shown.IDs, d.IDs, ids(dropped))
	if d.Empty() {
		if len(dropped) > 0 || len(d.IDs) > 0 {
			_ = write(shownPath, shownFile{IDs: keep})
		}
		return Delivery{}, false
	}
	if write(shownPath, shownFile{IDs: keep}) != nil {
		return Delivery{}, false
	}
	d.Welcome = claimWelcome(stateDir)
	return d, true
}

func kept(inbox []Notification, lists ...[]string) []string {
	have := ids(inbox)
	var keep []string
	for _, k := range slices.Concat(lists...) {
		if inInbox(k, have) && !slices.Contains(keep, k) {
			keep = append(keep, k)
		}
	}
	return keep
}

func ids(ns []Notification) []string {
	out := make([]string, 0, len(ns))
	for _, n := range ns {
		out = append(out, n.ID)
	}
	return out
}
