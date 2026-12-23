package coach

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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
	maxDelivered     = 32
	replacesLine     = "This replaces the earlier Terma coach text in this session."
)

var harnessName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

type Profile struct {
	Harness   string
	RulesFile string
}

type Guide struct {
	ID      string    `json:"id"`
	Version int       `json:"version"`
	Source  string    `json:"source"`
	Since   time.Time `json:"since"`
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

func Missing(stateDir, account string, getenv func(string) string, now time.Time) string {
	if _, on := notifications.Active(stateDir, now); !on || EnvOff(getenv) || Load(stateDir, account).Loaded() {
		return ""
	}
	return "No coach guide has been downloaded yet, so your agents get no coaching until one is."
}

type state struct {
	Account   string     `json:"account,omitempty"`
	Lane      string     `json:"lane,omitempty"`
	Harness   string     `json:"harness,omitempty"`
	Resend    bool       `json:"resend,omitempty"`
	OptedIn   time.Time  `json:"opted_in,omitzero"`
	Text      string     `json:"text_sha256,omitempty"`
	Delivered []delivery `json:"delivered,omitempty"`
	Updated   time.Time  `json:"updated"`
}

type delivery struct {
	Lane string `json:"lane"`
	Guide
}

func sessionPath(stateDir, id string) string {
	return filepath.Join(stateDir, DirName, sessionsDir, id+".json")
}

func (s Session) path() string { return sessionPath(s.StateDir, s.ID) }

func SessionGuides(stateDir, lane, id string) []Guide {
	if stateDir == "" || !session.ValidID(id) {
		return nil
	}
	path := sessionPath(stateDir, id)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxStateSize {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var st state
	if json.Unmarshal(data, &st) != nil {
		return nil
	}
	var out []Guide
	for _, d := range st.Delivered {
		if d.Lane != lane || d.Version < 1 || d.ID == "" || d.Source == "" {
			d.Guide = Guide{Since: d.Since}
		}
		out = append(out, d.Guide)
	}
	return out
}

func SessionGuide(stateDir, lane, id string, at time.Time) (Guide, bool) {
	for _, g := range slices.Backward(SessionGuides(stateDir, lane, id)) {
		if !g.Since.After(at) {
			return g, g.ID != ""
		}
	}
	return Guide{}, false
}

func (s Session) update(fn func(st *state, save func() error) error) error {
	if s.StateDir == "" {
		return errors.New("no coach session")
	}
	path := s.path()
	return flock.Locked(path, lockWait, func() error {
		var st state
		data, err := os.ReadFile(path)
		fresh := err != nil || json.Unmarshal(data, &st) != nil
		if fresh || st.Harness != s.Harness {
			st = state{}
		}
		if fresh {
			s.prune()
		}
		if st.Account != s.Account || st.Lane != s.Lane {
			st.Resend = true
		}
		st.Account, st.Lane, st.Harness = s.Account, s.Lane, s.Harness
		return fn(&st, func() error {
			st.Updated = s.Now.UTC()
			out, err := json.Marshal(st)
			if err != nil {
				return err
			}
			return config.WriteFileAtomicNoSync(path, out, 0o600)
		})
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

func (s Session) Start(p Profile, write func(guide string) error) error {
	return s.deliver(p, true, write)
}

func (s Session) Take(p Profile, write func(guide string) error) error {
	return s.deliver(p, false, write)
}

func (s Session) Compacted() {
	_ = s.update(func(st *state, save func() error) error {
		st.Resend = true
		return save()
	})
}

func (s Session) deliver(p Profile, always bool, write func(string) error) error {
	var written bool
	var failed error
	_ = s.update(func(st *state, save func() error) error {
		st.Resend = st.Resend || always
		if err := save(); err != nil {
			return err
		}
		d := Load(s.StateDir, s.Account)
		if !d.Loaded() {
			return nil
		}
		guide := d.render(p)
		text := sumOf(guide)
		if !st.Resend && st.Text == text && st.OptedIn.Equal(s.OptedIn) {
			return nil
		}
		if st.Text != "" && st.Text != text {
			guide = Join(replacesLine, guide)
		}
		written = true
		if failed = write(guide); failed != nil {
			return failed
		}
		st.Resend, st.OptedIn, st.Text = false, s.OptedIn, text
		st.record(delivery{Lane: s.Lane, Guide: Guide{ID: d.ID, Version: d.Version, Source: d.Source, Since: s.Now.UTC()}})
		return save()
	})
	if !written {
		return write("")
	}
	return failed
}

func (st *state) record(d delivery) {
	if n := len(st.Delivered); n > 0 {
		last := st.Delivered[n-1]
		since := last.Since
		if last.Since = d.Since; last == d {
			return
		}
		if since.After(d.Since) {
			d.Since = since
		}
	}
	st.Delivered = append(st.Delivered, d)
	st.Delivered = st.Delivered[max(0, len(st.Delivered)-maxDelivered):]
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
