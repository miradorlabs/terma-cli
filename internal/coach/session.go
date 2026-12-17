package coach

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/notifications"
	"github.com/miradorlabs/terma-cli/internal/session"
)

const (
	FailThreshold    = 3
	LoopThreshold    = 3
	BigTurnCalls     = 3
	BigTurnEdits     = 1
	Retention        = 48 * time.Hour
	sessionsDir      = "sessions"
	lockWait         = 300 * time.Millisecond
	maxKeys          = 256
	maxPrompts       = 8
	minRepeatPrompt  = 12
	maxPending       = 4
	maxSeen          = 64
	pruneScanEntries = 500
)

var harnessName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

type Profile struct {
	Harness   string
	RulesFile string
}

type Call struct {
	ID      string
	Tool    string
	Shape   string
	Input   string
	Failed  bool
	Error   string
	Edit    bool
	Result  string
	Command string
}

type Session struct {
	StateDir string
	Harness  string
	ID       string
	Now      time.Time
	OptedIn  time.Time
}

func Open(stateDir string, getenv func(string) string, harness, id string, now time.Time) (Session, bool) {
	if stateDir == "" || !harnessName.MatchString(harness) || !session.ValidID(id) || EnvOff(getenv) {
		return Session{}, false
	}
	at, on := notifications.Active(stateDir, now)
	if !on {
		return Session{}, false
	}
	return Session{StateDir: stateDir, Harness: harness, ID: id, Now: now, OptedIn: at.UTC()}, true
}

type pending struct {
	Kind    string `json:"kind"`
	Tool    string `json:"tool,omitempty"`
	Count   int    `json:"count,omitempty"`
	Pattern string `json:"pattern,omitempty"`
}

type state struct {
	Version    int                 `json:"version"`
	Pack       string              `json:"pack,omitempty"`
	Compacted  bool                `json:"compacted,omitempty"`
	OptedIn    time.Time           `json:"opted_in,omitzero"`
	Sections   map[string]bool     `json:"sections,omitempty"`
	Fails      map[string]int      `json:"fails,omitempty"`
	Last       string              `json:"last,omitempty"`
	Repeat     int                 `json:"repeat,omitempty"`
	Prompts    []string            `json:"prompts,omitempty"`
	TurnCalls  int                 `json:"turn_calls,omitempty"`
	TurnEdits  int                 `json:"turn_edits,omitempty"`
	TurnNudges []turnNudge         `json:"turn_nudges,omitempty"`
	TurnTested bool                `json:"turn_tested,omitempty"`
	HabitsUsed map[string]bool     `json:"habits_used,omitempty"`
	Hinted     bool                `json:"hinted,omitempty"`
	Blocked    bool                `json:"blocked,omitempty"`
	Seen       []string            `json:"seen,omitempty"`
	Calls      int                 `json:"calls,omitempty"`
	KindAt     map[string]int      `json:"kind_at,omitempty"`
	Edits      map[string][]string `json:"edits,omitempty"`
	Batched    bool                `json:"batched,omitempty"`
	UsageAt    int64               `json:"usage_at,omitempty"`
	Since      time.Time           `json:"since,omitzero"`
	UsageLast  string              `json:"usage_last,omitempty"`
	Nudged     map[string]bool     `json:"nudged,omitempty"`
	Pending    []pending           `json:"pending,omitempty"`
	Offset     int64               `json:"offset,omitempty"`
	Updated    time.Time           `json:"updated"`
}

func (s Session) path() string {
	return filepath.Join(s.StateDir, DirName, sessionsDir, s.Harness+"~"+s.ID+".json")
}

