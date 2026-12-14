package notifications

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/session"
)

const DirName = "notifications"

const Retention = 48 * time.Hour

const (
	kindSub   = "sub"
	kindSince = "since"
	kindInbox = "inbox"
	kindShown = "shown"
	separator = "~"
)

var harnessName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

type Session struct {
	Harness string `json:"harness"`
	ID      string `json:"session_id"`
}

func (s Session) Valid() bool { return harnessName.MatchString(s.Harness) && session.ValidID(s.ID) }

func Dir(stateDir string) string { return filepath.Join(stateDir, DirName) }

func (s Session) subPath(stateDir string) string {
	return filepath.Join(Dir(stateDir), s.Harness+separator+s.ID+"."+kindSub+".json")
}

func (s Session) path(stateDir string, o Owner, kind string) string {
	sum := sha256.Sum256([]byte(o.Account + "\x00" + o.Project))
	return filepath.Join(Dir(stateDir), s.Harness+separator+s.ID+separator+fmt.Sprintf("%x", sum[:16])+"."+kind+".json")
}

type Sub struct {
	Session
	Account string    `json:"account"`
	At      time.Time `json:"at"`
}

type Owner struct {
	Account string `json:"account"`
	Project string `json:"project"`
}

func (o Owner) valid() bool { return o.Account != "" && o.Project != "" }

type sinceFile struct {
	Owner
	Since Cursor `json:"since"`
}

type Inbox struct {
	Owner
	Notifications []Notification `json:"notifications"`
}

type shownFile struct {
	IDs []string `json:"ids"`
}

func write(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return config.WriteFileAtomicNoSync(path, data, 0o600)
}

func read(path string, v any) bool {
	data, err := os.ReadFile(path)
	return err == nil && json.Unmarshal(data, v) == nil
}

func Subscriptions(stateDir string, now time.Time, within time.Duration) []Sub {
	entries, err := os.ReadDir(Dir(stateDir))
	if err != nil {
		return nil
	}
	var out []Sub
	for _, e := range entries {
		base, ok := strings.CutSuffix(e.Name(), "."+kindSub+".json")
		if !ok || e.IsDir() {
			continue
		}
		harness, id, ok := strings.Cut(base, separator)
		s := Session{Harness: harness, ID: id}
		var sub Sub
		if !ok || !s.Valid() || !read(s.subPath(stateDir), &sub) || sub.Session != s || sub.Account == "" {
			continue
		}
		if age := now.Sub(sub.At); age < 0 || age >= within {
			continue
		}
		out = append(out, sub)
	}
	return out
}

func ReadCursor(stateDir string, s Session, o Owner) Cursor {
	var c sinceFile
	if !s.Valid() || !o.valid() || !read(s.path(stateDir, o, kindSince), &c) || c.Owner != o || !isObject(c.Since) {
		return nil
	}
	return c.Since
}

func WriteCursor(stateDir string, s Session, o Owner, since Cursor) error {
	if !isObject(since) {
		return nil
	}
	return write(s.path(stateDir, o, kindSince), sinceFile{Owner: o, Since: since})
}

func isObject(c Cursor) bool {
	t := bytes.TrimSpace(c)
	return len(t) > 0 && t[0] == '{' && json.Valid(t)
}

func ReadInbox(stateDir string, s Session, o Owner) (Inbox, bool) {
	var in Inbox
	ok := s.Valid() && o.valid() && read(s.path(stateDir, o, kindInbox), &in) && in.Owner == o
	return in, ok
}

func Deliver(stateDir string, s Session, o Owner, ns []Notification) error {
	if !o.valid() {
		return errors.New("notifications are delivered for one account and project")
	}
	path := s.path(stateDir, o, kindInbox)
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read the notifications inbox: %w", err)
	}
	var in Inbox
	ok := err == nil && s.Valid() && json.Unmarshal(data, &in) == nil
	if !ok || in.Owner != o {
		ok, in = false, Inbox{Owner: o}
	}
	var shown shownFile
	read(s.path(stateDir, o, kindShown), &shown)
	merged := Merge(in.Notifications, ns, func(id string) bool { return !slices.Contains(shown.IDs, id) })
	if ok && len(merged) == len(in.Notifications) && sameIDs(merged, in.Notifications) {
		return nil
	}
	in.Notifications = merged
	return write(path, in)
}

func sameIDs(a, b []Notification) bool {
	for i := range a {
		if a[i].ID != b[i].ID {
			return false
		}
	}
	return true
}
