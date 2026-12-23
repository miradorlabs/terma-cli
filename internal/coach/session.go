package coach

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/notifications"
	"github.com/miradorlabs/terma-cli/internal/session"
)

const (
	MuteHint         = notifications.MuteHint
	retention        = 48 * time.Hour
	sessionsDir      = "sessions"
	lockWait         = 300 * time.Millisecond
	pruneScanEntries = 500
	pruneCursor      = ".prune"
	maxStateSize     = 16 << 10
)

var harnessName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

type Profile struct {
	Harness   string
	RulesFile string
}

type Guide struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
	Source  string `json:"source"`
}

type Session struct {
	StateDir string
	Account  string
	Lane     string
	Harness  string
	ID       string
	Now      time.Time
	OptedIn  time.Time
}

func Open(stateDir, account string, getenv func(string) string, harness, id string, now time.Time) (Session, bool) {
	if stateDir == "" || !harnessName.MatchString(harness) || !session.ValidID(id) || EnvOff(getenv) {
		return Session{}, false
	}
	at, on := notifications.Active(stateDir, now)
	if !on {
		return Session{}, false
	}
	return Session{StateDir: stateDir, Account: account, Harness: harness, ID: id, Now: now, OptedIn: at.UTC()}, true
}

type state struct {
	Account   string    `json:"account,omitempty"`
	Lane      string    `json:"lane,omitempty"`
	Harness   string    `json:"harness,omitempty"`
	Sent      bool      `json:"sent,omitempty"`
	Compacted bool      `json:"compacted,omitempty"`
	OptedIn   time.Time `json:"opted_in,omitzero"`
	Guide     Guide     `json:"guide,omitzero"`
	Updated   time.Time `json:"updated"`
}

func sessionPath(stateDir, id string) string {
	return filepath.Join(stateDir, DirName, sessionsDir, id+".json")
}

func (s Session) path() string { return sessionPath(s.StateDir, s.ID) }

func SessionGuide(stateDir, lane, id string) (Guide, bool) {
	if stateDir == "" || !session.ValidID(id) {
		return Guide{}, false
	}
	path := sessionPath(stateDir, id)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxStateSize {
		return Guide{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Guide{}, false
	}
	var st state
	if json.Unmarshal(data, &st) != nil || st.Lane != lane || st.Guide.Version < 1 || st.Guide.ID == "" || st.Guide.Source == "" {
		return Guide{}, false
	}
	return st.Guide, true
}

func (s Session) update(fn func(*state)) {
	path := s.path()
	_ = flock.Locked(path, lockWait, func() error {
		var st state
		data, err := os.ReadFile(path)
		fresh := err != nil || json.Unmarshal(data, &st) != nil
		if fresh || st.Account != s.Account || st.Lane != s.Lane || st.Harness != s.Harness {
			st = state{}
		}
		if fresh {
			s.prune()
		}
		st.Account, st.Lane, st.Harness = s.Account, s.Lane, s.Harness
		fn(&st)
		st.Updated = s.Now.UTC()
		out, err := json.Marshal(st)
		if err != nil {
			return err
		}
		return config.WriteFileAtomicNoSync(path, out, 0o600)
	})
}

func (s Session) prune() {
	dir := filepath.Dir(s.path())
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) == 0 {
		return
	}
	cursor := filepath.Join(dir, pruneCursor)
	last, _ := os.ReadFile(cursor)
	start := sort.Search(len(entries), func(i int) bool { return entries[i].Name() > string(last) })
	n := min(len(entries), pruneScanEntries)
	_ = os.WriteFile(cursor, []byte(entries[(start+n-1)%len(entries)].Name()), 0o600)
	for i := range n {
		e := entries[(start+i)%len(entries)]
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		if info, err := e.Info(); err == nil && s.Now.Sub(info.ModTime()) > retention {
			_ = os.Remove(filepath.Join(dir, name))
			_ = os.Remove(filepath.Join(dir, name+".lock"))
		}
	}
}

func (s Session) Start(p Profile) string {
	var out string
	s.update(func(st *state) { out = s.deliver(st, p) })
	return out
}

func (s Session) Compacted() {
	s.update(func(st *state) { st.Compacted = true })
}

func (s Session) Take(p Profile) string {
	var out string
	s.update(func(st *state) {
		if !st.Sent || st.Compacted || !st.OptedIn.Equal(s.OptedIn) {
			out = s.deliver(st, p)
		}
	})
	return out
}

func (s Session) deliver(st *state, p Profile) string {
	d := Load(s.StateDir, s.Account)
	st.Sent, st.Compacted, st.OptedIn = d.Loaded(), false, s.OptedIn
	if !d.Loaded() {
		return ""
	}
	st.Guide = Guide{ID: d.ID, Version: d.Version, Source: d.Source}
	return d.render(p)
}

func (d Doc) render(p Profile) string {
	return Join(fill(d, p, d.sections[sectionCore]), d.sections[sectionHabits], d.sections[sectionFollowing])
}

func fill(d Doc, p Profile, text string) string {
	files := p.RulesFile
	if files == "" {
		files = "the project's agent rules file"
	}
	return strings.NewReplacer("{{rules_file}}", files, "{{version}}", strconv.Itoa(d.Version), "{{mute_hint}}", MuteHint).Replace(text)
}

func Join(parts ...string) string {
	var keep []string
	for _, p := range parts {
		if p != "" {
			keep = append(keep, p)
		}
	}
	return strings.Join(keep, "\n\n")
}