func (s Session) update(fn func(*state)) {
	path := s.path()
	_ = flock.Locked(path, lockWait, func() error {
		var st state
		data, err := os.ReadFile(path)
		fresh := err != nil || json.Unmarshal(data, &st) != nil
		if fresh {
			st = state{}
			s.prune()
		}
		if st.Since.IsZero() {
			st.Since = s.Now.UTC()
		}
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
	if err != nil {
		return
	}
	for i, e := range entries {
		if i >= pruneScanEntries {
			return
		}
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		if info, err := e.Info(); err == nil && s.Now.Sub(info.ModTime()) > Retention {
			_ = os.Remove(filepath.Join(dir, name))
			_ = os.Remove(filepath.Join(dir, name+".lock"))
		}
	}
}

func (s Session) Start(p Profile) string {
	var out string
	s.update(func(st *state) {
		d := Load(s.StateDir)
		st.Version, st.Pack, st.Compacted, st.OptedIn = d.Version, d.ID, false, s.OptedIn
		out = s.deliver(st, d, p, render(d, p, SectionCore))
	})
	return out
}

func (s Session) Compacted() {
	s.update(func(st *state) { st.Compacted = true })
}

func (s Session) Resume(p Profile) string {
	var out string
	s.update(func(st *state) {
		d := Load(s.StateDir)
		st.Version, st.Pack, st.Compacted, st.OptedIn, st.Sections = d.Version, d.ID, false, s.OptedIn, nil
		out = s.deliver(st, d, p, render(d, p, SectionCore))
	})
	return out
}

func (s Session) Tool(p Profile, scan func(offset int64) (int64, []Call), calls []Call, batch bool) string {
	var out string
	s.update(func(st *state) {
		live := map[string]int{}
		for i, c := range calls {
			if c.ID != "" {
				live[c.ID] = i
			}
		}
		used := map[int]bool{}
		if scan != nil {
			next, scanned := scan(st.Offset)
			st.Offset = next
			for i, c := range scanned {
				if j, ok := live[c.ID]; ok && c.ID != "" {
					scanned[i], used[j] = calls[j], true
				}
			}
			s.observe(st, scanned)
		}
		for i, c := range calls {
			if !used[i] {
				s.observe(st, []Call{c})
			}
		}
		st.Batched = st.Batched || batch
		if batch || !st.Batched {
			d := Load(s.StateDir)
			out = s.deliver(st, d, p, s.core(st, d, p))
		}
	})
	return out
}

func (s Session) Interrupted() {
	s.update(func(st *state) {
		if st.nudgeOnce("interrupt") {
			st.queue(pending{Kind: kindInterrupt}, maxPending)
		}
	})
}

func (s Session) Take(p Profile) string {
	var out string
	s.update(func(st *state) {
		d := Load(s.StateDir)
		out = s.deliver(st, d, p, s.core(st, d, p))
	})
	return out
}

func (s Session) Prompt(p Profile, prompt string) string {
	var out string
	s.update(func(st *state) {
		s.turn(st, prompt)
		d := Load(s.StateDir)
		out = s.deliver(st, d, p, s.core(st, d, p))
	})
	return out
}

func (s Session) Turn(prompt string) {
	s.update(func(st *state) { s.turn(st, prompt) })
}

func (s Session) turn(st *state, prompt string) {
	s.settle(st, "", 0)
	st.TurnCalls, st.TurnEdits, st.Blocked, st.TurnTested = 0, 0, false, false
	norm := normalize(prompt)
	if len(norm) < minRepeatPrompt {
		return
	}
	h := hash("prompt", norm)
	for _, prev := range st.Prompts {
		if prev == h && st.nudgeOnce("p"+h) {
			st.queue(pending{Kind: kindPrompt}, maxPending)
			break
		}
	}
	st.Prompts = append(st.Prompts, h)
	if len(st.Prompts) > maxPrompts {
		st.Prompts = st.Prompts[len(st.Prompts)-maxPrompts:]
	}
}

func (s Session) Observe(calls ...Call) {
	if len(calls) == 0 {
		return
	}
	s.update(func(st *state) { s.observe(st, calls) })
}

func (s Session) ObserveScan(scan func(offset int64) (int64, []Call)) {
	s.update(func(st *state) {
		next, calls := scan(st.Offset)
		st.Offset = next
		s.observe(st, calls)
	})
}

func (s Session) core(st *state, d Doc, p Profile) string {
	switch {
	case st.Version == 0 || st.Compacted || !st.OptedIn.Equal(s.OptedIn):
	case st.Version != d.Version || st.Pack != d.ID:
		st.Version, st.Pack = d.Version, d.ID
		return "Terma coach updated to v" + strconv.Itoa(d.Version) + ".\n" + render(d, p, SectionCore)
	default:
		return ""
	}
	st.Version, st.Pack, st.Compacted, st.OptedIn = d.Version, d.ID, false, s.OptedIn
	return render(d, p, SectionCore)
}

func (s Session) deliver(st *state, d Doc, p Profile, core string) string {
	parts := []string{}
	if core != "" {
		parts = append(parts, core)
		s.record(Record{Event: EventInject, Kind: "rules", InjectedTokens: EstimateTokens(core), Pack: d.ID, PackVersion: d.Version})
	}
	if st.Sections == nil {
		st.Sections = map[string]bool{}
	}
	for _, n := range st.Pending {
		k, ok := kinds[n.Kind]
		if !ok {
			continue
		}
		var text []string
		if n.Kind != kindNoTest {
			text = append(text, nudgeText(d, p, n, k.line && !st.Hinted))
		}
		tn := turnNudge{Kind: n.Kind, Line: k.line}
		if h, ok := d.habitFor(n.Kind, st.HabitsUsed); ok {
			if st.HabitsUsed == nil {
				st.HabitsUsed = map[string]bool{}
			}
			st.HabitsUsed[h.Author+":"+h.Habit.ID] = true
			tn.Author, tn.Habit = h.Author, h.Habit.ID
			text = append(text, habitLine(n, h))
		} else if n.Kind == kindNoTest {
			continue
		}
		if k.line {
			st.Hinted = true
		}
		if tn.Line || tn.Author != "" {
			st.TurnNudges = append(st.TurnNudges, tn)
		}
		for _, sec := range k.sections {
			if !st.Sections[sec] {
				st.Sections[sec] = true
				text = append(text, render(d, p, sec))
			}
		}
		parts = append(parts, text...)
		s.record(Record{Event: EventNudge, Kind: n.Kind, Pattern: n.Pattern, Pack: d.ID, PackVersion: d.Version, Author: tn.Author, Habit: tn.Habit,
			InjectedTokens: EstimateTokens(strings.Join(text, "\n\n"))})
	}
	st.Pending = nil
	return strings.Join(parts, "\n\n")
}

func render(d Doc, p Profile, section string) string {
	text := d.Section(section)
	if section == SectionCore {
		text += d.followsText()
	}
	return fill(d, p, text)
}

func fill(d Doc, p Profile, text string) string {
	files := p.RulesFile
	if files == "" {
		files = "the project's agent rules file"
	}
	return strings.NewReplacer("{{rules_file}}", files, "{{version}}", strconv.Itoa(d.Version), "{{mute_hint}}", MuteHint).Replace(text)
}

func hash(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:8])
}

var spaces = regexp.MustCompile(`\s+`)

func normalize(s string) string {
	return spaces.ReplaceAllString(strings.ToLower(strings.TrimSpace(s)), " ")
}

var toolChars = regexp.MustCompile(`[^A-Za-z0-9_.:/-]`)

func toolLabel(tool string) string {
	t := toolChars.ReplaceAllString(strings.TrimSpace(tool), "")
	if len(t) > 48 {
		t = t[:48]
	}
	return t
}
